package forward

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/MeshTender/MeshTender/internal/mesh"
	"github.com/MeshTender/MeshTender/internal/secretbox"
	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.RunMain(m)) }

var testMasterKey = [32]byte{4, 5, 6}

func newStore(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	st, err := store.New(ctx, testdb.Fresh(t, func(dsn string) error {
		s, err := store.New(ctx, dsn)
		if err != nil {
			return err
		}
		defer s.Close()
		return s.Migrate(ctx)
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st, ctx
}

// fakeDiscord records the posts to each webhook path. A path's queued replies
// are answered in order, then 204.
type fakeDiscord struct {
	srv     *httptest.Server
	mu      sync.Mutex
	posts   map[string][]string
	replies map[string][]func(http.ResponseWriter)
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	fd := &fakeDiscord{posts: map[string][]string{}, replies: map[string][]func(http.ResponseWriter){}}
	fd.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body discordBody
		_ = decodeJSON(r, &body)
		fd.mu.Lock()
		fd.posts[r.URL.Path] = append(fd.posts[r.URL.Path], body.Content)
		var reply func(http.ResponseWriter)
		if q := fd.replies[r.URL.Path]; len(q) > 0 {
			reply, fd.replies[r.URL.Path] = q[0], q[1:]
		}
		fd.mu.Unlock()
		if reply != nil {
			reply(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(fd.srv.Close)
	return fd
}

// client sends every request to the fake, keeping its path, so webhooks stay
// real discord.com URLs.
func (fd *fakeDiscord) client() *http.Client {
	target, _ := url.Parse(fd.srv.URL)
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (fd *fakeDiscord) reply(path string, fn func(http.ResponseWriter)) {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	fd.replies[path] = append(fd.replies[path], fn)
}

// lines are the lines posted to path so far (a post may carry several).
func (fd *fakeDiscord) lines(path string) []string {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	var out []string
	for _, p := range fd.posts[path] {
		out = append(out, strings.Split(p, "\n")...)
	}
	return out
}

func (fd *fakeDiscord) postCount(path string) int {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	return len(fd.posts[path])
}

// waitLines waits until path has n lines and returns them.
func (fd *fakeDiscord) waitLines(t *testing.T, path string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := fd.lines(path)
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: got %d lines %q, want %d", path, len(got), got, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const (
	hookA = "/api/webhooks/1/token-a"
	hookB = "/api/webhooks/2/token-b"
)

type rig struct {
	st  *store.Store
	ctx context.Context
	fd  *fakeDiscord
	fw  *Forwarder
	org int64
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, ctx := newStore(t)
	u, err := st.CreateUser(ctx, "fwdowner", "")
	if err != nil {
		t.Fatal(err)
	}
	org, err := st.CreateOrg(ctx, "FwdOrg", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	fd := newFakeDiscord(t)
	fw := New(st, testMasterKey, slog.New(slog.DiscardHandler))
	fw.Client = fd.client()
	fw.Backoff = time.Millisecond
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(func() { cancel(); fw.Wait() })
	return &rig{st: st, ctx: runCtx, fd: fd, fw: fw, org: org.ID}
}

// relay adds a relay of channel (nil for Public) to the webhook at path.
func (r *rig) relay(t *testing.T, org int64, channel *int64, path string, showChannel, showPath bool) int64 {
	t.Helper()
	webhook, err := NormalizeWebhook(store.ForwardKindDiscord, "https://discord.com"+path)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secretbox.Seal(testMasterKey, []byte(webhook))
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.st.CreateChannelForward(r.ctx, org, store.ChannelForward{OrgChannelID: channel,
		Kind: store.ForwardKindDiscord, WebhookSealed: sealed, WebhookHash: WebhookHash(webhook),
		ShowChannel: showChannel, ShowPath: showPath})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *rig) channel(t *testing.T, org int64, name string, psk []byte) int64 {
	t.Helper()
	var sealed []byte
	if psk != nil {
		var err error
		if sealed, err = secretbox.Seal(testMasterKey, psk); err != nil {
			t.Fatal(err)
		}
	}
	id, err := r.st.CreateOrgChannel(r.ctx, org, store.OrgChannel{Name: name, SecretSealed: sealed})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// groupText builds a channel message heard along hops (2-byte hashes).
func groupText(t *testing.T, ch mesh.Channel, sender, text string, sent time.Time, hops ...string) []byte {
	t.Helper()
	raw, err := mesh.BuildGroupText(ch, sender, text, nil, sent)
	if err != nil {
		t.Fatal(err)
	}
	pkt, err := meshcore.PacketFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	var path []byte
	for _, h := range hops {
		path = append(path, mustHex(t, h)...)
	}
	pkt.Path, pkt.PathLength = path, meshcore.MakePathLen(2, uint8(len(hops))) //nolint:gosec // a handful of hops
	out, err := pkt.ToBytes()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestForwarderPostsEachMessageOnce: a message is posted once however many
// copies are heard — the first copy's path wins — on its own channel's relays
// only: Public, a hashtag channel and a private channel each reach theirs, and
// a resend (a new timestamp) posts again.
func TestForwarderPostsEachMessageOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	psk := []byte("0123456789abcdef")
	lakeshore := r.channel(t, r.org, "#lakeshore", nil)
	ops := r.channel(t, r.org, "Ops", psk)
	r.channel(t, r.org, "#quiet", nil) // no relay
	r.relay(t, r.org, nil, hookA, false, true)
	r.relay(t, r.org, &lakeshore, hookB, true, true)
	r.relay(t, r.org, &ops, hookB, true, false)

	now := time.Now()
	hello := func(hops ...string) []byte {
		return groupText(t, mesh.PublicChannel(), "Alice", "hello mesh", now, hops...)
	}
	r.fw.Heard(r.ctx, r.org, hello("a1b2", "c3d4"))
	r.fw.Heard(r.ctx, r.org, hello("e5f6", "0a1b", "c3d4")) // another observer's copy
	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.HashtagChannel("#quiet"), "Bob", "unrelayed", now))
	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.HashtagChannel("#lakeshore"), "Carol", "on #lakeshore", now, "2c3d"))
	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.PrivateChannel([16]byte(psk)), "Ops Lead", "on ops", now))
	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.PublicChannel(), "Alice", "hello mesh", now.Add(time.Second))) // a resend

	wantA := []string{"**Alice:** hello mesh **via:** [`a1b2`, `c3d4`]", "**Alice:** hello mesh **via:** [`direct`]"}
	if got := r.fd.waitLines(t, hookA, 2); !slices.Equal(got, wantA) {
		t.Errorf("Public webhook got %q\nwant %q", got, wantA)
	}
	wantB := []string{"**\\#lakeshore:** **Carol:** on #lakeshore **via:** [`2c3d`]", "**Ops:** **Ops Lead:** on ops"}
	if got := r.fd.waitLines(t, hookB, 2); !slices.Equal(got, wantB) {
		t.Errorf("shared webhook got %q\nwant %q", got, wantB)
	}
}

