//go:build browser

package e2e

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// integrationApp is a working integration on its own origin, the way
// MeshCoord would be built against docs/integrations.md: its connect URL starts
// the authorization request with PKCE, and its callback redeems the code from
// the server side, calls the API with the token, and sends the admin back to
// the organization's settings.
type integrationApp struct {
	srv    *e2eServer
	origin string

	mu       sync.Mutex
	clientID string
	secret   string
	verifier string
	state    string
	// What the callback got: the token response and the repeater list.
	token     map[string]any
	repeaters []map[string]any
	failure   string
}

func startIntegrationApp(t *testing.T, srv *e2eServer) *integrationApp {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	a := &integrationApp{srv: srv}
	a.origin = fmt.Sprintf("https://integration.%s:%d", browserHost(), ln.Addr().(*net.TCPAddr).Port)
	mux := http.NewServeMux()
	mux.HandleFunc("/connect", a.connect)
	mux.HandleFunc("/callback", a.callback)
	ts := httptest.NewUnstartedServer(mux)
	ts.Listener.Close()
	ts.Listener = ln
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return a
}

func (a *integrationApp) redirectURI() string { return a.origin + "/callback" }

// credentials records what the developer copied from their integration's page.
func (a *integrationApp) credentials(clientID, secret string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clientID, a.secret = strings.TrimSpace(clientID), strings.TrimSpace(secret)
}

