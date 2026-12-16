// Package api is the API host: the endpoints integrations' servers call, which
// authenticate as the integration (client credentials or a bearer token) and
// never with a session. It serves only JSON. People use the app host; the
// consent screen that starts an integration's access is there
// (internal/core/oauth.go).
package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/MeshTender/MeshTender/internal/config"
	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
)

// API carries what the API host's handlers need.
type API struct {
	Store *store.Store
	Cfg   *config.Config
}

// New builds the API host's handlers.
func New(st *store.Store, cfg *config.Config) *API {
	return &API{Store: st, Cfg: cfg}
}

// Each grant may burst grantBurst requests, then one per grantRefill: plenty
// for paging through an organization's repeaters, not for hammering it.
const (
	grantBurst  = 60
	grantRefill = time.Second
)

// errorResponse is the API's error body. The OAuth endpoints use the same
// shape, which RFC 6749 §5.2 defines.
type errorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
}

// Routes is the API host's router.
func (a *API) Routes() http.Handler {
	r := chi.NewRouter()
	web.APIMiddleware(a.Cfg, r)
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		web.WriteJSON(w, http.StatusNotFound, errorResponse{Error: "not_found"})
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		web.WriteJSON(w, http.StatusMethodNotAllowed, errorResponse{Error: "method_not_allowed"})
	})
	r.Get("/robots.txt", web.RobotsTxt(web.RobotsDisallowAll))

	// Throttled per IP: a real integration makes one call per connection, so
	// a burst is only ever guessing.
	oauthLimit := web.NewRateLimiter(20, 3*time.Second)
	r.With(oauthLimit.Middleware).Post(tokenPath, a.handleToken)
	r.With(oauthLimit.Middleware).Post(revokePath, a.handleRevoke)

	// The bearer-token API. Per IP first, generously, so guessing tokens is
	// slow; then per grant, so each organization has its own budget.
	ipLimit := web.NewRateLimiter(120, 250*time.Millisecond)
	grantLimit := web.NewRateLimiter(grantBurst, grantRefill)
	r.Route("/v1", func(r chi.Router) {
		r.Use(ipLimit.Middleware)
		r.With(a.requireScope(store.ScopeOrgRepeatersRead, grantLimit)).Get("/org/repeaters", a.handleOrgRepeaters)
	})
	return r
}
