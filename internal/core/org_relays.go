package core

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/MeshTender/MeshTender/internal/forward"
	"github.com/MeshTender/MeshTender/internal/secretbox"
	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// Settings › Relays: an org's channels posted to Discord as its approved
// observers hear them (store.ChannelForward; the forwarding is
// internal/forward). The webhook URL is a credential, so it's sealed and never
// shown back; a relay is named by the webhook's ID, which isn't secret.

// relayPublic is the channel choice for the built-in Public channel.
const relayPublic = "public"

// relayForm is the relay form's values: a relay's own, or what was submitted
// when it's re-shown with an error. Channel is relayPublic or an org channel's
// id. Webhook is only ever what was typed.
type relayForm struct {
	Channel, Webhook      string
	ShowChannel, ShowPath bool
}

func relayFormFrom(f store.ChannelForward) relayForm {
	form := relayForm{Channel: relayPublic, ShowChannel: f.ShowChannel, ShowPath: f.ShowPath}
	if f.OrgChannelID != nil {
		form.Channel = strconv.FormatInt(*f.OrgChannelID, 10)
	}
	return form
}

// relayChannel is a choice in the relay form's channel list.
type relayChannel struct {
	Value, Name string
	Private     bool
}

func relayChannels(channels []store.OrgChannel) []relayChannel {
	out := []relayChannel{{Value: relayPublic, Name: "Public"}}
	for _, c := range channels {
		out = append(out, relayChannel{Value: strconv.FormatInt(c.ID, 10), Name: c.Name, Private: !c.Hashtag()})
	}
	return out
}

// relayRow is a relay in the Settings list.
type relayRow struct {
	store.ChannelForward
	Name    string
	Private bool
	// WebhookEnd is the end of the webhook's ID, to tell webhooks apart.
	WebhookEnd string
	// Summary says where it posts and what each post shows.
	Summary string
	// Reason is why Discord refused the webhook, for a stopped relay: a
	// sentence starting "Discord".
	Reason string
}

// relayRows describes an org's relays. ≤ store.MaxChannelForwards, so the
// shared-webhook scan is small.
func (s *Handlers) relayRows(forwards []store.ChannelForward, channels []store.OrgChannel) []relayRow {
	private := map[int64]bool{}
	for _, c := range channels {
		private[c.ID] = !c.Hashtag()
	}
	rows := make([]relayRow, len(forwards))
	for i, f := range forwards {
		r := relayRow{ChannelForward: f, Name: relayName(f), WebhookEnd: s.webhookEnd(f), Reason: refusal(f.LastError)}
		if f.OrgChannelID != nil {
			r.Private = private[*f.OrgChannelID]
		}
		rows[i] = r
	}
	for i := range rows {
		var shared []string
		for j := range rows {
			if i != j && string(rows[i].WebhookHash) == string(rows[j].WebhookHash) {
				shared = append(shared, rows[j].Name)
			}
		}
		rows[i].Summary = relaySummary(rows[i], shared)
	}
	return rows
}

// relaySummary is a relay row's description: "To the Discord webhook ending in
// 4821, which Public also posts to. Shows the path."
func relaySummary(r relayRow, shared []string) string {
	var b strings.Builder
	b.WriteString("To the Discord webhook")
	if r.WebhookEnd != "" {
		b.WriteString(" ending in " + r.WebhookEnd)
	}
	switch len(shared) {
	case 0:
	case 1:
		b.WriteString(", which " + shared[0] + " also posts to")
	default:
		b.WriteString(", which " + strings.Join(shared[:len(shared)-1], ", ") + " and " + shared[len(shared)-1] + " also post to")
	}
	b.WriteString(".")
	switch {
	case r.ShowChannel && r.ShowPath:
		b.WriteString(" Shows the channel name and the path.")
	case r.ShowChannel:
		b.WriteString(" Shows the channel name.")
	case r.ShowPath:
		b.WriteString(" Shows the path.")
	}
	return b.String()
}

// refusal says in plain words why Discord refused a webhook, from the error
// the forwarder recorded ("Discord: Unknown Webhook (HTTP 404)").
func refusal(lastError string) string {
	switch {
	case lastError == "":
		return ""
	case strings.Contains(lastError, "Unknown Webhook") || strings.Contains(lastError, "HTTP 404"):
		return "Discord says this webhook no longer exists"
	case strings.Contains(lastError, "Invalid Webhook Token") || strings.Contains(lastError, "HTTP 401"):
		return "Discord no longer accepts this webhook's token"
	}
	return "Discord refused this webhook (" + strings.TrimPrefix(lastError, "Discord: ") + ")"
}

