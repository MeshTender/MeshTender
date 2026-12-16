package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

// devForm is a valid registration form.
func devForm() url.Values {
	return url.Values{
		"name":          {"MeshCoord"},
		"description":   {"Tracks an organization's correspondence and assets."},
		"homepage_url":  {"https://meshcoord.example"},
		"initiate_url":  {"https://meshcoord.example/connect/meshtender"},
		"redirect_uris": {"https://meshcoord.example/oauth/callback\n\nhttp://localhost:3000/cb\n"},
	}
}

// TestIntegrationPagesNeedTheCapability: without build-integrations the pages
// 404 and the account page doesn't link to them.
func TestIntegrationPagesNeedTheCapability(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	sso := authSSO(t, ts, h, "nodev")
	u, err := st.GetUserByUsername(ctx, "nodev")
	if err != nil {
		t.Fatal(err)
	}
	// The first account bootstraps every capability; take them away.
	if err := st.SetCapabilities(ctx, u.ID, store.Capabilities{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/account/integrations", "/account/integrations/new"} {
		resp := do(t, ts, h.auth, path, sso)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s without the capability = %d, want 404", path, resp.StatusCode)
		}
	}
	resp := post(t, ts, h.auth, "/account/integrations", devForm(), sso)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST without the capability = %d, want 404", resp.StatusCode)
	}
	if body := readBody(t, do(t, ts, h.auth, "/account", sso)); strings.Contains(body, "account-integrations") {
		t.Error("the account page links to integrations for someone without the capability")
	}
}

var clientIDPath = regexp.MustCompile(`^/account/integrations/([0-9A-Za-z]{12})$`)

