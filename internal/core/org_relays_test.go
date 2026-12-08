package core

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MeshTender/MeshTender/internal/forward"
	"github.com/MeshTender/MeshTender/internal/secretbox"
	"github.com/MeshTender/MeshTender/internal/store"
)

// A made-up webhook, pasted the long way round (discordapp.com, a trailing
// slash), and its normalized form.
const (
	pastedWebhook = "https://discordapp.com/api/webhooks/111122223333444455/made-up-token_A/"
	storedWebhook = "https://discord.com/api/webhooks/111122223333444455/made-up-token_A"
	otherWebhook  = "https://discord.com/api/webhooks/999988887777666655/other-token"
)

// TestRelaySettings: an admin adds relays on Settings › Relays — Public, or one
// of the org's channels — to a Discord webhook, stored normalized and sealed
// and never shown back; one webhook can carry several channels, which the list
// says, but not the same channel twice; a URL that isn't a Discord webhook is
// refused without echoing it; an edit keeps the webhook unless given a new
// one; a plain member can't add one; and a relay can be deleted.
func TestRelaySettings(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	admin, sess := appLogin(t, ts, st, ctx, h.app, "relayadmin")
	member, memberSess := appLogin(t, ts, st, ctx, h.app, "relaymember")
	org, err := st.CreateOrg(ctx, "Relay Org", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddOrgMember(ctx, org.ID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}
	lake, err := st.CreateOrgChannel(ctx, org.ID, store.OrgChannel{Name: "#lakeshore"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(form url.Values, cookie *http.Cookie) *http.Response {
		return post(t, ts, h.app, "/orgs/"+org.Slug+"/relays", form, cookie)
	}
	lakeID := strconv.FormatInt(lake, 10)

	for _, form := range []url.Values{
		{"channel": {"public"}, "webhook": {pastedWebhook}, "show_path": {"1"}},
		{"channel": {lakeID}, "webhook": {storedWebhook}, "show_channel": {"1"}, "show_path": {"1"}},
	} {
		resp := add(form, sess)
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("add %s = %d", form.Get("channel"), resp.StatusCode)
		}
	}
	relays, err := st.ListChannelForwards(ctx, org.ID)
	if err != nil || len(relays) != 2 {
		t.Fatalf("relays = %+v, %v", relays, err)
	}
	for _, f := range relays {
		if hook, err := secretbox.Open(testMasterKey, f.WebhookSealed); err != nil || string(hook) != storedWebhook ||
			string(f.WebhookHash) != string(forward.WebhookHash(storedWebhook)) {
			t.Errorf("%s stored %q, %v; want the normalized webhook, sealed and hashed", relayName(f), hook, err)
		}
	}

	list := getBody(t, ts, h.app, "/orgs/"+org.Slug+"/settings/relays", sess)
	for _, want := range []string{
		"To the Discord webhook ending in 4455, which #lakeshore also posts to. Shows the path.",
		"To the Discord webhook ending in 4455, which Public also posts to. Shows the channel name and the path.",
	} {
		if !strings.Contains(list, want) {
			t.Errorf("the relay list lacks %q", want)
		}
	}
	if strings.Contains(list, "made-up-token") {
		t.Error("the relay list shows a webhook's token")
	}

	for want, form := range map[string]url.Values{
		"already posts to that webhook":   {"channel": {"public"}, "webhook": {storedWebhook}},
		"isn&#39;t a Discord webhook URL": {"channel": {"public"}, "webhook": {"https://evil.test/api/webhooks/1/leaked-token"}},
		"Paste the Discord webhook":       {"channel": {"public"}},
		"Choose Public or one of":         {"channel": {"999999"}, "webhook": {otherWebhook}},
	} {
		body := readBody(t, add(form, sess))
		if !strings.Contains(body, want) {
			t.Errorf("%v: refusal %q missing", form, want)
		}
		if strings.Contains(body, "leaked-token") || strings.Contains(body, "made-up-token") {
			t.Errorf("%v: the refused page echoes the webhook URL", form)
		}
	}

	add(url.Values{"channel": {lakeID}, "webhook": {otherWebhook}}, memberSess).Body.Close()
	if all, _ := st.ListChannelForwards(ctx, org.ID); len(all) != 2 {
		t.Errorf("a plain member added a relay: %d relays", len(all))
	}

	// An edit without a webhook keeps it; with one, replaces it.
	public := relays[0]
	editURL := "/orgs/" + org.Slug + "/relays/" + strconv.FormatInt(public.ID, 10)
	if page := getBody(t, ts, h.app, "/orgs/"+org.Slug+"/settings/relays/"+strconv.FormatInt(public.ID, 10), sess); !strings.Contains(page, "keep the current webhook, which ends in 4455") {
		t.Error("the edit page doesn't say which webhook is kept")
	}
	post(t, ts, h.app, editURL, url.Values{"channel": {"public"}, "show_channel": {"1"}}, sess).Body.Close()
	if f, _ := st.GetChannelForward(ctx, org.ID, public.ID); f == nil || !f.ShowChannel || f.ShowPath ||
		string(f.WebhookHash) != string(forward.WebhookHash(storedWebhook)) {
		t.Errorf("after an edit without a webhook: %+v; want the toggles changed and the webhook kept", f)
	}
	post(t, ts, h.app, editURL, url.Values{"channel": {"public"}, "webhook": {otherWebhook}}, sess).Body.Close()
	if f, _ := st.GetChannelForward(ctx, org.ID, public.ID); f == nil || string(f.WebhookHash) != string(forward.WebhookHash(otherWebhook)) {
		t.Errorf("after an edit with a new webhook: %+v", f)
	}

	post(t, ts, h.app, editURL+"/delete", nil, sess).Body.Close()
	if _, err := st.GetChannelForward(ctx, org.ID, public.ID); err == nil {
		t.Error("the relay wasn't deleted")
	}
}

// TestRelayStopped: a relay whose webhook Discord refused shows as stopped,
// with the reason in plain words, on the list and its page; a new webhook
// starts it again.
func TestRelayStopped(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	admin, sess := appLogin(t, ts, st, ctx, h.app, "stoppedadmin")
	org, err := st.CreateOrg(ctx, "Stopped Org", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	add := post(t, ts, h.app, "/orgs/"+org.Slug+"/relays", url.Values{"channel": {"public"}, "webhook": {storedWebhook}}, sess)
	add.Body.Close()
	if err := st.MarkForwardWebhookFailed(ctx, forward.WebhookHash(storedWebhook), "Discord: Unknown Webhook (HTTP 404)", time.Now()); err != nil {
		t.Fatal(err)
	}
	relays, err := st.ListChannelForwards(ctx, org.ID)
	if err != nil || len(relays) != 1 {
		t.Fatalf("relays = %+v, %v", relays, err)
	}
	id := strconv.FormatInt(relays[0].ID, 10)

	list := getBody(t, ts, h.app, "/orgs/"+org.Slug+"/settings/relays", sess)
	if !strings.Contains(list, `data-testid="relay-stopped"`) || !strings.Contains(list, "Discord says this webhook no longer exists, so nothing is being posted.") {
		t.Error("the list doesn't show the relay stopped, with why")
	}
	page := getBody(t, ts, h.app, "/orgs/"+org.Slug+"/settings/relays/"+id, sess)
	if !strings.Contains(page, `data-testid="relay-stopped-alert"`) || !strings.Contains(page, "because Discord says this webhook no longer exists.") {
		t.Error("the relay's page doesn't say it stopped, or why")
	}

	post(t, ts, h.app, "/orgs/"+org.Slug+"/relays/"+id, url.Values{"channel": {"public"}, "webhook": {otherWebhook}}, sess).Body.Close()
	if list := getBody(t, ts, h.app, "/orgs/"+org.Slug+"/settings/relays", sess); strings.Contains(list, `data-testid="relay-stopped"`) {
		t.Error("a new webhook didn't restart the relay")
	}
}

// TestRelayNotes: the list explains that relays need an approved observer
// until the org has one; the form warns about a private channel; and the
// Channels page lists the built-in Public channel, with no edit or delete.
func TestRelayNotes(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	admin, sess := appLogin(t, ts, st, ctx, h.app, "notesadmin")
	org, err := st.CreateOrg(ctx, "Notes Org", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := st.CreateOrgChannel(ctx, org.ID, store.OrgChannel{Name: "Ops", SecretSealed: []byte("sealed")})
	if err != nil {
		t.Fatal(err)
	}
	relays := "/orgs/" + org.Slug + "/settings/relays"
	if !strings.Contains(getBody(t, ts, h.app, relays, sess), `data-testid="relay-no-observer"`) {
		t.Error("no note that relays need an observer")
	}
	if err := st.CreateOrgObserver(ctx, org.ID, "Roof", strings.Repeat("ab", 32), admin.ID); err != nil {
		t.Fatal(err)
	}
	observers, err := st.ListOrgObservers(ctx, org.ID, store.ObserversAll)
	if err != nil || len(observers) != 1 {
		t.Fatalf("observers = %+v, %v", observers, err)
	}
	if err := st.ApproveOrgObserver(ctx, org.ID, observers[0].ID, "Roof", nil, admin.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(getBody(t, ts, h.app, relays, sess), `data-testid="relay-no-observer"`) {
		t.Error("the observer note stays after one is approved")
	}

	// A refused private relay re-shows the form with the warning showing.
	body := readBody(t, post(t, ts, h.app, "/orgs/"+org.Slug+"/relays",
		url.Values{"channel": {strconv.FormatInt(ops, 10)}, "webhook": {"not a url"}}, sess))
	if !strings.Contains(body, `data-testid="relay-private-warning">`) || strings.Contains(body, `data-testid="relay-private-warning" hidden`) {
		t.Error("the private-channel warning isn't showing for a private channel")
	}
	if strings.Contains(getBody(t, ts, h.app, relays+"/new", sess), `data-testid="relay-private-warning">`) {
		t.Error("the private-channel warning shows for Public")
	}

	channels := getBody(t, ts, h.app, "/orgs/"+org.Slug+"/settings/channels", sess)
	i := strings.Index(channels, `data-testid="channel-public"`)
	if i < 0 {
		t.Fatal("the Channels page doesn't list Public")
	}
	public := channels[i : strings.Index(channels[i:], `data-testid="channel-row"`)+i]
	if strings.Contains(public, "channel-edit") || strings.Contains(public, "channel-delete") {
		t.Error("the Public row can be edited or deleted")
	}
}
