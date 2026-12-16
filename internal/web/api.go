package web

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/MeshTender/MeshTender/internal/config"
)

// APIMiddleware is CommonMiddleware for the API host, which answers
// integrations' servers in JSON. It has no pages, so no page CSP, no nonce and
// no compression of HTML; nothing it returns is cacheable, since every answer
// is about one organization.
func APIMiddleware(cfg *config.Config, r chi.Router) {
	r.Use(middleware.RequestID)
	r.Use(CaptureRemoteAddr)
	r.Use(clientIPResolver(cfg.TrustedProxies))
	r.Use(apiHeaders(cfg.Secure))
	r.Use(blockCrossSiteWrites)
	r.Use(limitBody)
	r.Use(NoStore)
	r.Use(middleware.Recoverer)
}

// apiHeaders sets the hardening headers for JSON responses. The CSP forbids
// everything, so a response a browser does open can't run or load anything.
func apiHeaders(secure bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("X-Robots-Tag", "noindex")
			if secure {
				h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
