package ingest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/MeshTender/MeshTender/internal/forward"
	"github.com/MeshTender/MeshTender/internal/mesh"
	"github.com/MeshTender/MeshTender/internal/observe/observetest"
	"github.com/MeshTender/MeshTender/internal/secretbox"
	"github.com/MeshTender/MeshTender/internal/store"
)

// TestIngesterRelaysChannelMessages: a channel message the org's approved
// observer hears reaches the org's relay; one uploaded by an observer the org
// hasn't approved doesn't.
func TestIngesterRelaysChannelMessages(t *testing.T) {
	t.Parallel()
	st, ctx := newStore(t)
	f := newFixture(t, st, ctx)

	var mu sync.Mutex
	var posts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		posts = append(posts, body.Content)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)

	webhook, err := forward.NormalizeWebhook(store.ForwardKindDiscord, "https://discord.com/api/webhooks/1/tok")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secretbox.Seal(testMasterKey, []byte(webhook))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateChannelForward(ctx, f.org, store.ChannelForward{Kind: store.ForwardKindDiscord,
		WebhookSealed: sealed, WebhookHash: forward.WebhookHash(webhook)}); err != nil {
		t.Fatal(err)
	}
	fw := forward.New(st, testMasterKey, quietLog())
	fw.Client = &http.Client{Transport: rewriteTransport{target}}
	runCtx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); fw.Wait() }()
	in := &Ingester{Store: st, MasterKey: testMasterKey, Log: quietLog(), Forward: fw}

	text := func(body string) []byte {
		raw, err := mesh.BuildGroupText(mesh.PublicChannel(), "Bob", body, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	stranger := observetest.NewIdentity(t)
	in.Handle(runCtx, packetMsg(f.org, stranger, text("from a stranger's uplink"), time.Now()))
	in.Handle(runCtx, packetMsg(f.org, f.observer, text("from the roof"), time.Now()))

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := append([]string(nil), posts...)
		mu.Unlock()
		if len(got) > 0 {
			if len(got) != 1 || got[0] != "**Bob:** from the roof" {
				t.Fatalf("posts = %q, want only the approved observer's", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing was relayed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// rewriteTransport sends every request to target, keeping its path, so
// webhooks stay real discord.com URLs.
type rewriteTransport struct{ target *url.URL }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = rt.target.Scheme, rt.target.Host, rt.target.Host
	return http.DefaultTransport.RoundTrip(r)
}
