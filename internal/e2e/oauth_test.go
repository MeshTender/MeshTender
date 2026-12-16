//go:build browser

package e2e

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// fakeIntegration is an integration on its own origin, which the browser
// reaches like the app: every path answers with a plain page, and the query
// each visit arrives with is recorded.
type fakeIntegration struct {
	origin   string
	callback string
	got      chan url.Values
}

func startFakeIntegration(t *testing.T) *fakeIntegration {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeIntegration{got: make(chan url.Values, 8)}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.got <- r.URL.Query()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Back</title><p data-testid="integration-callback">Back at the integration</p>`)
	}))
	ts.Listener.Close()
	ts.Listener = ln
	ts.StartTLS()
	t.Cleanup(ts.Close)
	f.origin = fmt.Sprintf("https://integration.%s:%d", browserHost(), ln.Addr().(*net.TCPAddr).Port)
	f.callback = f.origin + "/cb"
	return f
}

// TestE2EOAuthConsentRedirects: an org admin connects an integration on the
// consent screen and the browser follows the form's redirect to the
// integration's own origin, which the CSP's form-action would block unless the
// page allows it. Cancelling goes back too.
func TestE2EOAuthConsentRedirects(t *testing.T) {
	srv := newE2EServer(t)
	admin, cookie := srv.login(t, "e2eoauthadmin")
	if _, err := srv.store.CreateOrg(srv.ctx, "Radio Club", admin.ID); err != nil {
		t.Fatal(err)
	}
	fake := startFakeIntegration(t)
	i, err := srv.store.CreateIntegration(srv.ctx, admin.ID, store.IntegrationDetails{
		Name: "MeshCoord", RedirectURIs: []string{fake.callback}, InitiateURL: "https://meshcoord.example/go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.ApproveIntegration(srv.ctx, i.ID, admin.ID, []string{store.ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	authorize := srv.appURL + "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {i.ClientID}, "redirect_uri": {fake.callback},
		"scope": {store.ScopeOrgRepeatersRead}, "state": {"xyz"},
		"code_challenge":        {store.PKCEChallenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")},
		"code_challenge_method": {"S256"},
	}.Encode()

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	back := func(name, button string) url.Values {
		t.Helper()
		if err := chromedp.Do(bctx,
			step(name,
				chromedp.Navigate(authorize),
				chromedp.WaitVisible(chromedp.CSS(`[data-testid="oauth-org"]`)),
				chromedp.Click(chromedp.CSS(`[data-testid="`+button+`"]`)),
				chromedp.WaitVisible(chromedp.CSS(`[data-testid="integration-callback"]`))),
		); err != nil {
			t.Fatalf("browser run: %v", err)
		}
		return <-fake.got
	}

	if err := chromedp.Do(bctx, networkEnable(), logEnable(), setSessionCookie(cookie)); err != nil {
		t.Fatal(err)
	}
	if q := back("cancel", "oauth-deny"); q.Get("error") != "access_denied" || q.Get("state") != "xyz" {
		t.Errorf("cancel arrived with %v", q)
	}
	q := back("connect", "oauth-approve")
	if q.Get("code") == "" || q.Get("state") != "xyz" {
		t.Fatalf("connect arrived with %v", q)
	}
	watch.assertClean(t)
}

// TestE2EConnectFromOrgSettings: an org admin connects an integration from
// Settings › Integrations. Connect takes them to the integration's site (a
// redirect the page's CSP has to allow), the consent screen has the org
// already chosen, the return shows it connected, and Disconnect ends it.
func TestE2EConnectFromOrgSettings(t *testing.T) {
	srv := newE2EServer(t)
	admin, cookie := srv.login(t, "e2econnectadmin")
	if _, err := srv.store.CreateOrg(srv.ctx, "First Club", admin.ID); err != nil {
		t.Fatal(err)
	}
	org, err := srv.store.CreateOrg(srv.ctx, "Second Club", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	fake := startFakeIntegration(t)
	i, err := srv.store.CreateIntegration(srv.ctx, admin.ID, store.IntegrationDetails{
		Name: "MeshCoord", RedirectURIs: []string{fake.callback}, InitiateURL: fake.origin + "/go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.ApproveIntegration(srv.ctx, i.ID, admin.ID, []string{store.ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	settings := srv.appURL + "/orgs/" + org.Slug + "/settings/integrations"
	authorize := srv.appURL + "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {i.ClientID}, "redirect_uri": {fake.callback},
		"scope": {store.ScopeOrgRepeatersRead}, "state": {"xyz"},
		"code_challenge":        {store.PKCEChallenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")},
		"code_challenge_method": {"S256"},
	}.Encode()

	secret, err := srv.store.RotateIntegrationSecret(srv.ctx, i.ID, admin.ID)
	if err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	dialogs := acceptDialogs(t, bctx)
	var selected string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("connect from settings",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug+"/settings"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="org-settings-integrations"]`))),
			chromedp.Click(chromedp.CSS(`[data-testid="integration-connect"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integration-callback"]`))),
		step("consent with the org already chosen",
			chromedp.Navigate(authorize),
			into(chromedp.Value(chromedp.CSS(`[data-testid="oauth-org"]`)), &selected),
			chromedp.Click(chromedp.CSS(`[data-testid="oauth-approve"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integration-callback"]`))),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	if selected != org.Slug {
		t.Errorf("consent screen chose %q, want %q", selected, org.Slug)
	}
	if q := <-fake.got; q.Encode() != "" {
		t.Errorf("Connect told the integration %v; the org goes only in the session", q)
	}
	// The integration's server redeems the code; only then is it connected.
	srv.redeemOAuthCode(t, i.ClientID, secret, (<-fake.got).Get("code"), fake.callback)

	if err := chromedp.Do(bctx,
		step("come back and see it connected",
			chromedp.Navigate(settings+"?integration="+i.ClientID),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integration-connected"]`))),
		step("disconnect, after confirming",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-disconnect"]`))),
			dialogs.waitFor("Disconnect MeshCoord?"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integrations-none-connected"]`))),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	conns, err := srv.store.ListOrgConnections(srv.ctx, org.ID)
	if err != nil || len(conns) != 0 {
		t.Errorf("still connected after Disconnect: %v, %v", conns, err)
	}
	watch.assertClean(t)
}

// redeemOAuthCode does what an integration's server does with the code the
// consent screen sent back: it exchanges it on the API host.
func (e *e2eServer) redeemOAuthCode(t *testing.T, clientID, secret, code, redirectURI string) {
	t.Helper()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {redirectURI}, "code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"}}
	req, err := http.NewRequest(http.MethodPost, e.hostURL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = apiHost()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(clientID, secret)
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeeming the code = %d", resp.StatusCode)
	}
}
