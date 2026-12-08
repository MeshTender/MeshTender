package forward

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestNormalizeWebhook: only a Discord webhook URL is accepted, normalized to
// discord.com so the same webhook hashes the same however it's pasted.
func TestNormalizeWebhook(t *testing.T) {
	t.Parallel()
	const want = "https://discord.com/api/webhooks/123456789012345678/Ab_c-9"
	for _, raw := range []string{
		"https://discord.com/api/webhooks/123456789012345678/Ab_c-9",
		"  https://discordapp.com/api/webhooks/123456789012345678/Ab_c-9/ ",
		"https://ptb.discord.com/api/v10/webhooks/123456789012345678/Ab_c-9",
		"https://Canary.Discord.com/api/webhooks/123456789012345678/Ab_c-9",
	} {
		if got, err := NormalizeWebhook(store.ForwardKindDiscord, raw); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"",
		"http://discord.com/api/webhooks/1/tok", // not https
		"https://discord.com.evil.test/api/webhooks/1/tok",   // look-alike host
		"https://evil.test/api/webhooks/1/tok",               // another host
		"https://user@discord.com/api/webhooks/1/tok",        // credentials
		"https://discord.com:8443/api/webhooks/1/tok",        // a port
		"https://discord.com/api/webhooks/1/tok?thread_id=2", // would post elsewhere if dropped
		"https://discord.com/api/webhooks/1/tok#x",
		"https://discord.com/api/webhooks/abc/tok", // not a snowflake
		"https://discord.com/api/webhooks/1/tok/slack",
		"https://discord.com/api/channels/1/messages",
	} {
		if got, err := NormalizeWebhook(store.ForwardKindDiscord, raw); !errors.Is(err, ErrWebhookURL) {
			t.Errorf("%q = %q, %v; want ErrWebhookURL", raw, got, err)
		}
	}
	if _, err := NormalizeWebhook("slack", want); !errors.Is(err, ErrWebhookURL) {
		t.Errorf("unknown kind = %v, want ErrWebhookURL", err)
	}
	if id := WebhookID(store.ForwardKindDiscord, want); id != "123456789012345678" {
		t.Errorf("WebhookID = %q", id)
	}
	if id := WebhookID(store.ForwardKindDiscord, "https://evil.test/api/webhooks/1/tok"); id != "" {
		t.Errorf("WebhookID of a non-Discord URL = %q, want none", id)
	}
}

// TestDiscordFormat: "**#chan:** **Sender:** text **via:** [hops]" with the
// channel and path per the toggles, "direct" for no hops, and everything from
// the air escaped so it can't restyle the post or hide a masked link.
func TestDiscordFormat(t *testing.T) {
	t.Parallel()
	d := discord{}
	for _, tc := range []struct {
		line Line
		want string
	}{
		{Line{Channel: "#lakeshore", Sender: "Bob", Text: "hi", Hops: []string{"a1b2", "c3d4"}, ShowChannel: true, ShowPath: true},
			"**\\#lakeshore:** **Bob:** hi **via:** [`a1b2`, `c3d4`]"},
		{Line{Channel: "Public", Sender: "Bob", Text: "hi", ShowPath: true},
			"**Bob:** hi **via:** [`direct`]"},
		{Line{Channel: "Public", Sender: "Bob", Text: "hi", Hops: []string{"ab"}},
			"**Bob:** hi"},
		{Line{Text: "no sender"}, "no sender"},
		{Line{Sender: "**Admin**", Text: "click [here](https://evil.test) <@&1> `x` ~~y~~ ||z|| a_b"},
			`**\*\*Admin\*\*:** click \[here\](https://evil.test) \<@&1> ` + "\\`x\\`" + ` \~\~y\~\~ \|\|z\|\| a\_b`},
		// Line-start markers only matter at the start of a line.
		{Line{Text: "# big\n> quote\n  - item\nmid-word #tag a>b"},
			"\\# big\n\\> quote\n  \\- item\nmid-word #tag a>b"},
	} {
		if got := d.format(tc.line); got != tc.want {
			t.Errorf("format(%+v)\n got %s\nwant %s", tc.line, got, tc.want)
		}
	}
}

// TestDiscordPost: what each response means — a sent post that used up the
// bucket waits for its reset, a 429 retries after Discord's retry_after,
// 401/403/404 mean the webhook is gone, 5xx retries, any other 4xx drops the
// post — and nothing in the text pings anyone. Errors never carry the URL,
// whose token is a credential.
func TestDiscordPost(t *testing.T) {
	t.Parallel()
	type reply struct {
		code    int
		headers map[string]string
		body    string
	}
	for _, tc := range []struct {
		name    string
		reply   reply
		outcome outcome
		wait    time.Duration
		errHas  string
	}{
		{"sent", reply{code: 204}, sent, 0, ""},
		{"bucket empty", reply{code: 204, headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset-After": "1.5"}}, sent, 1500 * time.Millisecond, ""},
		{"rate limited", reply{code: 429, body: `{"message":"You are being rate limited.","retry_after":2.25}`}, retry, 2250 * time.Millisecond, "rate limited"},
		{"rate limited, header only", reply{code: 429, headers: map[string]string{"Retry-After": "3"}}, retry, 3 * time.Second, "rate limited"},
		{"deleted", reply{code: 404, body: `{"message":"Unknown Webhook","code":10015}`}, dead, 0, "Unknown Webhook (HTTP 404)"},
		{"bad token", reply{code: 401, body: `{"message":"Invalid Webhook Token"}`}, dead, 0, "Invalid Webhook Token"},
		{"server error", reply{code: 502}, retry, 0, "HTTP 502"},
		{"bad request", reply{code: 400, body: `{"message":"Cannot send an empty message"}`}, dropped, 0, "empty message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got discordBody
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				for k, v := range tc.reply.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.reply.code)
				_, _ = w.Write([]byte(tc.reply.body))
			}))
			defer srv.Close()
			r := discord{}.post(context.Background(), srv.Client(), srv.URL+"/api/webhooks/1/secret-token", "@everyone hi")
			if r.outcome != tc.outcome || r.wait != tc.wait {
				t.Errorf("outcome %d wait %v; want %d %v", r.outcome, r.wait, tc.outcome, tc.wait)
			}
			if tc.errHas != "" && (r.err == nil || !strings.Contains(r.err.Error(), tc.errHas)) {
				t.Errorf("err = %v, want it to mention %q", r.err, tc.errHas)
			}
			if got.Content != "@everyone hi" || got.AllowedMentions.Parse == nil || len(got.AllowedMentions.Parse) != 0 {
				t.Errorf("body = %+v; want the content with allowed_mentions.parse = []", got)
			}
		})
	}

	// A transport error is retried, without the webhook's URL in it.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL + "/api/webhooks/1/secret-token"
	srv.Close()
	r := discord{}.post(context.Background(), http.DefaultClient, url, "x")
	if r.outcome != retry || r.err == nil || strings.Contains(r.err.Error(), "secret-token") {
		t.Errorf("unreachable: outcome %d err %v; want a retry without the token", r.outcome, r.err)
	}
}
