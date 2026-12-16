package api

import (
	"net/http"

	"github.com/MeshTender/MeshTender/internal/web"
)

// apiRepeater is one repeater in GET /v1/org/repeaters.
type apiRepeater struct {
	// ID is the repeater's public ID, the one in its MeshTender URLs.
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
	Name      string `json:"name"`
	// AppURL is the repeater's page in MeshTender. Only people with access to
	// the repeater can open it, such as the organization's members.
	AppURL string `json:"app_url"`
	// PublicURL is the repeater's public page, present only when its owner
	// published one.
	PublicURL string `json:"public_url,omitempty"`
}

// repeatersResponse is a page of the org's repeaters. NextCursor is present
// when there's another page; pass it back as ?cursor=.
type repeatersResponse struct {
	Repeaters  []apiRepeater `json:"repeaters"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// handleOrgRepeaters lists the repeaters of the token's organization.
func (a *API) handleOrgRepeaters(w http.ResponseWriter, r *http.Request) {
	g := grantFrom(r.Context())
	page, more, err := a.Store.ListIntegrationRepeatersPage(r.Context(), g.OrgID, r.URL.Query().Get("cursor"))
	if err != nil {
		web.LogError(r, "could not list org repeaters", err)
		web.WriteJSON(w, http.StatusInternalServerError, errorResponse{Error: "server_error"})
		return
	}
	appOrigin := web.OriginFor(a.Cfg, r, a.Cfg.PrimaryHost)
	rootOrigin := web.OriginFor(a.Cfg, r, a.Cfg.RootHost)
	out := repeatersResponse{Repeaters: make([]apiRepeater, 0, len(page))}
	for _, rep := range page {
		ar := apiRepeater{
			ID:        rep.PublicID,
			PublicKey: rep.PublicKeyHex,
			Name:      rep.Name,
			AppURL:    appOrigin + "/repeaters/" + rep.PublicID,
		}
		if rep.ExposePublicPage {
			ar.PublicURL = rootOrigin + "/r/" + rep.PublicID
		}
		out.Repeaters = append(out.Repeaters, ar)
	}
	if more {
		out.NextCursor = page[len(page)-1].PublicID
	}
	web.WriteJSON(w, http.StatusOK, out)
}