func relayName(f store.ChannelForward) string {
	if f.OrgChannelID == nil {
		return "Public"
	}
	return f.ChannelName
}

// webhookEnd is the last four digits of a relay's webhook ID, or "" if it
// can't be read.
func (s *Handlers) webhookEnd(f store.ChannelForward) string {
	webhook, err := secretbox.Open(s.Cfg.MasterKey, f.WebhookSealed)
	if err != nil {
		return ""
	}
	id := forward.WebhookID(f.Kind, string(webhook))
	return id[max(0, len(id)-4):]
}

// relaySettingsURL is Settings › Relays, or one relay's page there.
func relaySettingsURL(slug string, id int64) string {
	if id == 0 {
		return settingsURL(slug, "relays")
	}
	return settingsURL(slug, "relays") + "/" + strconv.FormatInt(id, 10)
}

// pageNewRelay is the list's New page.
func (s *Handlers) pageNewRelay(w http.ResponseWriter, r *http.Request) {
	if org, ok := s.requireSettings(w, r); ok {
		s.renderSettings(w, r, org, "relays", map[string]any{"New": true, "RelayForm": relayForm{Channel: relayPublic, ShowPath: true}})
	}
}

// pageRelay edits one relay.
func (s *Handlers) pageRelay(w http.ResponseWriter, r *http.Request) {
	org, ok := s.requireSettings(w, r)
	if !ok {
		return
	}
	f, ok := s.settingsRelay(w, r, org)
	if !ok {
		return
	}
	s.renderRelayEdit(w, r, org, f, relayFormFrom(*f), "")
}

// settingsRelay loads the {fid} relay of org, writing a 404 if it isn't one.
func (s *Handlers) settingsRelay(w http.ResponseWriter, r *http.Request, org *store.Org) (*store.ChannelForward, bool) {
	fid, err := strconv.ParseInt(chi.URLParam(r, "fid"), 10, 64)
	if err != nil {
		s.NotFound(w, r)
		return nil, false
	}
	f, err := s.Store.GetChannelForward(r.Context(), org.ID, fid)
	if errors.Is(err, store.ErrNotFound) {
		s.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		s.ServerError(w, r, "Couldn't load the relay.", err)
		return nil, false
	}
	return f, true
}

func (s *Handlers) renderRelayEdit(w http.ResponseWriter, r *http.Request, org *store.Org, f *store.ChannelForward, form relayForm, msg string) {
	row := s.relayRows([]store.ChannelForward{*f}, nil)[0]
	s.renderSettings(w, r, org, "relays", map[string]any{"RelayEdit": row, "RelayForm": form, "RelayError": msg})
}

// parseRelayForm validates the form. A webhook is required unless keepHook
// (an edit keeps its webhook when none is typed). msg is a user-facing error.
func (s *Handlers) parseRelayForm(r *http.Request, channels []store.OrgChannel, keepHook bool) (form relayForm, f store.ChannelForward, msg string) {
	form = relayForm{Channel: r.FormValue("channel"), Webhook: strings.TrimSpace(r.FormValue("webhook")),
		ShowChannel: r.FormValue("show_channel") != "", ShowPath: r.FormValue("show_path") != ""}
	f = store.ChannelForward{ShowChannel: form.ShowChannel, ShowPath: form.ShowPath}
	if form.Channel != relayPublic {
		id, err := strconv.ParseInt(form.Channel, 10, 64)
		found := false
		for _, c := range channels {
			found = found || (err == nil && c.ID == id)
		}
		if !found {
			return form, f, "Choose Public or one of this organization's channels."
		}
		f.OrgChannelID = &id
	}
	if form.Webhook == "" {
		if keepHook {
			return form, f, ""
		}
		return form, f, "Paste the Discord webhook's URL."
	}
	webhook, err := forward.NormalizeWebhook(store.ForwardKindDiscord, form.Webhook)
	if err != nil {
		return form, f, "That isn't a Discord webhook URL. It starts with https://discord.com/api/webhooks/."
	}
	form.Webhook = webhook
	f.Kind, f.WebhookHash = store.ForwardKindDiscord, forward.WebhookHash(webhook)
	return form, f, ""
}

