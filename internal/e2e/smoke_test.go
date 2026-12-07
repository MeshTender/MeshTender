//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestE2ESmokeMaintenancePage is the harness "first light": it proves the whole
// browser-test plumbing works end to end — a headless Chrome in a container
// authenticates via an injected session cookie, reaches the app on the Docker
// host, renders a protected page, and runs it under the strict CSP with no
// violations. It asserts nothing about any specific bug.
func TestE2ESmokeMaintenancePage(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "smokeuser")
	rep := srv.newRepeater(t, user.ID, "Smoke Repeater")

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	url := srv.appURL + "/repeaters/" + rep.PublicID + "/maintenance"
	var formHTML string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the maintenance page",
			chromedp.Navigate(url),
			chromedp.WaitVisible(chromedp.CSS(`form[action$="/maintenance"]`)),
			into(chromedp.OuterHTML(chromedp.CSS(`form[action$="/maintenance"]`)), &formHTML)),
	); err != nil {
		t.Fatalf("browser run against %s: %v", url, err)
	}

	if !strings.Contains(formHTML, "Add entry") {
		t.Fatalf("maintenance page did not render the Add-entry form; got:\n%s", formHTML)
	}
	watch.assertClean(t)
}
