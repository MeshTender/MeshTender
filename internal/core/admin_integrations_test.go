package core

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestAdminIntegrationsNeedManageUsers: a catalog-only admin can reach the
// admin area but not the integrations pages, and isn't shown the card.
func TestAdminIntegrationsNeedManageUsers(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	u, sess := appLogin(t, ts, st, ctx, h.app, "catalogonly")
	if err := st.SetCapabilities(ctx, u.ID, store.Capabilities{ManageCatalog: true}); err != nil {
		t.Fatal(err)
	}
	i, err := st.CreateIntegration(ctx, u.ID, store.IntegrationDetails{Name: "X"})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/admin/integrations", "/admin/integrations/" + i.ClientID} {
		resp := do(t, ts, h.app, path, sess)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s as a catalog admin = %d, want 404", path, resp.StatusCode)
		}
	}
	resp := post(t, ts, h.app, "/admin/integrations/"+i.ClientID+"/approve", url.Values{"scope": {store.ScopeOrgRepeatersRead}}, sess)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("approve as a catalog admin = %d, want 404", resp.StatusCode)
	}
	if body := readBody(t, do(t, ts, h.app, "/admin", sess)); strings.Contains(body, "admin-integrations") {
		t.Error("a catalog admin is shown the integrations card")
	}
}

// TestAdminApprovesDisablesAndReassigns walks the admin pages for one
// integration.
func TestAdminApprovesDisablesAndReassigns(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	admin, sess := appLogin(t, ts, st, ctx, h.app, "intadmin")
	if err := st.SetCapabilities(ctx, admin.ID, store.Capabilities{ManageUsers: true}); err != nil {
		t.Fatal(err)
	}
	dev, err := st.CreateUser(ctx, "intowner", "")
	if err != nil {
		t.Fatal(err)
	}
	i, err := st.CreateIntegration(ctx, dev.ID, store.IntegrationDetails{
		Name: "MeshCoord", RedirectURIs: []string{"https://meshcoord.example/cb"}, InitiateURL: "https://meshcoord.example/go",
	})
	if err != nil {
		t.Fatal(err)
	}
	page := "/admin/integrations/" + i.ClientID

	if body := readBody(t, do(t, ts, h.app, "/admin", sess)); !strings.Contains(body, `href="/admin/integrations"`) {
		t.Error("the admin index doesn't link to integrations")
	}
	if body := readBody(t, do(t, ts, h.app, "/admin/integrations?status=pending", sess)); !strings.Contains(body, "MeshCoord") || !strings.Contains(body, "@intowner") {
		t.Fatalf("pending list doesn't show it with its owner:\n%s", body)
	}
	if body := readBody(t, do(t, ts, h.app, "/admin/integrations?status=active", sess)); strings.Contains(body, "admin-integration-row") {
		t.Fatal("the approved filter shows a pending integration")
	}
	if body := readBody(t, do(t, ts, h.app, page, sess)); !strings.Contains(body, "https://meshcoord.example/cb") {
		t.Fatal("the detail page doesn't show the redirect URI")
	}

	flash := func(resp *http.Response) string {
		t.Helper()
		_ = resp.Body.Close()
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != http.StatusSeeOther || loc.Path != page {
			t.Fatalf("= %d %q, want a redirect back to the page", resp.StatusCode, resp.Header.Get("Location"))
		}
		return loc.Query().Get("error")
	}
	status := func() store.Integration {
		t.Helper()
		got, err := st.GetIntegration(ctx, i.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if msg := flash(post(t, ts, h.app, page+"/approve", url.Values{}, sess)); msg == "" || status().Status != store.IntegrationPending {
		t.Fatal("approving with nothing ticked should be refused")
	}
	if msg := flash(post(t, ts, h.app, page+"/approve", url.Values{"scope": {"org.everything:write"}}, sess)); msg == "" {
		t.Fatal("an unknown scope should be refused")
	}
	if msg := flash(post(t, ts, h.app, page+"/approve", url.Values{"scope": {store.ScopeOrgRepeatersRead}}, sess)); msg != "" {
		t.Fatalf("approve: %s", msg)
	}
	if got := status(); got.Status != store.IntegrationActive || got.ApprovedBy == nil || *got.ApprovedBy != admin.ID {
		t.Fatalf("after approving: %+v", got)
	}
	if msg := flash(post(t, ts, h.app, page+"/disable", url.Values{}, sess)); msg != "" || status().Status != store.IntegrationDisabled {
		t.Fatalf("disable: %q, status %q", msg, status().Status)
	}

	if msg := flash(post(t, ts, h.app, page+"/owner", url.Values{"username": {"nobody-here"}}, sess)); msg == "" {
		t.Fatal("an unknown username should be refused")
	}
	next, err := st.CreateUser(ctx, "nextowner", "")
	if err != nil {
		t.Fatal(err)
	}
	if msg := flash(post(t, ts, h.app, page+"/owner", url.Values{"username": {"@NextOwner"}}, sess)); msg == "" {
		t.Fatal("handing it to someone without the capability should be refused")
	}
	if err := st.SetCapabilities(ctx, next.ID, store.Capabilities{BuildIntegrations: true}); err != nil {
		t.Fatal(err)
	}
	if msg := flash(post(t, ts, h.app, page+"/owner", url.Values{"username": {"@NextOwner"}}, sess)); msg != "" {
		t.Fatalf("change owner: %s", msg)
	}
	if got := status(); got.OwnerID == nil || *got.OwnerID != next.ID {
		t.Fatalf("owner = %v, want %d", got.OwnerID, next.ID)
	}

	resp := do(t, ts, h.app, "/admin/integrations/nope", sess)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown integration = %d, want 404", resp.StatusCode)
	}
}