// TestForwarderOrgsAreSeparate: two orgs relaying Public each post a message
// both hear; another org's message never reaches this org's relays.
func TestForwarderOrgsAreSeparate(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	u, err := r.st.CreateUser(r.ctx, "otherowner", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.st.CreateOrg(r.ctx, "OtherOrg", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.relay(t, r.org, nil, hookA, false, false)
	r.relay(t, other.ID, nil, hookB, false, false)
	if r.fw.Wants(r.ctx, other.ID+1000) {
		t.Error("an org without relays is wanted")
	}

	both := groupText(t, mesh.PublicChannel(), "Bob", "heard by both", time.Now())
	r.fw.Heard(r.ctx, r.org, both)
	r.fw.Heard(r.ctx, other.ID, both)
	r.fw.Heard(r.ctx, other.ID, groupText(t, mesh.PublicChannel(), "Bob", "other only", time.Now()))
	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.PublicChannel(), "Bob", "mine again", time.Now()))

	if got := r.fd.waitLines(t, hookA, 2); !slices.Equal(got, []string{"**Bob:** heard by both", "**Bob:** mine again"}) {
		t.Errorf("org A got %q", got)
	}
	if got := r.fd.waitLines(t, hookB, 2); !slices.Equal(got, []string{"**Bob:** heard by both", "**Bob:** other only"}) {
		t.Errorf("org B got %q", got)
	}
}