// TestRegisterAndLookAfterAnIntegration walks the developer pages: register,
// see it pending, generate and rotate the secret, edit the details.
func TestRegisterAndLookAfterAnIntegration(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	sso := authSSO(t, ts, h, "builder")
	u, err := st.GetUserByUsername(ctx, "builder")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCapabilities(ctx, u.ID, store.Capabilities{BuildIntegrations: true}); err != nil {
		t.Fatal(err)
	}

	if body := readBody(t, do(t, ts, h.auth, "/account", sso)); !strings.Contains(body, `href="/account/integrations"`) {
		t.Fatal("the account page doesn't link to integrations")
	}
	if body := readBody(t, do(t, ts, h.auth, "/account/integrations", sso)); !strings.Contains(body, "integrations-empty") {
		t.Fatal("no empty state before registering anything")
	}

	// A bad redirect URI re-renders the form with what was typed.
	bad := devForm()
	bad.Set("redirect_uris", "http://meshcoord.example/cb")
	resp := post(t, ts, h.auth, "/account/integrations", bad, sso)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "integration-form-error") ||
		!strings.Contains(body, "http://meshcoord.example/cb") || !strings.Contains(body, "MeshCoord") {
		t.Fatalf("bad registration = %d, want the form again with its error and values:\n%s", resp.StatusCode, body)
	}

	resp = post(t, ts, h.auth, "/account/integrations", devForm(), sso)
	_ = resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	m := clientIDPath.FindStringSubmatch(loc.Path)
	if resp.StatusCode != http.StatusSeeOther || m == nil {
		t.Fatalf("register = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	clientID, page := m[1], loc.Path
	// It says where to send people and where its server calls.
	if body := readBody(t, do(t, ts, h.auth, page, sso)); !strings.Contains(body, "app.localhost:") ||
		!strings.Contains(body, "/oauth/authorize<") || !strings.Contains(body, testAPIHost+":") ||
		!strings.Contains(body, "/oauth/token<") || !strings.Contains(body, "/oauth/revoke<") {
		t.Fatalf("the integration page doesn't list its endpoints:\n%s", body)
	}
	i, err := st.GetIntegrationByClientID(ctx, clientID)
	if err != nil || i.Status != store.IntegrationPending ||
		strings.Join(i.RedirectURIs, " ") != "https://meshcoord.example/oauth/callback http://localhost:3000/cb" {
		t.Fatalf("stored = %+v, %v", i, err)
	}

	body = readBody(t, do(t, ts, h.auth, page, sso))
	if !strings.Contains(body, clientID) || !strings.Contains(body, "integration-pending") || strings.Contains(body, "integration-secret") {
		t.Fatalf("detail page should show the client ID, the pending notice, and no secret:\n%s", body)
	}

	secretRe := regexp.MustCompile(`data-testid="integration-secret">([^<]+)<`)
	rotate := func() string {
		t.Helper()
		resp := post(t, ts, h.auth, page+"/secret", url.Values{}, sso)
		body := readBody(t, resp)
		m := secretRe.FindStringSubmatch(body)
		if resp.StatusCode != http.StatusOK || m == nil {
			t.Fatalf("generate secret = %d, no secret shown:\n%s", resp.StatusCode, body)
		}
		return m[1]
	}
	first := rotate()
	if _, ok, _ := st.AuthenticateIntegration(ctx, clientID, first); !ok {
		t.Fatal("the shown secret doesn't authenticate")
	}
	if body := readBody(t, do(t, ts, h.auth, page, sso)); strings.Contains(body, first) || !strings.Contains(body, "data-confirm") {
		t.Fatal("the secret is shown again on a later visit, or rotating it isn't confirmed")
	}
	second := rotate()
	if _, ok, _ := st.AuthenticateIntegration(ctx, clientID, first); ok {
		t.Fatal("the old secret still works")
	}
	if _, ok, _ := st.AuthenticateIntegration(ctx, clientID, second); !ok {
		t.Fatal("the new secret doesn't work")
	}

	edit := devForm()
	edit.Set("name", "MeshCoord 2")
	edit.Set("redirect_uris", "https://meshcoord.example/oauth/callback")
	resp = post(t, ts, h.auth, page, edit, sso)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save = %d", resp.StatusCode)
	}
	if i, _ := st.GetIntegrationByClientID(ctx, clientID); i.Name != "MeshCoord 2" || len(i.RedirectURIs) != 1 {
		t.Fatalf("after edit = %+v", i)
	}
	if body := readBody(t, do(t, ts, h.auth, "/account/integrations", sso)); !strings.Contains(body, "MeshCoord 2") {
		t.Fatal("the list doesn't show the integration")
	}
}

// TestIntegrationPagesAreOwnerOnly: another builder can't see or change
// someone else's integration.
func TestIntegrationPagesAreOwnerOnly(t *testing.T) {
	t.Parallel()
	st, ctx, ts, h := splitServer(t)
	authSSO(t, ts, h, "firstacct") // takes the bootstrap capabilities
	ownerSSO := authSSO(t, ts, h, "owner")
	otherSSO := authSSO(t, ts, h, "otherbuilder")
	for _, name := range []string{"owner", "otherbuilder"} {
		u, err := st.GetUserByUsername(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetCapabilities(ctx, u.ID, store.Capabilities{BuildIntegrations: true}); err != nil {
			t.Fatal(err)
		}
	}
	resp := post(t, ts, h.auth, "/account/integrations", devForm(), ownerSSO)
	_ = resp.Body.Close()
	page := resp.Header.Get("Location")
	if p, _ := url.Parse(page); p != nil {
		page = p.Path
	}

	for _, r := range []*http.Response{
		do(t, ts, h.auth, page, otherSSO),
		post(t, ts, h.auth, page, devForm(), otherSSO),
		post(t, ts, h.auth, page+"/secret", url.Values{}, otherSSO),
	} {
		_ = r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s by another builder = %d, want 404", r.Request.Method, r.Request.URL.Path, r.StatusCode)
		}
	}
	if body := readBody(t, do(t, ts, h.auth, "/account/integrations", otherSSO)); strings.Contains(body, "integration-row") {
		t.Error("another builder's list shows someone else's integration")
	}
}
