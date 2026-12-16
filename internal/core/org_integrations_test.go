package core

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestOrgIntegrationsSettings walks Settings › Integrations: Connect remembers
// the org for the consent screen, the return shows it connected, and
// Disconnect stops its token.
func TestOrgIntegrationsSettings(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	// A second org, so the consent screen's choice comes from the session and
	// not from there being only one.
	second, err := f.st.CreateOrg(f.ctx, "Second Club", f.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	page := "/orgs/" + second.Slug + "/settings/integrations"

	resp := do(t, f.ts, f.h.app, page, f.sess)
	body := readBody(t, resp)
	if !strings.Contains(body, "integration-available") || !strings.Contains(body, "integrations-none-connected") ||
		!strings.Contains(body, `href="/orgs/`+second.Slug+`/settings/integrations"`) {
		t.Fatalf("settings page doesn't offer MeshCoord:\n%s", body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action https://meshcoord.example ") {
		t.Errorf("Connect's redirect isn't allowed: %s", csp)
	}

	// Before Connect, the consent screen makes them choose.
	if body := readBody(t, do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+f.params().Encode(), f.sess)); strings.Contains(body, " selected>") {
		t.Fatal("an org is pre-selected without Connect")
	}
	resp = post(t, f.ts, f.h.app, "/orgs/"+second.Slug+"/integrations/"+f.i.ClientID+"/connect", url.Values{}, f.sess)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "https://meshcoord.example/go" {
		t.Fatalf("connect = %d %q, want the integration's connect URL", resp.StatusCode, resp.Header.Get("Location"))
	}
	if body := readBody(t, do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+f.params().Encode(), f.sess)); !strings.Contains(body, `value="`+second.Slug+`" selected`) {
		t.Fatal("the consent screen doesn't pre-select the org that started Connect")
	}

	code := f.approve(t, f.sess, second.Slug).Query().Get("code")
	_, tok := f.redeem(t, code)
	token, _ := tok["access_token"].(string)

	body = readBody(t, do(t, f.ts, f.h.app, page+"?integration="+f.i.ClientID, f.sess))
	if !strings.Contains(body, "integration-connected") || !strings.Contains(body, "by @orgadmin") ||
		!strings.Contains(body, "Not used yet") || strings.Contains(body, "integration-available") {
		t.Fatalf("after connecting:\n%s", body)
	}
	if body := readBody(t, do(t, f.ts, f.h.app, page+"?integration=someone-else", f.sess)); strings.Contains(body, "integration-connected") {
		t.Error("a return naming another integration shows a success")
	}
	if resp, _ := f.apiGet(t, "/v1/org/repeaters", token); resp.StatusCode != http.StatusOK {
		t.Fatalf("token = %d", resp.StatusCode)
	}
	if body := readBody(t, do(t, f.ts, f.h.app, page, f.sess)); !strings.Contains(body, "Last used") {
		t.Error("using the token isn't shown")
	}

	conns, err := f.st.ListOrgConnections(f.ctx, second.ID)
	if err != nil || len(conns) != 1 {
		t.Fatal(conns, err)
	}
	disconnect := "/orgs/" + second.Slug + "/integrations/" + strconv.FormatInt(conns[0].Grant.ID, 10) + "/disconnect"
	// The other org can't disconnect this one's grant through its own page.
	resp = post(t, f.ts, f.h.app, "/orgs/"+f.org.Slug+"/integrations/"+strconv.FormatInt(conns[0].Grant.ID, 10)+"/disconnect", url.Values{}, f.sess)
	_ = resp.Body.Close()
	if resp, _ := f.apiGet(t, "/v1/org/repeaters", token); resp.StatusCode != http.StatusOK {
		t.Fatal("another org's page disconnected it")
	}
	resp = post(t, f.ts, f.h.app, disconnect, url.Values{}, f.sess)
	_ = resp.Body.Close()
	if loc, _ := url.Parse(resp.Header.Get("Location")); resp.StatusCode != http.StatusSeeOther || loc.Query().Get("ok") == "" {
		t.Fatalf("disconnect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := f.apiGet(t, "/v1/org/repeaters", token); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token after disconnecting = %d, want 401", resp.StatusCode)
	}
}

