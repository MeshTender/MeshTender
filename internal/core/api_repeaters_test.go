package core

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

// connect runs the OAuth flow for the fixture's org and returns the token.
func (f oauthFixture) connect(t *testing.T) string {
	t.Helper()
	resp, tok := f.redeem(t, f.approve(t, f.sess, f.org.Slug).Query().Get("code"))
	access, _ := tok["access_token"].(string)
	if resp.StatusCode != http.StatusOK || access == "" {
		t.Fatalf("connect = %d %v", resp.StatusCode, tok)
	}
	return access
}

// apiGet calls the API host with a bearer token ("" sends none).
func (f oauthFixture) apiGet(t *testing.T, path, token string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = f.h.api
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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

// TestAPIOrgRepeaters: the token lists its own org's repeaters, with the
// member-only link for each and the public link only where the owner
// published one.
func TestAPIOrgRepeaters(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	member, err := f.st.CreateUser(f.ctx, "repmember", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddOrgMember(f.ctx, f.org.ID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}
	mk := func(owner int64, name string, key byte, public bool) *store.Repeater {
		t.Helper()
		r, err := f.st.CreateRepeater(f.ctx, &store.Repeater{OwnerID: owner, Name: name,
			PublicKeyHex: strings.Repeat(string("0123456789abcdef"[key]), 64),
			RadioFreqHz:  910_525_000, RadioBwHz: 62_500, RadioSF: 7, RadioCR: 5, ExposePublicPage: public})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	private := mk(member.ID, "Hilltop", 1, false)
	public := mk(f.admin.ID, "Water Tower", 2, true)
	optedOut := mk(member.ID, "Opted Out", 3, false)
	if err := f.st.SetRepeaterOrgExcluded(f.ctx, f.org.ID, optedOut.ID, true); err != nil {
		t.Fatal(err)
	}
	outsider, err := f.st.CreateUser(f.ctx, "outsider", "")
	if err != nil {
		t.Fatal(err)
	}
	mk(outsider.ID, "Elsewhere", 4, true)

	token := f.connect(t)
	resp, body := f.apiGet(t, "/v1/org/repeaters", token)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list = %d %v", resp.StatusCode, body)
	}
	if _, ok := body["next_cursor"]; ok {
		t.Errorf("one page has a next cursor: %v", body)
	}
	list, _ := body["repeaters"].([]any)
	got := map[string]map[string]any{}
	for _, e := range list {
		m, _ := e.(map[string]any)
		id, _ := m["id"].(string)
		got[id] = m
	}
	if len(got) != 2 || got[private.PublicID] == nil || got[public.PublicID] == nil {
		t.Fatalf("listed %v, want just Hilltop and Water Tower", got)
	}
	p := got[private.PublicID]
	if p["name"] != "Hilltop" || p["public_key"] != private.PublicKeyHex ||
		p["app_url"] != "http://"+f.h.app+"/repeaters/"+private.PublicID {
		t.Errorf("Hilltop = %v", p)
	}
	if _, ok := p["public_url"]; ok {
		t.Errorf("an unpublished repeater has a public link: %v", p)
	}
	if pub := got[public.PublicID]; pub["public_url"] != "http://"+f.h.root+"/r/"+public.PublicID {
		t.Errorf("Water Tower = %v, want its public link", pub)
	}
}

// TestAPIBearerRejections: the API answers only a live token carrying the
// scope, with the RFC 6750 challenge otherwise.
func TestAPIBearerRejections(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	token := f.connect(t)
	const path = "/v1/org/repeaters"

	check := func(name, tok string, status int, code string) {
		t.Helper()
		resp, body := f.apiGet(t, path, tok)
		challenge := resp.Header.Get("WWW-Authenticate")
		if resp.StatusCode != status || (code != "" && body["error"] != code) ||
			!strings.HasPrefix(challenge, "Bearer ") || (code != "" && !strings.Contains(challenge, code)) {
			t.Errorf("%s = %d %v, challenge %q; want %d %s", name, resp.StatusCode, body, challenge, status, code)
		}
	}
	check("no token", "", http.StatusUnauthorized, "")
	if _, body := f.apiGet(t, path, ""); body["error"] != "unauthorized" {
		t.Errorf("no token body = %v, want error unauthorized", body)
	}
	check("unknown token", "not-a-token", http.StatusUnauthorized, "invalid_token")

	// A grant without the scope. Only one scope exists so far, so strip it.
	if _, err := f.st.Pool().Exec(f.ctx, `UPDATE integration_grants SET scopes = '{}'`); err != nil {
		t.Fatal(err)
	}
	check("missing scope", token, http.StatusForbidden, "insufficient_scope")

	token = f.connect(t)
	if err := f.st.DisableIntegration(f.ctx, f.i.ID); err != nil {
		t.Fatal(err)
	}
	check("disabled integration", token, http.StatusUnauthorized, "invalid_token")
	if err := f.st.ApproveIntegration(f.ctx, f.i.ID, f.admin.ID, []string{store.ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	if resp, _ := f.apiGet(t, path, token); resp.StatusCode != http.StatusOK {
		t.Fatalf("after re-approval = %d", resp.StatusCode)
	}
	if _, err := f.st.RevokeGrantToken(f.ctx, f.i.ID, token); err != nil {
		t.Fatal(err)
	}
	check("revoked", token, http.StatusUnauthorized, "invalid_token")
}

// TestAPIThrottlesEachGrant: a grant that bursts past its budget is told to
// slow down.
func TestAPIThrottlesEachGrant(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	token := f.connect(t)
	for n := range 100 {
		resp, _ := f.apiGet(t, "/v1/org/repeaters", token)
		if resp.StatusCode == http.StatusTooManyRequests {
			if n < 50 || resp.Header.Get("Retry-After") == "" {
				t.Fatalf("throttled after %d requests, Retry-After %q", n, resp.Header.Get("Retry-After"))
			}
			return
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d = %d", n, resp.StatusCode)
		}
	}
	t.Fatal("100 requests in a burst were never throttled")
}
