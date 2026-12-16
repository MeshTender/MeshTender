package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

const (
	oauthTestRedirect = "https://meshcoord.example/cb?keep=1"
	oauthTestVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
)

// oauthFixture is an approved integration with a secret, and an org admin
// signed in on the app host.
type oauthFixture struct {
	st     *store.Store
	ctx    context.Context
	ts     *httptest.Server
	h      hostEnv
	i      store.Integration
	secret string
	admin  *store.User
	sess   *http.Cookie
	org    *store.Org
}

func newOAuthFixture(t *testing.T) oauthFixture {
	t.Helper()
	st, ctx, ts, h := splitServer(t)
	admin, sess := appLogin(t, ts, st, ctx, h.app, "orgadmin")
	org, err := st.CreateOrg(ctx, "Radio Club", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Built by someone else, so the consent screen can be checked for their name.
	builder, err := st.CreateUser(ctx, "intbuilder", "")
	if err != nil {
		t.Fatal(err)
	}
	i, err := st.CreateIntegration(ctx, builder.ID, store.IntegrationDetails{
		Name: "MeshCoord", Description: "Coordinates meshes.", HomepageURL: "https://meshcoord.example",
		RedirectURIs: []string{oauthTestRedirect}, InitiateURL: "https://meshcoord.example/go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApproveIntegration(ctx, i.ID, admin.ID, []string{store.ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	secret, err := st.RotateIntegrationSecret(ctx, i.ID, builder.ID)
	if err != nil {
		t.Fatal(err)
	}
	return oauthFixture{st, ctx, ts, h, i, secret, admin, sess, org}
}

// params is a valid authorization request.
func (f oauthFixture) params() url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {f.i.ClientID},
		"redirect_uri":          {oauthTestRedirect},
		"scope":                 {store.ScopeOrgRepeatersRead},
		"state":                 {"xyz"},
		"code_challenge":        {store.PKCEChallenge(oauthTestVerifier)},
		"code_challenge_method": {"S256"},
	}
}

// approve posts the consent form for org and returns the redirect back to the
// integration.
func (f oauthFixture) approve(t *testing.T, sess *http.Cookie, org string) *url.URL {
	t.Helper()
	form := f.params()
	form.Set("decision", "approve")
	form.Set("org", org)
	resp := post(t, f.ts, f.h.app, oauthAuthorizePath, form, sess)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve = %d, want 303", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// token calls the token endpoint as the integration.
func (f oauthFixture) token(t *testing.T, form url.Values, clientID, secret string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.ts.URL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = f.h.api
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if clientID != "" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
	}
	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp, body
}

func (f oauthFixture) redeem(t *testing.T, code string) (*http.Response, map[string]any) {
	t.Helper()
	return f.token(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {oauthTestRedirect}, "code_verifier": {oauthTestVerifier},
	}, f.i.ClientID, f.secret)
}

// TestOAuthRoundTrip: an org admin consents, the integration redeems the code
// once, and the token works for that org until the integration revokes it.
func TestOAuthRoundTrip(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)

	body := readBody(t, do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+f.params().Encode(), f.sess))
	for _, want := range []string{"Connect MeshCoord", "Coordinates meshes.", "https://meshcoord.example",
		"See the organization&#39;s repeaters", `value="` + f.org.Slug + `" selected`, "meshcoord.example."} {
		if !strings.Contains(body, want) {
			t.Errorf("consent screen is missing %q", want)
		}
	}
	if strings.Contains(body, "intbuilder") {
		t.Error("the consent screen names the member who built the integration")
	}

	loc := f.approve(t, f.sess, f.org.Slug)
	q := loc.Query()
	if loc.Host != "meshcoord.example" || q.Get("state") != "xyz" || q.Get("keep") != "1" || q.Get("code") == "" {
		t.Fatalf("redirect = %s, want the registered URI with code and state", loc)
	}

	resp, tok := f.redeem(t, q.Get("code"))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("token = %d %v", resp.StatusCode, tok)
	}
	org, _ := tok["org"].(map[string]any)
	if id, _ := org["id"].(string); id == "" || id == f.org.Slug {
		t.Errorf("token response has no stable org id: %v", org)
	}
	if tok["token_type"] != "Bearer" || tok["scope"] != store.ScopeOrgRepeatersRead ||
		org["slug"] != f.org.Slug || org["name"] != "Radio Club" {
		t.Fatalf("token response = %v", tok)
	}
	access, _ := tok["access_token"].(string)
	g, err := f.st.GrantForToken(f.ctx, access)
	if err != nil || g.OrgID != f.org.ID {
		t.Fatalf("grant for the token = %+v, %v", g, err)
	}

	// The code is single-use.
	if resp, body := f.redeem(t, q.Get("code")); resp.StatusCode != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("replayed code = %d %v, want invalid_grant", resp.StatusCode, body)
	}

	// The integration can end the grant itself.
	revoke := func(secret string) int {
		req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/oauth/revoke",
			strings.NewReader(url.Values{"token": {access}}.Encode()))
		req.Host = f.h.api
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(f.i.ClientID, secret)
		resp, err := noRedirect().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := revoke("wrong"); code != http.StatusUnauthorized {
		t.Errorf("revoke with a wrong secret = %d, want 401", code)
	}
	if _, err := f.st.GrantForToken(f.ctx, access); err != nil {
		t.Fatal("a failed revoke ended the grant")
	}
	if code := revoke(f.secret); code != http.StatusOK {
		t.Errorf("revoke = %d, want 200", code)
	}
	if _, err := f.st.GrantForToken(f.ctx, access); err == nil {
		t.Error("the token still works after revoking")
	}
	if code := revoke(f.secret); code != http.StatusOK {
		t.Errorf("revoking twice = %d, want 200", code)
	}
}