// sealWebhook seals the form's webhook (normalized by parseRelayForm) into f.
// ok is false once it has responded with a server error.
func (s *Handlers) sealWebhook(w http.ResponseWriter, r *http.Request, f *store.ChannelForward, form relayForm) bool {
	var err error
	if f.WebhookSealed, err = secretbox.Seal(s.Cfg.MasterKey, []byte(form.Webhook)); err != nil {
		s.ServerError(w, r, "Couldn't store the webhook.", err)
		return false
	}
	return true
}

// relayWriteError turns a store error into a user-facing message; ok is
// false once it has responded itself.
func (s *Handlers) relayWriteError(w http.ResponseWriter, r *http.Request, err error) (msg string, ok bool) {
	switch {
	case err == nil:
		return "", true
	case errors.Is(err, store.ErrDuplicate):
		return "This channel already posts to that webhook.", true
	case errors.Is(err, store.ErrForwardLimit):
		return "This organization has the most relays it can have.", true
	case errors.Is(err, store.ErrNotFound):
		return "Choose Public or one of this organization's channels.", true
	}
	s.ServerError(w, r, "Couldn't save the relay.", err)
	return "", false
}

// handleCreateRelay adds a relay.
func (s *Handlers) handleCreateRelay(w http.ResponseWriter, r *http.Request) {
	org, channels, ok := s.relayAdmin(w, r)
	if !ok {
		return
	}
	form, f, msg := s.parseRelayForm(r, channels, false)
	if msg == "" {
		if !s.sealWebhook(w, r, &f, form) {
			return
		}
		_, err := s.Store.CreateChannelForward(r.Context(), org.ID, f)
		if msg, ok = s.relayWriteError(w, r, err); !ok {
			return
		}
	}
	if msg != "" {
		form.Webhook = "" // a credential: never echo it back into the page
		s.renderSettings(w, r, org, "relays", map[string]any{"New": true, "RelayForm": form, "RelayError": msg})
		return
	}
	web.RedirectOK(w, r, relaySettingsURL(org.Slug, 0), "Relay added.")
}

// handleUpdateRelay edits a relay, keeping its webhook unless a new one is
// typed in (which also restarts a stopped relay).
func (s *Handlers) handleUpdateRelay(w http.ResponseWriter, r *http.Request) {
	org, channels, ok := s.relayAdmin(w, r)
	if !ok {
		return
	}
	current, ok := s.settingsRelay(w, r, org)
	if !ok {
		return
	}
	form, f, msg := s.parseRelayForm(r, channels, true)
	if msg == "" {
		if form.Webhook != "" && !s.sealWebhook(w, r, &f, form) {
			return
		}
		err := s.Store.UpdateChannelForward(r.Context(), org.ID, current.ID, f)
		if msg, ok = s.relayWriteError(w, r, err); !ok {
			return
		}
	}
	if msg != "" {
		form.Webhook = ""
		s.renderRelayEdit(w, r, org, current, form, msg)
		return
	}
	web.RedirectOK(w, r, relaySettingsURL(org.Slug, 0), "Relay saved.")
}

// handleDeleteRelay removes a relay.
func (s *Handlers) handleDeleteRelay(w http.ResponseWriter, r *http.Request) {
	org, _, ok := s.relayAdmin(w, r)
	if !ok {
		return
	}
	fid, err := strconv.ParseInt(chi.URLParam(r, "fid"), 10, 64)
	if err != nil {
		s.NotFound(w, r)
		return
	}
	if err := s.Store.DeleteChannelForward(r.Context(), org.ID, fid); errors.Is(err, store.ErrNotFound) {
		s.NotFound(w, r)
		return
	} else if err != nil {
		s.ServerError(w, r, "Couldn't delete the relay.", err)
		return
	}
	web.RedirectOK(w, r, relaySettingsURL(org.Slug, 0), "Relay deleted.")
}

// relayAdmin resolves the org for a relay write (admins only) and its
// channels, the choices besides Public.
func (s *Handlers) relayAdmin(w http.ResponseWriter, r *http.Request) (*store.Org, []store.OrgChannel, bool) {
	orgID, ok := s.requireOrgAdmin(w, r)
	if !ok {
		return nil, nil, false
	}
	org, err := s.Store.GetOrg(r.Context(), orgID)
	if err != nil {
		s.NotFound(w, r)
		return nil, nil, false
	}
	channels, err := s.Store.ListOrgChannels(r.Context(), orgID)
	if err != nil {
		s.ServerError(w, r, "Couldn't load channels.", err)
		return nil, nil, false
	}
	return org, channels, true
}
