//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2EConfigProfileSelect: the profile list on the recommended configuration
// selects a profile — clicking a row shows that profile's base settings on the left
// and marks the row active — under the strict CSP.
func TestE2EConfigProfileSelect(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2ecfgselect")
	org, err := srv.store.CreateOrg(srv.ctx, "Config Select Org", user.ID) // creator = admin
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	for _, p := range []struct{ name, comment string }{{"ESP32", "esp base"}, {"nRF52", "nrf base"}} {
		if _, err := srv.store.CreateProfile(srv.ctx, org.ID, p.name, []store.ConfigStep{{Comment: p.comment}}); err != nil {
			t.Fatalf("create profile %s: %v", p.name, err)
		}
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var heading, steps string
	var rowActive bool
	cfgURL := srv.appURL + "/orgs/" + org.Slug + "/guide/repeaters"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the configuration",
			chromedp.Navigate(cfgURL),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="config-profile-list"]`))),
		// Click the second row's name to select it.
		step("select the second profile",
			chromedp.Click(chromedp.CSS(`[data-testid="config-profile-row"]:nth-of-type(2)`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="config-preview"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="config-preview"] .card-title`)), &heading),
			into(chromedp.Text(chromedp.CSS(`[data-testid="config-commands"]`)), &steps),
			evalInto(`!!document.querySelector('[data-testid="config-profile-row"]:nth-of-type(2).active')`, &rowActive)),
	); err != nil {
		t.Fatalf("browser run against %s: %v", cfgURL, err)
	}
	if !strings.Contains(heading, "nRF52") {
		t.Fatalf("selected profile heading = %q, want it to name nRF52", heading)
	}
	if !strings.Contains(steps, "nrf base") {
		t.Fatalf("selected profile steps = %q, want nRF52's base settings", steps)
	}
	if !rowActive {
		t.Fatal("the selected profile's row should be marked active")
	}
	watch.assertClean(t)
}

// TestE2EConfigProfileNewPage: an admin adds a profile from Settings ›
// Configuration profiles — New opens the editor page, and saving lands back on
// the list with the new profile selected.
func TestE2EConfigProfileNewPage(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2ecfgadd")
	org, err := srv.store.CreateOrg(srv.ctx, "Config Add Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var heading, currentURL string
	cfgURL := srv.appURL + "/orgs/" + org.Slug + "/settings/profiles"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the configuration",
			chromedp.Navigate(cfgURL),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="config-profile-add"]`))),
		step("open the new-profile form",
			chromedp.Click(chromedp.CSS(`[data-testid="config-profile-add"]`)),
			chromedp.WaitVisible(chromedp.CSS(`input[name=profile_name]`))),
		step("save the new profile",
			chromedp.SetValue(chromedp.CSS(`input[name=profile_name]`), "Heltec"),
			chromedp.SetValue(chromedp.CSS(`textarea[name=profile_steps]`), "# heltec base"),
			chromedp.Click(chromedp.CSS(`[data-testid="save-profile"]`)),
			// Back on the list, now showing the new profile.
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="config-profile-list"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="config-preview"] .card-title`)), &heading),
			into(chromedp.Location(), &currentURL)),
	); err != nil {
		t.Fatalf("browser run against %s: %v", cfgURL, err)
	}
	if !strings.Contains(heading, "Heltec") {
		t.Fatalf("after saving, left panel heading = %q, want it to name Heltec", heading)
	}
	if !strings.Contains(currentURL, "/settings/profiles?profile=Heltec") {
		t.Fatalf("after saving, URL = %q, want Settings › Configuration profiles with Heltec selected", currentURL)
	}
	watch.assertClean(t)
}
