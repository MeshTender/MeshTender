package core

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// Settings › Integrations: the outside apps an org has connected, which can
// read its information with the token the consent screen (oauth.go) led to,
// and the approved ones it could connect. Not to be confused with Relays,
// which post channel messages to Discord.

const settingsIntegrations = "integrations"

// orgConnectionRow is a connected integration as the settings page shows it.
type orgConnectionRow struct {
	store.OrgConnection
	Scopes []store.IntegrationScope
	// LastUsed is zero until the integration first uses its token.
	LastUsed time.Time
}

// integrationsSettingsData loads the Integrations section: what's connected,
// what could be, and the integration just connected when it sends the admin
// back with ?integration=<client ID>.
func (s *Handlers) integrationsSettingsData(ctx context.Context, r *http.Request, org *store.Org, data map[string]any) error {
	conns, err := s.Store.ListOrgConnections(ctx, org.ID)
	if err != nil {
		return err
	}
	connectable, err := s.Store.ListConnectableIntegrations(ctx, org.ID)
	if err != nil {
		return err
	}
	rows := make([]orgConnectionRow, len(conns))
	back := r.URL.Query().Get("integration")
	for n, c := range conns {
		rows[n] = orgConnectionRow{OrgConnection: c, Scopes: store.ScopesNamed(c.Grant.Scopes)}
		if c.Grant.LastUsedAt != nil {
			rows[n].LastUsed = *c.Grant.LastUsedAt
		}
		if back != "" && c.Integration.ClientID == back {
			data["JustConnected"] = c.Integration.Name
		}
	}
	// Connect redirects to each integration's own site, which the browser
	// checks against form-action.
	var origins []string
	for _, i := range connectable {
		if u, err := url.Parse(i.InitiateURL); err == nil && u.Host != "" {
			if o := u.Scheme + "://" + u.Host; !slices.Contains(origins, o) {
				origins = append(origins, o)
			}
		}
	}
	data["Connections"] = rows
	data["Connectable"] = connectable
	data["FormActionOrigins"] = origins
	return nil
}

// handleConnectIntegration starts connecting an integration: it remembers the
// org, so the consent screen pre-selects it, and sends the admin to the
// integration, which starts the OAuth flow from its side.
func (s *Handlers) handleConnectIntegration(w http.ResponseWriter, r *http.Request) {
	org, ok := s.requireSettings(w, r)
	if !ok {
		return
	}
	back := settingsURL(org.Slug, settingsIntegrations)
	i, err := s.Store.GetIntegrationByClientID(r.Context(), chi.URLParam(r, "clientID"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && i.Status != store.IntegrationActive) {
		web.RedirectErr(w, r, back, "That integration isn't available.")
		return
	}
	if err != nil {
		s.ServerError(w, r, "Couldn't load the integration.", err)
		return
	}
	s.Auth.Sessions.Put(r.Context(), sessKeyConnectOrg, org.ID)
	http.Redirect(w, r, i.InitiateURL, http.StatusSeeOther) //nolint:gosec // G710: the integration's registered connect URL, approved by a site admin
}

// handleDisconnectIntegration revokes the org's grant: the integration's token
// stops working at once. Reconnecting later starts over with a new token.
func (s *Handlers) handleDisconnectIntegration(w http.ResponseWriter, r *http.Request) {
	org, ok := s.requireSettings(w, r)
	if !ok {
		return
	}
	back := settingsURL(org.Slug, settingsIntegrations)
	gid, err := strconv.ParseInt(chi.URLParam(r, "gid"), 10, 64)
	if err != nil {
		s.NotFound(w, r)
		return
	}
	revoked, err := s.Store.RevokeOrgGrant(r.Context(), org.ID, gid)
	if err != nil {
		s.ServerError(w, r, "Couldn't disconnect the integration.", err)
		return
	}
	if !revoked {
		web.RedirectErr(w, r, back, "That integration was already disconnected.")
		return
	}
	web.LogAudit(r, "integration disconnected", "org", org.ID, "grant", gid,
		"user", s.Auth.CurrentUserID(r.Context()))
	web.RedirectOK(w, r, back, "Disconnected. It can't see this organization's information any more.")
}

// pageOrgIntegrations is Guide › Our integrations, for members: the
// integrations their org has connected and what each can see. The admins
// decide, but it's the members' repeaters whose information leaves MeshTender,
// so they should be able to find out. Members only, and only on the app host;
// the public Guide never lists it.
func (s *Handlers) pageOrgIntegrations(w http.ResponseWriter, r *http.Request) {
	data, id, member, ok := s.guidePage(w, r, "guide-integrations")
	if !ok {
		return
	}
	if !member {
		s.NotFound(w, r)
		return
	}
	conns, err := s.Store.ListOrgConnections(r.Context(), id)
	if err != nil {
		s.ServerError(w, r, "could not load integrations", err)
		return
	}
	// A turned-off integration can't read anything, so it isn't listed.
	var rows []orgConnectionRow
	for _, c := range conns {
		if c.Integration.Status == store.IntegrationActive {
			rows = append(rows, orgConnectionRow{OrgConnection: c, Scopes: store.ScopesNamed(c.Grant.Scopes)})
		}
	}
	data["Connections"] = rows
	s.Render(w, r, "org_guide_integrations.html", data)
}
