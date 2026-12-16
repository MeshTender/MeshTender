package core

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

// adminNavLink is the top nav's Admin entry, as rendered for the app host.
const adminNavLink = `/admin">`

// TestBuildIntegrationsCapDoesNotOpenAdmin: the build-integrations capability
// goes to outside developers, so it must not open the admin area or show its
// nav link. An admin is the control, so the test can't pass by never
// rendering the link at all.
func TestBuildIntegrationsCapDoesNotOpenAdmin(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	admin, adminSess := appLogin(t, ts, st, ctx, h.app, "capadmin")
	if err := st.SetCapabilities(ctx, admin.ID, store.Capabilities{ManageUsers: true}); err != nil {
		t.Fatal(err)
	}
	dev, devSess := appLogin(t, ts, st, ctx, h.app, "capdev")
	if err := st.SetCapabilities(ctx, dev.ID, store.Capabilities{BuildIntegrations: true}); err != nil {
		t.Fatal(err)
	}

	if body := readBody(t, do(t, ts, h.app, "/", adminSess)); !strings.Contains(body, adminNavLink) {
		t.Fatal("control: an admin's dashboard has no Admin nav link, so this test can't see it")
	}
	if body := readBody(t, do(t, ts, h.app, "/", devSess)); strings.Contains(body, adminNavLink) {
		t.Error("an integration builder sees the Admin nav link")
	}
	for _, path := range []string{"/admin", "/admin/users", "/admin/catalog", "/admin/build", "/admin/csp"} {
		resp := do(t, ts, h.app, path, devSess)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s as an integration builder = %d, want 404", path, resp.StatusCode)
		}
	}
}

// TestGrantBuildIntegrationsCap: the permissions modal offers the capability,
// and saving it sets and clears it without touching the others.
func TestGrantBuildIntegrationsCap(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	admin, sess := appLogin(t, ts, st, ctx, h.app, "grantadmin")
	if err := st.SetCapabilities(ctx, admin.ID, store.Capabilities{ManageUsers: true}); err != nil {
		t.Fatal(err)
	}
	dev, err := st.CreateUser(ctx, "grantdev", "")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(dev.ID, 10)

	if body := readBody(t, do(t, ts, h.app, "/admin/users/"+id+"/permissions", sess)); !strings.Contains(body, `name="build_integrations"`) {
		t.Fatalf("permissions modal has no build-integrations box:\n%s", body)
	}

	save := func(form url.Values) *store.User {
		t.Helper()
		resp := post(t, ts, h.app, "/admin/users/"+id, form, sess)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save = %d", resp.StatusCode)
		}
		u, err := st.GetUserByID(ctx, dev.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if u := save(url.Values{"build_integrations": {"on"}}); !u.CapBuildIntegrations || u.CapManageUsers || u.CapManageCatalog {
		t.Fatalf("after granting: %+v", u)
	}
	if body := readBody(t, do(t, ts, h.app, "/admin/users?cap=integrations", sess)); !strings.Contains(body, "grantdev") {
		t.Error("cap=integrations doesn't list the builder")
	}
	if u := save(url.Values{}); u.CapBuildIntegrations {
		t.Fatal("unchecking didn't clear the capability")
	}
}