// TestForwarderDeadWebhook: a webhook Discord no longer knows is marked failed
// on every relay using it and stops being posted to, at once; a relay on
// another webhook carries on.
func TestForwarderDeadWebhook(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	lakeshore := r.channel(t, r.org, "#lakeshore", nil)
	pub := r.relay(t, r.org, nil, hookA, false, false)
	r.relay(t, r.org, &lakeshore, hookA, false, false)
	r.relay(t, r.org, &lakeshore, hookB, false, false)
	r.fd.reply(hookA, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Unknown Webhook","code":10015}`))
	})

	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.PublicChannel(), "Bob", "first", time.Now()))
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := r.st.GetChannelForward(r.ctx, r.org, pub)
		if err != nil {
			t.Fatal(err)
		}
		if f.FailedAt != nil {
			if f.LastError != "Discord: Unknown Webhook (HTTP 404)" {
				t.Errorf("last error = %q", f.LastError)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the webhook was never marked failed")
		}
		time.Sleep(5 * time.Millisecond)
	}

	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.HashtagChannel("#lakeshore"), "Bob", "second", time.Now()))
	r.fd.waitLines(t, hookB, 1)
	if n := r.fd.postCount(hookA); n != 1 {
		t.Errorf("dead webhook got %d posts, want just the one that failed", n)
	}
	if r.fw.Wants(r.ctx, r.org) != true {
		t.Error("the org's working relay stopped being wanted")
	}
}

// TestForwarderRetries: a rate-limited or failing post is retried after the
// wait Discord asks for (or a backoff), and posted once.
func TestForwarderRetries(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.relay(t, r.org, nil, hookA, false, false)
	r.fd.reply(hookA, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"message":"You are being rate limited.","retry_after":0.01}`))
	})
	r.fd.reply(hookA, func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) })

	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.PublicChannel(), "Bob", "persistent", time.Now()))
	r.fd.waitLines(t, hookA, 3)
	r.fw.Heard(r.ctx, r.org, groupText(t, mesh.PublicChannel(), "Bob", "next", time.Now()))
	got := r.fd.waitLines(t, hookA, 4)
	if want := []string{"**Bob:** persistent", "**Bob:** persistent", "**Bob:** persistent", "**Bob:** next"}; !slices.Equal(got, want) {
		t.Errorf("posts = %q, want two failures, the retry, then the next", got)
	}
}

// TestForwarderBatches: lines waiting together go out as one post, up to the
// content limit.
func TestForwarderBatches(t *testing.T) {
	t.Parallel()
	lines := make(chan string, 10)
	for _, l := range []string{"two", "three", strings.Repeat("x", 10), "five"} {
		lines <- l
	}
	content, carry := batch("one", lines, 20)
	if content != "one\ntwo\nthree" || carry != strings.Repeat("x", 10) {
		t.Errorf("batch = %q, carry %q", content, carry)
	}
	if got := truncate(strings.Repeat("é", 30), 20); len([]rune(got)) != 20 || !strings.HasSuffix(got, "…") {
		t.Errorf("truncate = %q", got)
	}
}

// TestForwarderSeenExpires: a copy is a duplicate for SeenFor, per org, and
// the memory is bounded.
func TestForwarderSeenExpires(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	f := &Forwarder{SeenFor: time.Minute, now: func() time.Time { return now }}
	k := seenKey{org: 1, hash: [meshcore.PacketHashSize]byte{1}}
	if f.seenBefore(k) || !f.seenBefore(k) {
		t.Fatal("want new, then seen")
	}
	if f.seenBefore(seenKey{org: 2, hash: k.hash}) {
		t.Error("another org's copy counted as seen")
	}
	now = now.Add(time.Minute)
	if f.seenBefore(k) {
		t.Error("still seen after SeenFor")
	}
	for i := range maxSeen + 5 {
		f.seenBefore(seenKey{org: int64(i + 10)})
	}
	if len(f.seen) > maxSeen {
		t.Errorf("remembered %d, cap %d", len(f.seen), maxSeen)
	}
}

func decodeJSON(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
