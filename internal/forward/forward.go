// Package forward posts an org's channel messages, as its approved observers
// hear them, to webhooks — what the UI calls Relays ("relay" in code is the
// observer relay, internal/relay). Discord is the only kind so far.
//
// The ingester hands over every channel message from an org's approved
// observers (Wants, then Heard). Each message is posted once however many
// observers hear it — the first copy, with its path, wins — and never blocks
// ingest: posting happens on a sender goroutine per webhook, which several
// relays may share (one queue, one rate limit, one failure).
package forward

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/MeshTender/MeshTender/internal/mesh"
	"github.com/MeshTender/MeshTender/internal/secretbox"
	"github.com/MeshTender/MeshTender/internal/store"
)

// ErrWebhookURL is returned for a webhook URL the relay's kind doesn't accept.
var ErrWebhookURL = errors.New("forward: not a webhook URL for this service")

// Defaults; tests shorten them through the Forwarder's fields.
const (
	// refreshEvery is how stale the cached relays may get: a new or edited
	// relay starts within this long.
	refreshEvery = 30 * time.Second
	// seenFor is how long a message is remembered so later copies are
	// dropped. Observers upload as soon as they hear, so copies arrive within
	// seconds; this only needs to outlast the slowest flood.
	seenFor = 5 * time.Minute
	// maxSeen caps the remembered messages; past it, expired ones are swept,
	// and if that's not enough the memory is cleared (risking a duplicate,
	// never a lost message).
	maxSeen = 10_000
	// queueSize is how many lines a webhook may have waiting; past it, new
	// lines are dropped (a stalled webhook shouldn't grow memory).
	queueSize = 100
	// idleAfter is how long a sender waits for a line before exiting.
	idleAfter = 5 * time.Minute
	// maxAttempts bounds retries of one post (rate limits, 5xx, network).
	maxAttempts = 5
	// backoff is the first wait after a 5xx or network error; it doubles.
	backoff = time.Second
	// maxWait caps any single wait Discord asks for.
	maxWait = 5 * time.Minute
	// postTimeout bounds one webhook request.
	postTimeout = 10 * time.Second
)

// kind is a webhook service.
type kind interface {
	// normalize checks a pasted webhook URL, returning its canonical form or
	// ErrWebhookURL.
	normalize(raw string) (string, error)
	// id is a normalized webhook URL's non-secret ID ("" if none).
	id(webhook string) string
	// format renders one message.
	format(Line) string
	// maxContent is the most one post may carry, in characters.
	maxContent() int
	// post sends content to the webhook.
	post(ctx context.Context, client *http.Client, webhook, content string) postResult
}

var kinds = map[string]kind{store.ForwardKindDiscord: discord{}}

// NormalizeWebhook checks a webhook URL for a relay of the given kind,
// returning its canonical form (the one to seal and hash) or ErrWebhookURL.
func NormalizeWebhook(kindName, raw string) (string, error) {
	k, ok := kinds[kindName]
	if !ok {
		return "", ErrWebhookURL
	}
	return k.normalize(raw)
}

// WebhookID is a normalized webhook URL's ID, or "" if it has none. Unlike the
// URL's token it isn't a secret, so it's what the UI names a webhook by.
func WebhookID(kindName, webhook string) string {
	k, ok := kinds[kindName]
	if !ok {
		return ""
	}
	return k.id(webhook)
}

// WebhookHash identifies a normalized webhook URL (store.ChannelForward's
// WebhookHash). The URL's token is long and random, so a plain hash is safe.
func WebhookHash(webhook string) []byte {
	h := sha256.Sum256([]byte(webhook))
	return h[:]
}

// Line is one heard message as a relay posts it.
type Line struct {
	// Channel is the channel's name ("Public" for Public).
	Channel string
	Sender  string
	Text    string
	// Hops are the path's repeater hashes in hex, nearest the sender first;
	// none means the observer heard the sender directly.
	Hops        []string
	ShowChannel bool
	ShowPath    bool
}

type outcome int

const (
	sent    outcome = iota // posted
	retry                  // try again after wait
	dropped                // this post can't be sent; carry on
	dead                   // the webhook is gone; stop using it
)

type postResult struct {
	outcome outcome
	// wait is how long to hold off before the next post (or retry).
	wait time.Duration
	err  error
}

// Forwarder posts heard channel messages to the orgs' relays. Safe for
// concurrent use; the ingester calls it from its one worker.
type Forwarder struct {
	Store     *store.Store
	MasterKey [32]byte
	Log       *slog.Logger
	// Client posts to webhooks. A field so tests can point it at a fake.
	Client *http.Client

	// Timing; New sets the defaults above.
	RefreshEvery, SeenFor, IdleAfter, Backoff time.Duration

	now func() time.Time

	mu       sync.Mutex
	loadedAt time.Time
	relays   map[int64][]channelRelays
	// failed are webhooks found dead since the last load, skipped until the
	// load stops returning them.
	failed map[string]bool
	seen   map[seenKey]time.Time
	hooks  map[string]*sender
	wg     sync.WaitGroup
}

// channelRelays are an org's relays of one channel.
type channelRelays struct {
	channel mesh.Channel
	name    string
	targets []target
}

