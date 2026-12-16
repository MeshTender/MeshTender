//go:build browser

package e2e

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2EAdminApprovesIntegration: a user manager finds a waiting integration
// from the admin index, approves it, then disables it after confirming. Runs
// clean under the CSP.
func TestE2EAdminApprovesIntegration(t *testing.T) {
	srv := newE2EServer(t)
	admin, cookie := srv.login(t, "e2eintadmin")
	if err := srv.store.SetCapabilities(srv.ctx, admin.ID, store.Capabilities{ManageUsers: true}); err != nil {
		t.Fatal(err)
	}
	i, err := srv.store.CreateIntegration(srv.ctx, admin.ID, store.IntegrationDetails{
		Name: "MeshCoord", RedirectURIs: []string{"https://meshcoord.example/cb"}, InitiateURL: "https://meshcoord.example/go",
	})
	if err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	dialogs := acceptDialogs(t, bctx)

	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("find it from the admin index",
			chromedp.Navigate(srv.appURL+"/admin"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="admin-integrations"]`))),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="filter-pending"]`))),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="admin-integration-row"]`)))),
		step("approve",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="admin-integration-approve"]`))),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="admin-integration-disable"]`))),
		step("disable, after confirming",
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="admin-integration-disable"]`))),
			dialogs.waitFor("stops working immediately")),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}

	got, err := srv.store.GetIntegration(srv.ctx, i.ID)
	if err != nil || got.Status != store.IntegrationDisabled || len(got.AllowedScopes) != 1 {
		t.Fatalf("after the run: %+v, %v", got, err)
	}
	watch.assertClean(t)
}