// TestOrgIntegrationsAdminsOnly: members can't see the section or use its
// actions, and only approved integrations can be connected.
func TestOrgIntegrationsAdminsOnly(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	member, sess := appLogin(t, f.ts, f.st, f.ctx, f.h.app, "plainmember")
	if err := f.st.AddOrgMember(f.ctx, f.org.ID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}
	base := "/orgs/" + f.org.Slug
	resp := do(t, f.ts, f.h.app, base+"/settings/integrations", sess)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a member opening the page = %d, want 404", resp.StatusCode)
	}
	for _, path := range []string{base + "/integrations/" + f.i.ClientID + "/connect", base + "/integrations/1/disconnect"} {
		resp := post(t, f.ts, f.h.app, path, url.Values{}, sess)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("a member posting %s = %d, want 404", path, resp.StatusCode)
		}
	}

	pending, err := f.st.CreateIntegration(f.ctx, f.admin.ID, store.IntegrationDetails{
		Name: "Unapproved", RedirectURIs: []string{oauthTestRedirect}, InitiateURL: "https://unapproved.example/go",
	})
	if err != nil {
		t.Fatal(err)
	}
	resp = post(t, f.ts, f.h.app, base+"/integrations/"+pending.ClientID+"/connect", url.Values{}, f.sess)
	_ = resp.Body.Close()
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc == nil || loc.Host != "" || loc.Query().Get("error") == "" {
		t.Errorf("connecting an unapproved integration = %q, want an error back on the page", resp.Header.Get("Location"))
	}
}

// TestGuideOurIntegrations: members find what their org has connected under
// Guide › Our integrations; non-members and the public Guide never see it.
func TestGuideOurIntegrations(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	member, memberSess := appLogin(t, f.ts, f.st, f.ctx, f.h.app, "guidemember")
	if err := f.st.AddOrgMember(f.ctx, f.org.ID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}
	_, outsiderSess := appLogin(t, f.ts, f.st, f.ctx, f.h.app, "guideoutsider")
	guide := "/orgs/" + f.org.Slug + "/guide"
	page := guide + "/integrations"

	body := readBody(t, do(t, f.ts, f.h.app, page, memberSess))
	if !strings.Contains(body, "guide-integrations-empty") || !strings.Contains(body, `href="`+page+`"`) {
		t.Fatalf("a member's page before anything is connected:\n%s", body)
	}
	f.connect(t)

	body = readBody(t, do(t, f.ts, f.h.app, page, memberSess))
	if !strings.Contains(body, `href="https://meshcoord.example"`) || !strings.Contains(body, "Coordinates meshes.") ||
		!strings.Contains(body, "See the organization&#39;s repeaters") {
		t.Fatalf("a member isn't told about MeshCoord:\n%s", body)
	}
	if strings.Contains(body, "guide-integrations-manage") {
		t.Error("a plain member is sent to the admins' settings")
	}
	if !strings.Contains(readBody(t, do(t, f.ts, f.h.app, page, f.sess)), "guide-integrations-manage") {
		t.Error("an admin isn't pointed at the settings")
	}

	// Members only: not listed in a non-member's or the public Guide, and the
	// page itself is a 404 for them.
	for name, resp := range map[string]*http.Response{
		"signed-in non-member": do(t, f.ts, f.h.app, guide, outsiderSess),
		"public":               do(t, f.ts, f.h.root, guide),
	} {
		if body := readBody(t, resp); !strings.Contains(body, "org-guide-nav") || strings.Contains(body, "/guide/integrations") {
			t.Errorf("%s Guide lists Our integrations, or didn't render", name)
		}
	}
	for name, resp := range map[string]*http.Response{
		"signed-in non-member": do(t, f.ts, f.h.app, page, outsiderSess),
		"public":               do(t, f.ts, f.h.root, page),
	} {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s opening the page = %d, want 404", name, resp.StatusCode)
		}
	}

	// A turned-off integration can't read anything, so it isn't listed.
	if err := f.st.DisableIntegration(f.ctx, f.i.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readBody(t, do(t, f.ts, f.h.app, page, memberSess)), "guide-integrations-empty") {
		t.Error("a disabled integration is listed")
	}
}