type target struct {
	kind                  kind
	webhook               string
	hash                  string
	showChannel, showPath bool
}

type seenKey struct {
	org  int64
	hash [meshcore.PacketHashSize]byte
}

// New returns a Forwarder with production defaults.
func New(st *store.Store, masterKey [32]byte, log *slog.Logger) *Forwarder {
	return &Forwarder{
		Store: st, MasterKey: masterKey, Log: log,
		Client:       &http.Client{Timeout: postTimeout},
		RefreshEvery: refreshEvery, SeenFor: seenFor, IdleAfter: idleAfter, Backoff: backoff,
	}
}

func (f *Forwarder) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

// Wants reports whether the org has a working relay, so the ingester can skip
// its observer check for orgs without one.
func (f *Forwarder) Wants(ctx context.Context, orgID int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.load(ctx)[orgID]) > 0
}

// Heard posts a channel message an org's approved observer heard (raw is the
// packet) to the org's relays of its channel, unless a copy was already
// posted. Senders it starts run until ctx ends (the ingester's run context)
// or they go idle; Wait waits for them.
func (f *Forwarder) Heard(ctx context.Context, orgID int64, raw []byte) {
	pkt, err := meshcore.PacketFromBytes(raw)
	if err != nil || pkt.PayloadType() != meshcore.PayloadTypeGrpTxt {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, cr := range f.load(ctx)[orgID] {
		gt, ok := mesh.DecodeGroupText(raw, cr.channel)
		if !ok {
			continue
		}
		if f.seenBefore(seenKey{org: orgID, hash: pkt.PacketHash()}) {
			return
		}
		hops := make([]string, 0, pkt.PathHashCount())
		for _, h := range pkt.PathHashes() {
			hops = append(hops, hex.EncodeToString(h))
		}
		for _, t := range cr.targets {
			if f.failed[t.hash] {
				continue
			}
			f.enqueue(ctx, t, t.kind.format(Line{Channel: cr.name, Sender: gt.Sender, Text: gt.Text,
				Hops: hops, ShowChannel: t.showChannel, ShowPath: t.showPath}))
		}
		return // a packet is on one channel; its MAC proved which
	}
}

// Wait blocks until every sender has exited (after the context given to Heard
// ends).
func (f *Forwarder) Wait() { f.wg.Wait() }

// seenBefore records k, reporting whether it was already recorded and
// unexpired. Called with f.mu held.
func (f *Forwarder) seenBefore(k seenKey) bool {
	now := f.clock()
	if at, ok := f.seen[k]; ok && now.Sub(at) < f.SeenFor {
		return true
	}
	if f.seen == nil {
		f.seen = make(map[seenKey]time.Time)
	}
	if len(f.seen) >= maxSeen {
		for key, at := range f.seen {
			if now.Sub(at) >= f.SeenFor {
				delete(f.seen, key)
			}
		}
		if len(f.seen) >= maxSeen {
			clear(f.seen)
		}
	}
	f.seen[k] = now
	return false
}

// load returns the working relays by org, reloading them when stale. A failed
// load keeps the previous set and retries on the next message. Called with
// f.mu held.
func (f *Forwarder) load(ctx context.Context) map[int64][]channelRelays {
	now := f.clock()
	if f.relays != nil && now.Sub(f.loadedAt) < f.RefreshEvery {
		return f.relays
	}
	active, err := f.Store.ListActiveForwards(ctx)
	if err != nil {
		f.Log.Warn("forward: load relays", "err", err)
		f.loadedAt = now // don't hammer a struggling database
		return f.relays
	}
	relays := make(map[int64][]channelRelays)
	live := make(map[string]bool)
	for _, a := range active {
		t, ch, err := f.open(a)
		if err != nil {
			f.Log.Warn("forward: open relay", "org", a.OrgID, "relay", a.ID, "err", err)
			continue
		}
		live[t.hash] = true
		name := a.ChannelName
		if a.OrgChannelID == nil {
			name = "Public"
		}
		relays[a.OrgID] = addTarget(relays[a.OrgID], ch, name, t)
	}
	for h := range f.failed {
		if !live[h] {
			delete(f.failed, h)
		}
	}
	f.relays, f.loadedAt = relays, now
	return relays
}

// addTarget adds t to the org's relays of channel ch.
func addTarget(crs []channelRelays, ch mesh.Channel, name string, t target) []channelRelays {
	for i := range crs {
		if crs[i].channel == ch {
			crs[i].targets = append(crs[i].targets, t)
			return crs
		}
	}
	return append(crs, channelRelays{channel: ch, name: name, targets: []target{t}})
}

// open unseals a relay's webhook and resolves its channel.
func (f *Forwarder) open(a store.ActiveForward) (target, mesh.Channel, error) {
	k, ok := kinds[a.Kind]
	if !ok {
		return target{}, mesh.Channel{}, fmt.Errorf("unknown kind %q", a.Kind)
	}
	webhook, err := secretbox.Open(f.MasterKey, a.WebhookSealed)
	if err != nil {
		return target{}, mesh.Channel{}, fmt.Errorf("open webhook: %w", err)
	}
	var ch mesh.Channel
	switch {
	case a.OrgChannelID == nil:
		ch = mesh.PublicChannel()
	case store.IsHashtagChannel(a.ChannelName):
		ch = mesh.HashtagChannel(a.ChannelName)
	default:
		psk, err := secretbox.Open(f.MasterKey, a.ChannelSecret)
		if err != nil || len(psk) != 16 {
			return target{}, mesh.Channel{}, fmt.Errorf("open channel key: %w", err)
		}
		ch = mesh.PrivateChannel([16]byte(psk))
	}
	return target{kind: k, webhook: string(webhook), hash: string(a.WebhookHash),
		showChannel: a.ShowChannel, showPath: a.ShowPath}, ch, nil
}

// sender posts one webhook's lines in order.
type sender struct {
	target target
	lines  chan string
}

// enqueue hands a line to its webhook's sender, starting one if needed. A full
// queue drops the line. Called with f.mu held, which is also what a sender
// takes to exit, so a line is never handed to a sender on its way out.
func (f *Forwarder) enqueue(ctx context.Context, t target, line string) {
	s, ok := f.hooks[t.hash]
	if !ok {
		if f.hooks == nil {
			f.hooks = make(map[string]*sender)
		}
		s = &sender{target: t, lines: make(chan string, queueSize)}
		f.hooks[t.hash] = s
		f.wg.Add(1)
		go f.run(ctx, s)
	}
	select {
	case s.lines <- line:
	default:
		f.Log.Warn("forward: webhook queue full, dropping a message", "webhook", shortHash(t.hash))
	}
}

// run posts a sender's lines until ctx ends, it's idle for IdleAfter, or the
// webhook is gone. Lines waiting together go out as one post, up to the
// kind's limit, which keeps a busy channel well inside the rate limit.
func (f *Forwarder) run(ctx context.Context, s *sender) {
	defer f.wg.Done()
	idle := time.NewTimer(f.IdleAfter)
	defer idle.Stop()
	var carry string
	for {
		first := carry
		if first == "" {
			select {
			case <-ctx.Done():
				return
			case first = <-s.lines:
			case <-idle.C:
				if f.retire(s, false) {
					return
				}
				idle.Reset(f.IdleAfter)
				continue
			}
		}
		var content string
		content, carry = batch(first, s.lines, s.target.kind.maxContent())
		if !f.deliver(ctx, s, content) {
			return
		}
		idle.Reset(f.IdleAfter)
	}
}

// batch joins first and whatever lines are already waiting, up to limit
// characters, returning the post and the line that didn't fit (if any).
func batch(first string, lines chan string, limit int) (content, carry string) {
	content = truncate(first, limit)
	for {
		select {
		case l := <-lines:
			if utf8.RuneCountInString(content)+1+utf8.RuneCountInString(l) > limit {
				return content, l
			}
			content += "\n" + l
		default:
			return content, ""
		}
	}
}

// deliver posts content, retrying what's worth retrying. It reports false
// when the sender should stop (ctx ended, or the webhook is gone).
func (f *Forwarder) deliver(ctx context.Context, s *sender, content string) bool {
	wait := f.Backoff
	for attempt := 1; ; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, postTimeout)
		r := s.target.kind.post(pctx, f.Client, s.target.webhook, content)
		cancel()
		switch r.outcome {
		case sent:
			return sleep(ctx, r.wait)
		case dropped:
			f.Log.Warn("forward: post refused", "webhook", shortHash(s.target.hash), "err", r.err)
			return ctx.Err() == nil
		case dead:
			f.Log.Warn("forward: webhook gone", "webhook", shortHash(s.target.hash), "err", r.err)
			f.retire(s, true)
			if err := f.Store.MarkForwardWebhookFailed(context.WithoutCancel(ctx),
				[]byte(s.target.hash), r.err.Error(), f.clock()); err != nil {
				f.Log.Warn("forward: record webhook failure", "err", err)
			}
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		if attempt >= maxAttempts {
			f.Log.Warn("forward: giving up on a post", "webhook", shortHash(s.target.hash), "err", r.err)
			return true
		}
		d := r.wait
		if d == 0 { // a 5xx or network error: back off
			d, wait = wait, min(wait*2, maxWait)
		}
		if !sleep(ctx, d) {
			return false
		}
	}
}

// retire removes s from the senders unless lines are waiting (an idle exit
// racing a new line) — or always, for a dead webhook, which is also skipped
// until the next load drops it. Reports whether s was removed.
func (f *Forwarder) retire(s *sender, isDead bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !isDead && len(s.lines) > 0 {
		return false
	}
	if f.hooks[s.target.hash] == s {
		delete(f.hooks, s.target.hash)
	}
	if isDead {
		if f.failed == nil {
			f.failed = make(map[string]bool)
		}
		f.failed[s.target.hash] = true
	}
	return true
}

// sleep waits d, reporting false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// truncate cuts s to at most n characters, marking the cut.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// shortHash names a webhook in logs without its URL, which is a credential.
func shortHash(h string) string { return strings.ToLower(hex.EncodeToString([]byte(h))[:8]) }
