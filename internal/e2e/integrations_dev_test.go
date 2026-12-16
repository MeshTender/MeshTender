//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2ERegisterIntegration: a member with the build-integrations capability
// gets from their account page to a registered integration and a client secret,
// and rotating it asks first. Runs clean under the CSP.
func TestE2ERegisterIntegration(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2ebuilder")
	if err := srv.store.SetCapabilities(srv.ctx, user.ID, store.Capabilities{BuildIntegrations: true}); err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	dialogs := acceptDialogs(t, bctx)

	var clientID, firstSecret, secondSecret string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open integrations from the account page",
			chromedp.Navigate(srv.authURL+"/account"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="account-integrations-link"]`))),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integrations-empty"]`))),
		step("register",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-new"]`))),
			chromedp.SendKeys(chromedp.CSS(`#int_name`), "MeshCoord"),
			chromedp.SendKeys(chromedp.CSS(`#int_initiate`), "https://meshcoord.example/connect"),
			chromedp.SendKeys(chromedp.CSS(`#int_redirects`), "https://meshcoord.example/oauth/callback"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-save"]`))),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="integration-pending"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="integration-client-id"]`)), &clientID)),
		step("generate a secret",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-rotate-secret"]`))),
			into(chromedp.Text(chromedp.CSS(`[data-testid="integration-secret"]`)), &firstSecret)),
		step("rotate it, after confirming",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="integration-rotate-secret"]`))),
			dialogs.waitFor("stops working immediately"),
			into(chromedp.Text(chromedp.CSS(`[data-testid="integration-secret"]`)), &secondSecret)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}

	clientID, secondSecret = strings.TrimSpace(clientID), strings.TrimSpace(secondSecret)
	if firstSecret == "" || strings.TrimSpace(firstSecret) == secondSecret {
		t.Fatalf("secrets %q then %q: want two different ones", firstSecret, secondSecret)
	}
	if _, ok, err := srv.store.AuthenticateIntegration(srv.ctx, clientID, secondSecret); !ok || err != nil {
		t.Fatalf("the secret the page showed doesn't authenticate %q: ok=%v err=%v", clientID, ok, err)
	}
	watch.assertClean(t)
}
