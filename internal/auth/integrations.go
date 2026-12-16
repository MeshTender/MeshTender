package auth

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// The developer side of integrations: members with the build-integrations
// capability register and maintain their apps here, on the auth host, next to
// their other account settings. A site admin approves them elsewhere
// (/admin/integrations on the app host); org admins connect them from org
// settings.

const (
	maxIntegrationName        = 80
	maxIntegrationDescription = 500
	maxIntegrationURL         = 2000
)

// integrationsPath is the developer page's root.
const integrationsPath = "/account/integrations"

// requireBuildIntegrations 404s for anyone without the capability, so the pages
// don't advertise themselves to everyone else.
func (s *Handlers) requireBuildIntegrations(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := s.Store.GetUserByID(r.Context(), s.Auth.CurrentUserID(r.Context()))
		if err != nil || !u.CapBuildIntegrations {
			s.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// integrationRoutes mounts the developer pages. The caller has already required
// a signed-in session.
func (s *Handlers) integrationRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(s.requireBuildIntegrations)
		r.Get(integrationsPath, s.pageIntegrations)
		r.Get(integrationsPath+"/new", s.pageNewIntegration)
		r.Post(integrationsPath, s.handleCreateIntegration)
		r.Get(integrationsPath+"/{clientID}", s.pageIntegration)
		r.Post(integrationsPath+"/{clientID}", s.handleSaveIntegration)
		r.Post(integrationsPath+"/{clientID}/secret", s.handleRotateIntegrationSecret)
	})
}

func (s *Handlers) pageIntegrations(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListOwnedIntegrations(r.Context(), s.Auth.CurrentUserID(r.Context()))
	if err != nil {
		s.ServerError(w, r, "could not load integrations", err)
		return
	}
	s.Render(w, r, "integrations.html", map[string]any{
		"Integrations": list,
		"AtLimit":      len(list) >= store.MaxIntegrationsPerOwner,
		"Limit":        store.MaxIntegrationsPerOwner,
	})
}

func (s *Handlers) pageNewIntegration(w http.ResponseWriter, r *http.Request) {
	s.renderIntegrationForm(w, r, store.IntegrationDetails{}, "")
}

// renderIntegrationForm shows the registration form, with what the person typed
// and an error when a save failed.
func (s *Handlers) renderIntegrationForm(w http.ResponseWriter, r *http.Request, d store.IntegrationDetails, errMsg string) {
	s.Render(w, r, "integration.html", map[string]any{
		"New":          true,
		"Details":      d,
		"RedirectText": strings.Join(d.RedirectURIs, "\n"),
		"FormError":    errMsg,
		"MaxRedirects": store.MaxRedirectURIs,
	})
}

func (s *Handlers) handleCreateIntegration(w http.ResponseWriter, r *http.Request) {
	d, errMsg := integrationDetailsFromForm(r)
	if errMsg != "" {
		s.renderIntegrationForm(w, r, d, errMsg)
		return
	}
	i, err := s.Store.CreateIntegration(r.Context(), s.Auth.CurrentUserID(r.Context()), d)
	if errors.Is(err, store.ErrIntegrationLimit) {
		web.RedirectErr(w, r, integrationsPath, "You've registered as many integrations as one account can have.")
		return
	}
	if err != nil {
		s.ServerError(w, r, "could not register integration", err)
		return
	}
	web.RedirectOK(w, r, integrationsPath+"/"+i.ClientID,
		"Registered. Generate a client secret, then ask a MeshTender site admin to approve it.")
}

// ownedIntegration loads the integration named in the URL, 404ing unless the
// current user owns it.
func (s *Handlers) ownedIntegration(w http.ResponseWriter, r *http.Request) (store.Integration, bool) {
	i, err := s.Store.GetIntegrationByClientID(r.Context(), chi.URLParam(r, "clientID"))
	uid := s.Auth.CurrentUserID(r.Context())
	if err != nil || i.OwnerID == nil || *i.OwnerID != uid {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.ServerError(w, r, "could not load integration", err)
			return store.Integration{}, false
		}
		s.NotFound(w, r)
		return store.Integration{}, false
	}
	return i, true
}

func (s *Handlers) pageIntegration(w http.ResponseWriter, r *http.Request) {
	i, ok := s.ownedIntegration(w, r)
	if !ok {
		return
	}
	s.renderIntegration(w, r, i, i.IntegrationDetails, "", "")
}

// renderIntegration shows one integration. details is what the edit form shows
// (the stored values, or what the person typed when a save failed). newSecret
// is set only on the response to generating one: it's never stored, so this is
// the only time it can be shown.
func (s *Handlers) renderIntegration(w http.ResponseWriter, r *http.Request, i store.Integration, details store.IntegrationDetails, errMsg, newSecret string) {
	s.Render(w, r, "integration.html", map[string]any{
		"Integration":  i,
		"Details":      details,
		"RedirectText": strings.Join(details.RedirectURIs, "\n"),
		"FormError":    errMsg,
		"NewSecret":    newSecret,
		"Scopes":       store.ScopesNamed(i.AllowedScopes),
		"MaxRedirects": store.MaxRedirectURIs,
		"Endpoints":    s.oauthEndpoints(r),
	})
}

