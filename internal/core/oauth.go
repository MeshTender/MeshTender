package core

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// MeshTender as an OAuth 2.0 authorization server for integrations (RFC 6749
// §4.1, with PKCE per RFC 7636, S256 only). An org admin approves an
// integration for one of their organizations on the consent screen; the
// integration redeems the code for a bearer token that works for that
// organization alone. Registration and approval of the integrations themselves
// are in internal/auth/integrations.go and admin_integrations.go. The consent
// screen is on the app host, where org admins' sessions are; redeeming and
// revoking tokens are server-to-server, on the API host (internal/api).

// oauthAuthorizePath is the consent screen. The token and revocation
// endpoints are on the API host (internal/api).
const oauthAuthorizePath = "/oauth/authorize"

// sessKeyConnectOrg is the organization whose settings page started a Connect,
// so the consent screen can pre-select it. Only the session carries it; nothing
// about the organization goes in the URL the integration sees.
const sessKeyConnectOrg = "integration_connect_org"

// authorizeParams are the query parameters an authorization request carries,
// which the consent form posts back unchanged.
var authorizeParams = []string{
	"response_type", "client_id", "redirect_uri", "scope", "state",
	"code_challenge", "code_challenge_method",
}

// authorizeRequest is an authorization request that checked out.
type authorizeRequest struct {
	Integration   store.Integration
	RedirectURI   string
	State         string
	CodeChallenge string
	Scopes        []string
	// Params are the request's parameters, for the consent form to post back.
	Params url.Values
}

// authorizePageError is a problem with the client or its redirect URI. Those
// are shown to the person and never redirected, since the redirect URI can't be
// trusted (RFC 6749 §4.1.2.1).
type authorizePageError struct{ title, message string }

func (e *authorizePageError) Error() string { return e.title }

// authorizeRedirectError is any other problem, sent back to the integration's
// (by now trusted) redirect URI as an OAuth error code.
type authorizeRedirectError struct{ code, description string }

func (e *authorizeRedirectError) Error() string { return e.code }

// readAuthorize checks an authorization request. Errors are an
// *authorizePageError, an *authorizeRedirectError, or a store failure.
func (s *Handlers) readAuthorize(r *http.Request, v url.Values) (authorizeRequest, error) {
	req := authorizeRequest{Params: url.Values{}}
	for _, k := range authorizeParams {
		if len(v[k]) > 1 {
			// Repeated parameters are an error (RFC 6749 §3.1). Before the
			// redirect URI is checked, that has to be shown here.
			if k == "client_id" || k == "redirect_uri" {
				return req, &authorizePageError{"This link isn't valid", "It names the integration more than once."}
			}
			return req, &authorizeRedirectError{"invalid_request", k + " was given more than once"}
		}
		if val := v.Get(k); val != "" {
			req.Params.Set(k, val)
		}
	}
	clientID := v.Get("client_id")
	if clientID == "" {
		return req, &authorizePageError{"This link isn't valid", "It doesn't say which integration is asking."}
	}
	i, err := s.Store.GetIntegrationByClientID(r.Context(), clientID)
	if errors.Is(err, store.ErrNotFound) {
		return req, &authorizePageError{"This link isn't valid", "MeshTender doesn't know the integration it names."}
	}
	if err != nil {
		return req, err
	}
	req.RedirectURI = v.Get("redirect_uri")
	if !slices.Contains(i.RedirectURIs, req.RedirectURI) {
		return req, &authorizePageError{"This link isn't valid",
			"It would send you somewhere " + i.Name + " didn't register with MeshTender, so it isn't safe to continue."}
	}
	switch i.Status {
	case store.IntegrationActive:
	case store.IntegrationPending:
		return req, &authorizePageError{i.Name + " isn't available yet",
			"A MeshTender admin hasn't approved it yet, so it can't be connected to an organization."}
	default:
		return req, &authorizePageError{i.Name + " isn't available",
			"A MeshTender admin has turned it off, so it can't be connected to an organization."}
	}
	req.Integration = i

	// From here the redirect URI is one the integration registered, so problems
	// go back to it.
	req.State = v.Get("state")
	if v.Get("response_type") != "code" {
		return req, &authorizeRedirectError{"unsupported_response_type", "only response_type=code is supported"}
	}
	if req.State == "" {
		return req, &authorizeRedirectError{"invalid_request", "state is required"}
	}
	req.CodeChallenge = v.Get("code_challenge")
	if v.Get("code_challenge_method") != "S256" || !store.ValidPKCEChallenge(req.CodeChallenge) {
		return req, &authorizeRedirectError{"invalid_request", "a PKCE code_challenge with code_challenge_method=S256 is required"}
	}
	scopes, err := store.NormalizeScopes(strings.Fields(v.Get("scope")))
	if err != nil || len(scopes) == 0 {
		return req, &authorizeRedirectError{"invalid_scope", "scope must name at least one known scope"}
	}
	for _, sc := range scopes {
		if !slices.Contains(i.AllowedScopes, sc) {
			return req, &authorizeRedirectError{"invalid_scope", sc + " isn't allowed for this client"}
		}
	}
	req.Scopes = scopes
	return req, nil
}

