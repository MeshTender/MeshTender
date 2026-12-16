package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// Bearer-token authentication for the API (RFC 6750). A token is an
// organization's grant to one integration, from the token endpoint.

type grantCtxKey struct{}

// grantFrom returns the grant requireScope authenticated.
func grantFrom(ctx context.Context) store.IntegrationGrant {
	g, _ := ctx.Value(grantCtxKey{}).(store.IntegrationGrant)
	return g
}

// bearerToken is the token in an "Authorization: Bearer" header, or "".
func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// writeBearerError answers a request the token doesn't authorize, with the
// challenge RFC 6750 §3 describes.
func writeBearerError(w http.ResponseWriter, status int, code, description, scope string) {
	challenge := `Bearer realm="MeshTender"`
	if code != "" {
		challenge += `, error="` + code + `"`
	} else {
		// A request with no token gets no error code in the challenge (§3.1),
		// but the body still says what's wrong.
		code = "unauthorized"
	}
	if scope != "" {
		challenge += `, scope="` + scope + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	web.WriteJSON(w, status, errorResponse{Error: code, ErrorDescription: description})
}

// limiter is what the API's per-grant throttle needs (web's rate limiter).
type limiter interface{ Allow(key string) bool }

// requireScope authenticates the bearer token and lets the request through if
// its grant includes scope. Each grant is throttled on its own, so one
// organization's busy sync can't use up another's.
func (a *API) requireScope(scope string, perGrant limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := bearerToken(r)
			if token == "" {
				writeBearerError(w, http.StatusUnauthorized, "", "send the organization's token as Authorization: Bearer", "")
				return
			}
			g, err := a.Store.GrantForToken(r.Context(), token)
			if errors.Is(err, store.ErrNotFound) {
				writeBearerError(w, http.StatusUnauthorized, "invalid_token",
					"the token is unknown or revoked, or the integration is disabled", "")
				return
			}
			if err != nil {
				web.LogError(r, "could not check bearer token", err)
				web.WriteJSON(w, http.StatusInternalServerError, errorResponse{Error: "server_error"})
				return
			}
			if !slices.Contains(g.Scopes, scope) {
				writeBearerError(w, http.StatusForbidden, "insufficient_scope", "this token wasn't granted "+scope, scope)
				return
			}
			if !perGrant.Allow(strconv.FormatInt(g.ID, 10)) {
				w.Header().Set("Retry-After", strconv.Itoa(int(grantRefill/time.Second)))
				web.WriteJSON(w, http.StatusTooManyRequests, errorResponse{Error: "rate_limited",
					ErrorDescription: "too many requests for this organization; slow down"})
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), grantCtxKey{}, g)))
		})
	}
}