// connect is the Connect URL: it starts the authorization request.
func (a *integrationApp) connect(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.verifier, a.state = randomString(), randomString()
	q := url.Values{
		"response_type": {"code"}, "client_id": {a.clientID}, "redirect_uri": {a.redirectURI()},
		"scope": {store.ScopeOrgRepeatersRead}, "state": {a.state},
		"code_challenge": {store.PKCEChallenge(a.verifier)}, "code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, a.srv.appURL+"/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// callback redeems the code, reads the org's repeaters, and sends the admin
// back to MeshTender.
func (a *integrationApp) callback(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fail := func(msg string) {
		a.failure = msg
		http.Error(w, msg, http.StatusBadRequest)
	}
	q := r.URL.Query()
	if q.Get("state") != a.state || q.Get("code") == "" {
		fail("callback with " + q.Encode())
		return
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")},
		"redirect_uri": {a.redirectURI()}, "code_verifier": {a.verifier}}
	req, _ := http.NewRequest(http.MethodPost, a.srv.hostURL+"/oauth/token", strings.NewReader(form.Encode()))
	req.Host = strings.TrimPrefix(a.srv.apiURL, "https://")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(a.clientID, a.secret)
	if status, err := a.srv.callJSON(req, &a.token); err != nil || status != http.StatusOK {
		fail(fmt.Sprintf("token: %d %v %v", status, err, a.token))
		return
	}
	var page struct {
		Repeaters []map[string]any `json:"repeaters"`
	}
	if status, err := a.callAPI(&page); err != nil || status != http.StatusOK {
		fail(fmt.Sprintf("repeaters: %d %v", status, err))
		return
	}
	a.repeaters = page.Repeaters
	org, _ := a.token["org"].(map[string]any)
	slug, _ := org["slug"].(string)
	http.Redirect(w, r, a.srv.appURL+"/orgs/"+slug+"/settings/integrations?integration="+url.QueryEscape(a.clientID), http.StatusFound)
}

// callAPI lists the org's repeaters with the token the callback got.
func (a *integrationApp) callAPI(into any) (int, error) {
	token, _ := a.token["access_token"].(string)
	req, _ := http.NewRequest(http.MethodGet, a.srv.hostURL+"/v1/org/repeaters", nil)
	req.Host = strings.TrimPrefix(a.srv.apiURL, "https://")
	req.Header.Set("Authorization", "Bearer "+token)
	return a.srv.callJSON(req, into)
}

// callJSON sends req to the test server from this process and decodes the JSON
// answer into v.
func (e *e2eServer) callJSON(req *http.Request, v any) (int, error) {
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(v)
}

func randomString() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// TestE2EIntegrationRoundTrip is the whole life of an integration, each part
// done by the person who would do it, through the UI: a developer registers it
// and generates a secret, a site admin approves it, and an org admin connects
// it from their organization's settings and approves it on the consent screen
// (with that organization already chosen). The integration redeems the code
// from its own server and reads the organization's repeaters with the token.
// When the org admin disconnects it, the token stops working.
func TestE2EIntegrationRoundTrip(t *testing.T) {
	srv := newE2EServer(t)
	builder, builderCookie := srv.login(t, "e2erounddev")
	siteAdmin, siteAdminCookie := srv.login(t, "e2eroundsite")
	orgAdmin, orgAdminCookie := srv.login(t, "e2eroundorg")
	for u, caps := range map[int64]store.Capabilities{
		builder.ID:   {BuildIntegrations: true},
		siteAdmin.ID: {ManageUsers: true},
		orgAdmin.ID:  {},
	} {
		if err := srv.store.SetCapabilities(srv.ctx, u, caps); err != nil {
			t.Fatal(err)
		}
	}
	// Two organizations, so the consent screen's choice comes from Connect.
	if _, err := srv.store.CreateOrg(srv.ctx, "First Club", orgAdmin.ID); err != nil {
		t.Fatal(err)
	}
	org, err := srv.store.CreateOrg(srv.ctx, "Second Club", orgAdmin.ID)
	if err != nil {
		t.Fatal(err)
	}
	rep := srv.newRepeater(t, orgAdmin.ID, "Hilltop")
	app := startIntegrationApp(t, srv)

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	dialogs := acceptDialogs(t, bctx)

	var clientID, secret, chosen string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(builderCookie),
		step("the developer registers it",
			chromedp.Navigate(srv.authURL+"/account/integrations/new"),
			chromedp.SendKeys(chromedp.CSS(`#int_name`), "MeshCoord"),
			chromedp.SendKeys(chromedp.CSS(`#int_initiate`), app.origin+"/connect"),
			chromedp.SendKeys(chromedp.CSS(`#int_redirects`), app.redirectURI()),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-save"]`))),
			into(chromedp.Text(chromedp.CSS(`[data-testid="integration-client-id"]`)), &clientID),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-rotate-secret"]`))),
			into(chromedp.Text(chromedp.CSS(`[data-testid="integration-secret"]`)), &secret)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	app.credentials(clientID, secret)

	if err := chromedp.Do(bctx,
		setSessionCookie(siteAdminCookie),
		step("a site admin approves it",
			chromedp.Navigate(srv.appURL+"/admin/integrations/"+app.clientID),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="admin-integration-approve"]`))),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="admin-integration-disable"]`))),
		setSessionCookie(orgAdminCookie),
		step("an org admin clicks Connect",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug+"/settings"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="org-settings-integrations"]`))),
			chromedp.Click(chromedp.CSS(`[data-testid="integration-connect"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="oauth-approve"]`)),
			into(chromedp.Value(chromedp.CSS(`[data-testid="oauth-org"]`)), &chosen)),
		step("approves it, and comes back connected",
			chromedp.Click(chromedp.CSS(`[data-testid="oauth-approve"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integration-connected"]`))),
	); err != nil {
		t.Fatalf("browser run: %v (integration: %s)", err, app.failure)
	}

	if chosen != org.Slug {
		t.Errorf("the consent screen chose %q, want %q, the org Connect started from", chosen, org.Slug)
	}
	app.mu.Lock()
	tokenOrg, _ := app.token["org"].(map[string]any)
	repeaters := app.repeaters
	app.mu.Unlock()
	if tokenOrg["name"] != "Second Club" || tokenOrg["id"] == "" {
		t.Errorf("token response org = %v", tokenOrg)
	}
	if len(repeaters) != 1 || repeaters[0]["id"] != rep.PublicID || repeaters[0]["public_key"] != rep.PublicKeyHex ||
		repeaters[0]["app_url"] != srv.appURL+"/repeaters/"+rep.PublicID {
		t.Errorf("the API listed %v, want Hilltop", repeaters)
	}

	if err := chromedp.Do(bctx,
		step("the org admin disconnects it, after confirming",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-disconnect"]`))),
			dialogs.waitFor("Disconnect MeshCoord?"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integrations-none-connected"]`))),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	app.mu.Lock()
	var body map[string]any
	status, err := app.callAPI(&body)
	app.mu.Unlock()
	if err != nil || status != http.StatusUnauthorized || body["error"] != "invalid_token" {
		t.Errorf("the API after disconnecting = %d %v %v, want 401 invalid_token", status, body, err)
	}
	watch.assertClean(t)
}