// authorizeFailed answers a request readAuthorize rejected, reporting whether
// there was anything to answer.
func (s *Handlers) authorizeFailed(w http.ResponseWriter, r *http.Request, req authorizeRequest, err error) bool {
	var pageErr *authorizePageError
	var redirErr *authorizeRedirectError
	switch {
	case err == nil:
		return false
	case errors.As(err, &pageErr):
		s.ErrorPage(w, r, http.StatusBadRequest, pageErr.title, pageErr.message)
	case errors.As(err, &redirErr):
		oauthRedirect(w, r, req.RedirectURI, url.Values{
			"error": {redirErr.code}, "error_description": {redirErr.description}, "state": {req.State},
		})
	default:
		s.ServerError(w, r, "could not load integration", err)
	}
	return true
}

// oauthRedirect sends the browser back to the integration with params added
// to its redirect URI's own query. An empty state is left out.
func oauthRedirect(w http.ResponseWriter, r *http.Request, redirectURI string, params url.Values) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		// Registered URIs were parsed when they were saved.
		http.Error(w, "bad redirect URI", http.StatusInternalServerError)
		return
	}
	q := u.Query()
	for k, vs := range params {
		if len(vs) > 0 && vs[0] != "" {
			q.Set(k, vs[0])
		}
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther) //nolint:gosec // G710: an exact match for a redirect URI the integration registered
}

// pageAuthorize is the consent screen.
func (s *Handlers) pageAuthorize(w http.ResponseWriter, r *http.Request) {
	req, err := s.readAuthorize(r, r.URL.Query())
	if s.authorizeFailed(w, r, req, err) {
		return
	}
	// Checked after the request so a broken link says so, rather than asking
	// someone to sign in first and then telling them.
	uid := s.Auth.CurrentUserID(r.Context())
	if uid == 0 {
		s.Auth.StartLogin(w, r, r.URL.RequestURI())
		return
	}
	s.renderConsent(w, r, req, uid, "", "")
}

// renderConsent shows the consent screen: what the integration is, what it
// will be able to do, and which of the person's organizations to connect it to.
func (s *Handlers) renderConsent(w http.ResponseWriter, r *http.Request, req authorizeRequest, uid int64, selected, problem string) {
	memberships, err := s.Store.ListOrgsForUser(r.Context(), uid)
	if err != nil {
		s.ServerError(w, r, "could not load your organizations", err)
		return
	}
	var orgs []*store.Org
	remembered := s.Auth.Sessions.GetInt64(r.Context(), sessKeyConnectOrg)
	for _, m := range memberships {
		if m.Role != "admin" {
			continue
		}
		orgs = append(orgs, m.Org)
		if selected == "" && m.Org.ID == remembered {
			selected = m.Org.Slug
		}
	}
	if selected == "" && len(orgs) == 1 {
		selected = orgs[0].Slug
	}
	u, _ := url.Parse(req.RedirectURI)
	// The form's answer is a redirect to the integration, which the browser
	// checks against form-action.
	web.AllowFormAction(w, u.Scheme+"://"+u.Host)
	s.Render(w, r, "oauth_authorize.html", map[string]any{
		"Integration":  req.Integration,
		"Scopes":       store.ScopesNamed(req.Scopes),
		"Orgs":         orgs,
		"Selected":     selected,
		"Params":       req.Params,
		"RedirectHost": u.Host,
		"Problem":      problem,
	})
}

// handleAuthorize is the consent screen's answer.
func (s *Handlers) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Couldn't read the form.", http.StatusBadRequest)
		return
	}
	req, err := s.readAuthorize(r, r.PostForm)
	if s.authorizeFailed(w, r, req, err) {
		return
	}
	ctx := r.Context()
	uid := s.Auth.CurrentUserID(ctx)
	if uid == 0 {
		// The session ended while the consent screen was open. Ask again.
		s.Auth.StartLogin(w, r, oauthAuthorizePath+"?"+req.Params.Encode())
		return
	}
	if r.PostForm.Get("decision") != "approve" {
		oauthRedirect(w, r, req.RedirectURI, url.Values{"error": {"access_denied"}, "state": {req.State}})
		return
	}
	slug := r.PostForm.Get("org")
	orgID, err := s.Store.OrgIDBySlug(ctx, slug)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.ServerError(w, r, "could not load organization", err)
		return
	}
	admin := false
	if err == nil {
		if admin, err = s.Store.IsOrgAdmin(ctx, orgID, uid); err != nil {
			s.ServerError(w, r, "could not check your role", err)
			return
		}
	}
	if !admin {
		s.renderConsent(w, r, req, uid, "", "Choose an organization you're an admin of.")
		return
	}
	code, err := s.Store.CreateOAuthCode(ctx, store.OAuthCodeRequest{
		IntegrationID: req.Integration.ID,
		OrgID:         orgID,
		UserID:        uid,
		RedirectURI:   req.RedirectURI,
		CodeChallenge: req.CodeChallenge,
		Scopes:        req.Scopes,
	})
	if errors.Is(err, store.ErrOAuthNotAllowed) {
		// Everything was checked above, so something changed in between: the
		// integration was disabled or the person stopped being an admin.
		s.ErrorPage(w, r, http.StatusConflict, "Couldn't connect "+req.Integration.Name,
			"Something changed while you were deciding. Go back to "+req.Integration.Name+" and try again.")
		return
	}
	if err != nil {
		s.ServerError(w, r, "could not connect the integration", err)
		return
	}
	s.Auth.Sessions.Remove(ctx, sessKeyConnectOrg)
	web.LogAudit(r, "integration authorized", "integration", req.Integration.ClientID, "org", orgID,
		"user", uid, "scopes", req.Scopes)
	oauthRedirect(w, r, req.RedirectURI, url.Values{"code": {code}, "state": {req.State}})
}
