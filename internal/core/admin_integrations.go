package core

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/MeshTender/MeshTender/internal/auth"
	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// The site admin's side of integrations: every registered app, approving one
// (and choosing which scopes it may ask for), disabling it, and handing it to
// another owner. Members register and edit their own on the auth host
// (internal/auth/integrations.go). Mounted under capUsers: letting an outside
// app ask organizations for their data is a trust decision on the same level
// as granting capabilities.

const adminIntegrationsPath = "/admin/integrations"

// integrationStatusFilters are the list's filter choices, "" meaning all.
var integrationStatusFilters = []string{"", store.IntegrationPending, store.IntegrationActive, store.IntegrationDisabled}

func (s *Handlers) pageAdminIntegrations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	if !slices.Contains(integrationStatusFilters, status) {
		status = ""
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	page, more, err := s.Store.ListIntegrationsPage(r.Context(), status, before)
	if err != nil {
		s.ServerError(w, r, "could not load integrations", err)
		return
	}
	next := ""
	if more {
		v := url.Values{"before": {strconv.FormatInt(page[len(page)-1].ID, 10)}}
		if status != "" {
			v.Set("status", status)
		}
		next = adminIntegrationsPath + "?" + v.Encode()
	}
	s.Render(w, r, "admin_integrations.html", map[string]any{
		"Integrations": page,
		"Status":       status,
		"NextPage":     next,
	})
}

// adminIntegration loads the integration named in the URL, or 404s.
func (s *Handlers) adminIntegration(w http.ResponseWriter, r *http.Request) (store.IntegrationListing, bool) {
	l, err := s.Store.GetIntegrationListing(r.Context(), chi.URLParam(r, "clientID"))
	if errors.Is(err, store.ErrNotFound) {
		s.NotFound(w, r)
		return l, false
	}
	if err != nil {
		s.ServerError(w, r, "could not load integration", err)
		return l, false
	}
	return l, true
}

func (s *Handlers) pageAdminIntegration(w http.ResponseWriter, r *http.Request) {
	l, ok := s.adminIntegration(w, r)
	if !ok {
		return
	}
	type scopeChoice struct {
		store.IntegrationScope
		Checked bool
	}
	choices := make([]scopeChoice, 0, len(store.IntegrationScopes))
	for _, sc := range store.IntegrationScopes {
		// A pending integration starts with every scope ticked: there's only one
		// so far, and an approval that grants nothing is never what's wanted.
		checked := slices.Contains(l.AllowedScopes, sc.Name) || l.Status == store.IntegrationPending
		choices = append(choices, scopeChoice{sc, checked})
	}
	s.Render(w, r, "admin_integration.html", map[string]any{
		"Integration": l,
		"Scopes":      choices,
	})
}

func (s *Handlers) handleApproveIntegration(w http.ResponseWriter, r *http.Request) {
	l, ok := s.adminIntegration(w, r)
	if !ok {
		return
	}
	back := adminIntegrationsPath + "/" + l.ClientID
	if err := r.ParseForm(); err != nil {
		web.RedirectErr(w, r, back, "Couldn't read the form.")
		return
	}
	scopes := r.PostForm["scope"]
	if len(scopes) == 0 {
		web.RedirectErr(w, r, back, "Choose at least one thing it may ask for.")
		return
	}
	admin := s.Auth.CurrentUserID(r.Context())
	err := s.Store.ApproveIntegration(r.Context(), l.ID, admin, scopes)
	if errors.Is(err, store.ErrUnknownScope) {
		web.RedirectErr(w, r, back, "That isn't something an integration can ask for.")
		return
	}
	if err != nil {
		s.ServerError(w, r, "could not approve integration", err)
		return
	}
	slog.InfoContext(r.Context(), "integration approved", "integration", l.ClientID, "admin", admin, "scopes", scopes)
	web.RedirectOK(w, r, back, "Approved. Organizations can connect it now.")
}

func (s *Handlers) handleDisableIntegration(w http.ResponseWriter, r *http.Request) {
	l, ok := s.adminIntegration(w, r)
	if !ok {
		return
	}
	if err := s.Store.DisableIntegration(r.Context(), l.ID); err != nil {
		s.ServerError(w, r, "could not disable integration", err)
		return
	}
	slog.InfoContext(r.Context(), "integration disabled", "integration", l.ClientID, "admin", s.Auth.CurrentUserID(r.Context()))
	web.RedirectOK(w, r, adminIntegrationsPath+"/"+l.ClientID, "Disabled. Its tokens stopped working.")
}

func (s *Handlers) handleSetIntegrationOwner(w http.ResponseWriter, r *http.Request) {
	l, ok := s.adminIntegration(w, r)
	if !ok {
		return
	}
	back := adminIntegrationsPath + "/" + l.ClientID
	username := auth.NormalizeUsername(strings.TrimPrefix(strings.TrimSpace(r.FormValue("username")), "@"))
	u, err := s.Store.GetUserByUsername(r.Context(), username)
	if errors.Is(err, store.ErrNotFound) {
		web.RedirectErr(w, r, back, "There's no member called @"+username+".")
		return
	}
	if err != nil {
		s.ServerError(w, r, "could not look up member", err)
		return
	}
	if !u.CapBuildIntegrations {
		web.RedirectErr(w, r, back, "@"+u.Username+" can't build integrations. Give them that capability on the Users page first.")
		return
	}
	if err := s.Store.SetIntegrationOwner(r.Context(), l.ID, u.ID); err != nil {
		s.ServerError(w, r, "could not change owner", err)
		return
	}
	slog.InfoContext(r.Context(), "integration owner changed", "integration", l.ClientID,
		"admin", s.Auth.CurrentUserID(r.Context()), "owner", u.ID)
	web.RedirectOK(w, r, back, "@"+u.Username+" owns it now.")
}
