//go:build browser

package e2e

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// TestAdminUsersActionsModal drives the reworked admin users page in a real
// browser: open a row's Actions dropdown, pick Permissions, and confirm the
// modal loads the form via htmx — exercising the Bootstrap dropdown + modal +
// htmx-fragment interaction and asserting the strict CSP isn't tripped (the one
// thing Go handler tests can't see).
func TestAdminUsersActionsModal(t *testing.T) {
	srv := newE2EServer(t)
	// login()'s first account bootstraps the manage-users capability, so it can
	// reach /admin/users.
	_, cookie := srv.login(t, "e2eadmin")

	ctx, cancel, watch := startBrowser(t)
	defer cancel()

	if err := chromedp.Do(ctx,
		setSessionCookie(cookie),
		step("open the user list",
			chromedp.Navigate(srv.appURL+"/admin/users"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="user-row"]`))),
		step("open a user's actions",
			chromedp.Click(chromedp.CSS(`[data-testid="user-actions"]`)), // open the dropdown
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="user-permissions"]`))),
		step("open their permissions",
			chromedp.Click(chromedp.CSS(`[data-testid="user-permissions"]`)), // open the modal + htmx load
			// The permissions form arrives in the modal via htmx.
			chromedp.WaitVisible(chromedp.CSS(`#user-modal-content input[name="manage_users"]`))),
	); err != nil {
		t.Fatalf("drive admin users modal: %v", err)
	}

	watch.assertClean(t)
}