// TestOAuthTokenRejections covers the ways redeeming a code fails.
func TestOAuthTokenRejections(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	code := func() string { return f.approve(t, f.sess, f.org.Slug).Query().Get("code") }
	good := func(c string) url.Values {
		return url.Values{"grant_type": {"authorization_code"}, "code": {c},
			"redirect_uri": {oauthTestRedirect}, "code_verifier": {oauthTestVerifier}}
	}

	for _, tc := range []struct {
		name           string
		form           func(url.Values)
		client, secret string
		status         int
		err            string
	}{
		{"no client auth", nil, "", "", http.StatusUnauthorized, "invalid_client"},
		{"wrong secret", nil, "", "nope", http.StatusUnauthorized, "invalid_client"},
		{"wrong grant type", func(v url.Values) { v.Set("grant_type", "password") }, "", "", http.StatusBadRequest, "unsupported_grant_type"},
		{"no verifier", func(v url.Values) { v.Del("code_verifier") }, "", "", http.StatusBadRequest, "invalid_request"},
		{"wrong verifier", func(v url.Values) { v.Set("code_verifier", strings.Repeat("a", 43)) }, "", "", http.StatusBadRequest, "invalid_grant"},
		{"other redirect URI", func(v url.Values) { v.Set("redirect_uri", "https://meshcoord.example/cb") }, "", "", http.StatusBadRequest, "invalid_grant"},
	} {
		form := good(code())
		if tc.form != nil {
			tc.form(form)
		}
		client, secret := f.i.ClientID, f.secret
		if tc.name == "no client auth" {
			client = ""
		}
		if tc.secret != "" {
			secret = tc.secret
		}
		resp, body := f.token(t, form, client, secret)
		if resp.StatusCode != tc.status || body["error"] != tc.err {
			t.Errorf("%s: %d %v, want %d %s", tc.name, resp.StatusCode, body, tc.status, tc.err)
		}
		if tc.status == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no WWW-Authenticate challenge", tc.name)
		}
		// A failed attempt spends the code, so the verifier can't be guessed.
		if tc.err == "invalid_grant" {
			if resp, _ := f.token(t, good(form.Get("code")), f.i.ClientID, f.secret); resp.StatusCode == http.StatusOK {
				t.Errorf("%s: the code still worked after a failed attempt", tc.name)
			}
		}
	}

	// Disabling the integration between consent and redemption.
	c := code()
	if err := f.st.DisableIntegration(f.ctx, f.i.ID); err != nil {
		t.Fatal(err)
	}
	if resp, body := f.redeem(t, c); resp.StatusCode != http.StatusUnauthorized || body["error"] != "invalid_client" {
		t.Errorf("disabled integration = %d %v, want invalid_client", resp.StatusCode, body)
	}
}

