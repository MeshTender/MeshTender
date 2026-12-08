package forward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// discord posts to a Discord webhook (https://discord.com/developers/docs/resources/webhook#execute-webhook).
type discord struct{}

// discordHosts are the hosts a Discord webhook URL may name. All serve the
// same API; URLs are normalized to discord.com so one webhook hashes the same
// however it was pasted.
var discordHosts = map[string]bool{
	"discord.com": true, "discordapp.com": true, "ptb.discord.com": true, "canary.discord.com": true,
}

// discordWebhookPath is /api[/vN]/webhooks/{id}/{token}: a snowflake ID and
// the webhook's token.
var discordWebhookPath = regexp.MustCompile(`^/api(?:/v\d{1,2})?/webhooks/(\d{1,20})/([A-Za-z0-9_-]{1,100})/?$`)

// discordMaxContent is Discord's limit on a message's content, in characters.
const discordMaxContent = 2000

func (discord) normalize(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !discordHosts[strings.ToLower(u.Host)] || u.User != nil {
		return "", ErrWebhookURL
	}
	if u.RawQuery != "" || u.Fragment != "" {
		// A thread_id would post somewhere other than the channel the admin
		// expects if dropped, so refuse rather than strip.
		return "", ErrWebhookURL
	}
	m := discordWebhookPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", ErrWebhookURL
	}
	return "https://discord.com/api/webhooks/" + m[1] + "/" + m[2], nil
}

// id is the webhook's snowflake ID, the path segment before its token.
func (discord) id(webhook string) string {
	if m := discordWebhookPath.FindStringSubmatch(strings.TrimPrefix(webhook, "https://discord.com")); m != nil {
		return m[1]
	}
	return ""
}

func (discord) maxContent() int { return discordMaxContent }

// format renders a line as "**#chan:** **Sender:** text **via:** [`a1`, `b2`]",
// the channel and path per the relay's toggles. Everything from the air is
// escaped, so a sender can't hide a masked link or restyle the post.
func (discord) format(l Line) string {
	var b strings.Builder
	if l.ShowChannel {
		b.WriteString("**" + escapeMarkdown(l.Channel) + ":** ")
	}
	if l.Sender != "" {
		b.WriteString("**" + escapeMarkdown(l.Sender) + ":** ")
	}
	b.WriteString(escapeMarkdown(l.Text))
	if l.ShowPath {
		b.WriteString(" **via:** [")
		if len(l.Hops) == 0 {
			b.WriteString("`direct`")
		}
		for i, h := range l.Hops {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString("`" + h + "`") // hex, nothing to escape
		}
		b.WriteString("]")
	}
	return b.String()
}

// markdownEscaper backslash-escapes what Discord's markdown acts on anywhere
// in a line: emphasis, code, spoilers, masked links ([text](url) works in
// webhook posts), and <@…>-style mentions (rendered even when
// allowed_mentions stops the ping).
var markdownEscaper = func() *strings.Replacer {
	var pairs []string
	for _, c := range `\*_~` + "`" + `|[]<` {
		pairs = append(pairs, string(c), `\`+string(c))
	}
	return strings.NewReplacer(pairs...)
}()

// lineStartMarkers only mean something at the start of a line: headings and
// "-#" subtext, lists, and quotes. Escaping them everywhere would litter
// ordinary text (and URLs) with backslashes.
const lineStartMarkers = "#->+"

func escapeMarkdown(s string) string {
	lines := strings.Split(markdownEscaper.Replace(s), "\n")
	for i, line := range lines {
		body := strings.TrimLeft(line, " \t")
		if body != "" && strings.ContainsRune(lineStartMarkers, rune(body[0])) {
			lines[i] = line[:len(line)-len(body)] + `\` + body
		}
	}
	return strings.Join(lines, "\n")
}

// discordBody is an execute-webhook request. AllowedMentions with no parse
// types means nothing in the text pings anyone — not @everyone, not a role.
type discordBody struct {
	Content         string `json:"content"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

func (discord) post(ctx context.Context, client *http.Client, webhook, content string) postResult {
	body := discordBody{Content: content}
	body.AllowedMentions.Parse = []string{}
	buf, err := json.Marshal(body)
	if err != nil {
		return postResult{outcome: dropped, err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(buf))
	if err != nil {
		return postResult{outcome: dropped, err: errors.New("bad webhook request")}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return postResult{outcome: retry, err: stripURL(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		// Discord's bucket headers say when the next post would be refused;
		// wait it out rather than collect a 429.
		var wait time.Duration
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			wait = seconds(resp.Header.Get("X-RateLimit-Reset-After"))
		}
		return postResult{outcome: sent, wait: wait}
	case code == http.StatusTooManyRequests:
		var rl struct {
			RetryAfter float64 `json:"retry_after"`
		}
		wait := seconds(resp.Header.Get("Retry-After"))
		if json.Unmarshal(reply, &rl) == nil && rl.RetryAfter > 0 {
			wait = time.Duration(rl.RetryAfter * float64(time.Second))
		}
		return postResult{outcome: retry, wait: max(wait, time.Second/2), err: errors.New("rate limited")}
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound:
		// The webhook was deleted or its token revoked: retrying can't help.
		return postResult{outcome: dead, err: discordError(code, reply)}
	case code >= 500:
		return postResult{outcome: retry, err: discordError(code, reply)}
	default:
		// Any other 4xx refuses this message, not the webhook.
		return postResult{outcome: dropped, err: discordError(code, reply)}
	}
}

// discordError is the reason Discord gave ("Unknown Webhook"), or the status.
func discordError(code int, reply []byte) error {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(reply, &e) == nil && e.Message != "" {
		return fmt.Errorf("Discord: %s (HTTP %d)", e.Message, code) //nolint:staticcheck // shown to admins as is
	}
	return fmt.Errorf("Discord: HTTP %d", code) //nolint:staticcheck // shown to admins as is
}

// seconds parses a rate-limit header's (possibly fractional) seconds, capped
// so one odd header can't stall a webhook for long.
func seconds(v string) time.Duration {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return min(time.Duration(f*float64(time.Second)), maxWait)
}

// stripURL drops the request URL from a transport error: it carries the
// webhook's token, and errors get logged and stored.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
