package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// The integration's side of OAuth: redeeming the code the consent screen
// (internal/core/oauth.go) sent it back with, and revoking the token it got.

const (
	tokenPath  = "/oauth/token" //nolint:gosec // G101: a URL path, not a credential
	revokePath = "/oauth/revoke"
)

// tokenOrg is how the token response names the organization.
type tokenOrg struct {
	// ID is stable and specific to this integration; the slug can be renamed.
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// tokenResponse is a successful token response (RFC 6749 §5.1).
type tokenResponse struct {
	AccessToken string   `json:"access_token"`
	TokenType   string   `json:"token_type"`
	Scope       string   `json:"scope"`
	Org         tokenOrg `json:"org"`
}

// writeOAuthJSON writes a token-endpoint response, which must never be cached
// (RFC 6749 §5.1).
func writeOAuthJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	web.WriteJSON(w, status, v)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="MeshTender"`)
	}
	writeOAuthJSON(w, status, errorResponse{Error: code, ErrorDescription: description})
}

// oauthClient authenticates the integration calling the token or revocation
// endpoint, with HTTP Basic auth (RFC 6749 §2.3.1). It answers and returns
// false when that fails.
func (a *API) oauthClient(w http.ResponseWriter, r *http.Request) (store.Integration, bool) {
	id, secret, ok := r.BasicAuth()
	if ok {
		// Both halves are form-encoded before they're joined (§2.3.1).
		var errID, errSecret error
		id, errID = url.QueryUnescape(id)
		secret, errSecret = url.QueryUnescape(secret)
		ok = errID == nil && errSecret == nil && id != "" && secret != ""
	}
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "authenticate with HTTP Basic auth")
		return store.Integration{}, false
	}
	i, ok, err := a.Store.AuthenticateIntegration(r.Context(), id, secret)
	if err != nil {
		web.LogError(r, "could not authenticate integration", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "")
		return i, false
	}
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "unknown client or wrong secret")
		return i, false
	}
	return i, true
}

// handleToken redeems an authorization code for an organization's token.
func (a *API) handleToken(w http.ResponseWriter, r *http.Request) {
	i, ok := a.oauthClient(w, r)
	if !ok {
		return
	}
	if i.Status != store.IntegrationActive {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "this client isn't approved")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "couldn't read the form")
		return
	}
	f := r.PostForm
	if f.Get("grant_type") != "authorization_code" {
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code is supported")
		return
	}
	code, redirectURI, verifier := f.Get("code"), f.Get("redirect_uri"), f.Get("code_verifier")
	if code == "" || redirectURI == "" || verifier == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code, redirect_uri and code_verifier are required")
		return
	}
	issued, err := a.Store.ExchangeOAuthCode(r.Context(), i.ID, code, redirectURI, verifier)
	if errors.Is(err, store.ErrInvalidGrant) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "the code is invalid, expired or already used, or doesn't match")
		return
	}
	if err != nil {
		web.LogError(r, "could not redeem oauth code", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	org, err := a.Store.GetOrg(r.Context(), issued.Grant.OrgID)
	if err != nil {
		web.LogError(r, "could not load the granted org", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	web.LogAudit(r, "integration token issued", "integration", i.ClientID, "org", org.ID, "grant", issued.Grant.ID)
	writeOAuthJSON(w, http.StatusOK, tokenResponse{
		AccessToken: issued.Token,
		TokenType:   "Bearer",
		Scope:       strings.Join(issued.Grant.Scopes, " "),
		Org:         tokenOrg{ID: issued.OrgPublicID, Slug: org.Slug, Name: org.Name},
	})
}

// handleRevoke lets an integration end an organization's grant itself (RFC
// 7009). It answers 200 whether or not there was anything to revoke, so the
// endpoint can't be used to test tokens. A disabled integration can still
// revoke.
func (a *API) handleRevoke(w http.ResponseWriter, r *http.Request) {
	i, ok := a.oauthClient(w, r)
	if !ok {
		return
	}
	token := r.PostFormValue("token")
	if token == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "token is required")
		return
	}
	revoked, err := a.Store.RevokeGrantToken(r.Context(), i.ID, token)
	if err != nil {
		web.LogError(r, "could not revoke grant", err)
		writeOAuthError(w, http.StatusServiceUnavailable, "server_error", "")
		return
	}
	if revoked {
		web.LogAudit(r, "integration revoked its grant", "integration", i.ClientID)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