// TestOAuthAuthorizeRejections: problems with the client or redirect URI are
// shown, never redirected; anything else goes back to the integration.
func TestOAuthAuthorizeRejections(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	pending, err := f.st.CreateIntegration(f.ctx, f.admin.ID, store.IntegrationDetails{
		Name: "Unapproved", RedirectURIs: []string{oauthTestRedirect},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		edit func(url.Values)
	}{
		{"unknown client", func(v url.Values) { v.Set("client_id", "nope") }},
		{"no client", func(v url.Values) { v.Del("client_id") }},
		{"unregistered redirect", func(v url.Values) { v.Set("redirect_uri", "https://evil.example/cb") }},
		{"redirect prefix", func(v url.Values) { v.Set("redirect_uri", oauthTestRedirect+"&x=1") }},
		{"repeated redirect", func(v url.Values) { v.Add("redirect_uri", "https://evil.example/cb") }},
		{"pending integration", func(v url.Values) { v.Set("client_id", pending.ClientID) }},
	} {
		v := f.params()
		tc.edit(v)
		// Signed out too: the link is judged before anyone is asked to sign in.
		for _, sess := range []*http.Cookie{f.sess, nil} {
			var resp *http.Response
			if sess != nil {
				resp = do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+v.Encode(), sess)
			} else {
				resp = do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+v.Encode())
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s (signed in: %v) = %d %q, want a 400 page", tc.name, sess != nil, resp.StatusCode, resp.Header.Get("Location"))
			}
		}
	}

	for _, tc := range []struct {
		name, err string
		edit      func(url.Values)
	}{
		{"token response type", "unsupported_response_type", func(v url.Values) { v.Set("response_type", "token") }},
		{"no state", "invalid_request", func(v url.Values) { v.Del("state") }},
		{"plain PKCE", "invalid_request", func(v url.Values) { v.Set("code_challenge_method", "plain") }},
		{"no PKCE", "invalid_request", func(v url.Values) { v.Del("code_challenge"); v.Del("code_challenge_method") }},
		{"unknown scope", "invalid_scope", func(v url.Values) { v.Set("scope", "org.everything:write") }},
		{"no scope", "invalid_scope", func(v url.Values) { v.Del("scope") }},
	} {
		v := f.params()
		tc.edit(v)
		resp := do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+v.Encode(), f.sess)
		_ = resp.Body.Close()
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != http.StatusSeeOther || loc.Host != "meshcoord.example" || loc.Query().Get("error") != tc.err {
			t.Errorf("%s = %d %q, want a redirect with %s", tc.name, resp.StatusCode, resp.Header.Get("Location"), tc.err)
		}
	}

	// A valid request from someone signed out goes through sign-in first.
	resp := do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+f.params().Encode())
	_ = resp.Body.Close()
	if loc, _ := url.Parse(resp.Header.Get("Location")); resp.StatusCode != http.StatusSeeOther ||
		loc.Host != f.h.auth || !strings.HasPrefix(loc.Query().Get("next"), oauthAuthorizePath+"?") {
		t.Errorf("signed out = %d %q, want sign-in that comes back here", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// TestOAuthConsentNeedsAnOrgAdmin: only orgs the person administers are
// offered, and posting another org is refused.
func TestOAuthConsentNeedsAnOrgAdmin(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	member, sess := appLogin(t, f.ts, f.st, f.ctx, f.h.app, "justamember")
	if err := f.st.AddOrgMember(f.ctx, f.org.ID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}

	body := readBody(t, do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+f.params().Encode(), sess))
	if !strings.Contains(body, "oauth-no-orgs") || strings.Contains(body, "oauth-approve") || strings.Contains(body, f.org.Slug) {
		t.Fatal("a plain member is offered an org to connect")
	}

	form := f.params()
	form.Set("decision", "approve")
	form.Set("org", f.org.Slug)
	resp := post(t, f.ts, f.h.app, oauthAuthorizePath, form, sess)
	if body := readBody(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, "oauth-problem") {
		t.Fatalf("a member approving = %d, want the consent screen with a problem", resp.StatusCode)
	}

	// Cancelling goes back with access_denied, for anyone.
	form.Set("decision", "deny")
	resp = post(t, f.ts, f.h.app, oauthAuthorizePath, form, sess)
	_ = resp.Body.Close()
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc == nil || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "xyz" {
		t.Errorf("deny = %q, want access_denied with the state", resp.Header.Get("Location"))
	}
}

// TestOAuthConsentAllowsTheRedirect: the consent page's CSP lets its form
// redirect to the integration, which browsers otherwise block.
func TestOAuthConsentAllowsTheRedirect(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	resp := do(t, f.ts, f.h.app, oauthAuthorizePath+"?"+f.params().Encode(), f.sess)
	_ = resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action https://meshcoord.example ") {
		t.Errorf("consent CSP doesn't allow the redirect: %s", csp)
	}
}

// TestAPIHostIsSeparate: integrations' server-to-server endpoints are only on
// the API host, which answers in JSON, sets no cookies and nothing cacheable;
// the consent screen is only on the app host.
func TestAPIHostIsSeparate(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)

	resp := post(t, f.ts, f.h.app, "/oauth/token", url.Values{"grant_type": {"authorization_code"}})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("token endpoint on the app host = %d, want 404", resp.StatusCode)
	}
	resp = do(t, f.ts, f.h.api, oauthAuthorizePath+"?"+f.params().Encode(), f.sess)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("consent screen on the API host = %d, want 404", resp.StatusCode)
	}

	for _, path := range []string{"/nope", "/oauth/token"} {
		resp := do(t, f.ts, f.h.api, path, f.sess)
		var body map[string]any
		err := json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if err != nil || body["error"] == nil || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s on the API host: %v %v, want a JSON error", path, body, err)
		}
		if len(resp.Cookies()) != 0 {
			t.Errorf("GET %s on the API host set cookies: %v", path, resp.Cookies())
		}
		h := resp.Header
		if h.Get("Cache-Control") != "no-store" || h.Get("Content-Security-Policy") != "default-src 'none'; frame-ancestors 'none'" {
			t.Errorf("GET %s on the API host headers: %v", path, h)
		}
	}
}