func (s *Handlers) handleSaveIntegration(w http.ResponseWriter, r *http.Request) {
	i, ok := s.ownedIntegration(w, r)
	if !ok {
		return
	}
	d, errMsg := integrationDetailsFromForm(r)
	if errMsg != "" {
		s.renderIntegration(w, r, i, d, errMsg, "")
		return
	}
	uid := s.Auth.CurrentUserID(r.Context())
	saved, err := s.Store.UpdateIntegrationDetails(r.Context(), i.ID, uid, d)
	if err != nil {
		s.ServerError(w, r, "could not save integration", err)
		return
	}
	// Where codes may be sent is the most sensitive thing an owner can change,
	// so keep a record of every change to it.
	if !slices.Equal(i.RedirectURIs, saved.RedirectURIs) {
		slog.InfoContext(r.Context(), "integration redirect URIs changed",
			"integration", i.ClientID, "user", uid, "from", i.RedirectURIs, "to", saved.RedirectURIs)
	}
	web.RedirectOK(w, r, integrationsPath+"/"+i.ClientID, "Saved.")
}

func (s *Handlers) handleRotateIntegrationSecret(w http.ResponseWriter, r *http.Request) {
	i, ok := s.ownedIntegration(w, r)
	if !ok {
		return
	}
	secret, err := s.Store.RotateIntegrationSecret(r.Context(), i.ID, s.Auth.CurrentUserID(r.Context()))
	if err != nil {
		s.ServerError(w, r, "could not generate a secret", err)
		return
	}
	slog.InfoContext(r.Context(), "integration secret rotated", "integration", i.ClientID)
	i, err = s.Store.GetIntegration(r.Context(), i.ID)
	if err != nil {
		s.ServerError(w, r, "could not load integration", err)
		return
	}
	// Rendered rather than redirected, so the secret never appears in a URL.
	// The auth host already marks every page no-store.
	s.renderIntegration(w, r, i, i.IntegrationDetails, "", secret)
}

// integrationDetailsFromForm reads and checks the registration form. It returns
// what was typed either way, so a failed save can show it again.
func integrationDetailsFromForm(r *http.Request) (store.IntegrationDetails, string) {
	d := store.IntegrationDetails{
		Name:        strings.TrimSpace(r.FormValue("name")),
		Description: strings.TrimSpace(r.FormValue("description")),
		HomepageURL: strings.TrimSpace(r.FormValue("homepage_url")),
		InitiateURL: strings.TrimSpace(r.FormValue("initiate_url")),
	}
	for _, line := range strings.Split(r.FormValue("redirect_uris"), "\n") {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(d.RedirectURIs, line) {
			d.RedirectURIs = append(d.RedirectURIs, line)
		}
	}
	switch {
	case d.Name == "" || utf8.RuneCountInString(d.Name) > maxIntegrationName:
		return d, "Give the integration a name of up to 80 characters."
	case utf8.RuneCountInString(d.Description) > maxIntegrationDescription:
		return d, "Keep the description to 500 characters."
	case d.HomepageURL != "" && !validIntegrationURL(d.HomepageURL):
		return d, "The homepage must be an https:// address."
	case !validIntegrationURL(d.InitiateURL):
		return d, "The connect URL must be an https:// address. It's where MeshTender sends an organization admin to start connecting."
	case len(d.RedirectURIs) == 0:
		return d, "Add at least one redirect URI."
	case len(d.RedirectURIs) > store.MaxRedirectURIs:
		return d, "List at most 5 redirect URIs."
	}
	for _, u := range d.RedirectURIs {
		if !validIntegrationURL(u) {
			return d, "Each redirect URI must be a full https:// address with no #fragment: " + u
		}
	}
	return d, ""
}

// validIntegrationURL reports whether s is an address an integration may
// register: absolute https with a host, no credentials and no fragment (a
// redirect URI can't have one, RFC 6749 §3.1.2). Plain http is allowed only
// for the developer's own machine, so a local build can be tested.
func validIntegrationURL(s string) bool {
	if len(s) > maxIntegrationURL || strings.Contains(s, "#") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		return host == "localhost" || (ip != nil && ip.IsLoopback())
	default:
		return false
	}
}

// oauthEndpoint is one of the URLs an integration calls, for its developer.
type oauthEndpoint struct{ Name, URL string }

// oauthEndpoints are the URLs an integration needs: the consent screen on the
// app host, where org admins are signed in, and the token and revocation
// endpoints on the API host, which its server calls.
func (s *Handlers) oauthEndpoints(r *http.Request) []oauthEndpoint {
	app, api := s.Origin(r, s.Cfg.PrimaryHost), s.Origin(r, s.Cfg.APIHost)
	return []oauthEndpoint{
		{"Authorization", app + "/oauth/authorize"},
		{"Token", api + "/oauth/token"},
		{"Revocation", api + "/oauth/revoke"},
	}
}
