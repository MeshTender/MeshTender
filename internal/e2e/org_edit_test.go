//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestE2EOrgProfileSettingsSave: an admin edits the org's profile in place on
// Settings › Profile and saves it, landing back there with a confirmation, under
// the strict CSP.
func TestE2EOrgProfileSettingsSave(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2eorgprofile")
	org, err := srv.store.CreateOrg(srv.ctx, "Profile Org", user.ID) // creator = admin
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var name string
	settingsURL := srv.appURL + "/orgs/" + org.Slug + "/settings"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open Settings › Profile",
			chromedp.Navigate(settingsURL),
			chromedp.WaitVisible(chromedp.CSS(`#org_name`)),
			into(chromedp.Value(chromedp.CSS(`#org_name`)), &name)),
		step("change the region and save",
			chromedp.SetValue(chromedp.CSS(`#org_region`), "Buffalo, NY"),
			chromedp.Click(chromedp.CSS(`[data-testid="save-profile-settings"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="flash-ok"]`))),
	); err != nil {
		t.Fatalf("browser run against %s: %v", settingsURL, err)
	}
	if name != "Profile Org" {
		t.Fatalf("profile name field = %q, want %q", name, "Profile Org")
	}
	if got, err := srv.store.GetOrg(srv.ctx, org.ID); err != nil || got.Region != "Buffalo, NY" {
		t.Fatalf("region after save = %+v, %v", got, err)
	}
	watch.assertClean(t)
}

// TestE2EOrgProfileSettingsKeepsWorkOnError: a server validation error (renaming
// to a slug already taken — passes HTML5 checks, rejected server-side) re-renders
// Settings › Profile with the error shown and the entered work preserved.
func TestE2EOrgProfileSettingsKeepsWorkOnError(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2eorgerr")
	// Two orgs owned by the same admin; renaming one onto the other's slug collides.
	if _, err := srv.store.CreateOrg(srv.ctx, "Alpha", user.ID); err != nil {
		t.Fatalf("create org alpha: %v", err)
	}
	beta, err := srv.store.CreateOrg(srv.ctx, "Beta", user.ID)
	if err != nil {
		t.Fatalf("create org beta: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var errText, nameVal, slugVal string
	settingsURL := srv.appURL + "/orgs/" + beta.Slug + "/settings"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open Settings › Profile",
			chromedp.Navigate(settingsURL),
			chromedp.WaitVisible(chromedp.CSS(`#org_slug`))),
		step("rename onto a taken slug and save",
			chromedp.SetValue(chromedp.CSS(`#org_name`), "Beta Renamed"),
			chromedp.SetValue(chromedp.CSS(`#org_slug`), "alpha"),
			chromedp.Click(chromedp.CSS(`[data-testid="save-profile-settings"]`))),
		step("see the error with the work kept",
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="settings-form-error"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="settings-form-error"]`)), &errText),
			into(chromedp.Value(chromedp.CSS(`#org_name`)), &nameVal),
			into(chromedp.Value(chromedp.CSS(`#org_slug`)), &slugVal)),
	); err != nil {
		t.Fatalf("browser run against %s: %v", settingsURL, err)
	}
	if !strings.Contains(errText, "already taken") {
		t.Fatalf("error = %q", errText)
	}
	if nameVal != "Beta Renamed" || slugVal != "alpha" {
		t.Fatalf("entered values not preserved: name %q, slug %q", nameVal, slugVal)
	}
	watch.assertClean(t)
}

// TestE2EOrgLinksSettingsAddRow: the links editor on Settings › Profile works —
// "Add link" appends a row, and a saved link comes back on the page.
func TestE2EOrgLinksSettingsAddRow(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2eorglinks")
	org, err := srv.store.CreateOrg(srv.ctx, "Links Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	const countRows = `document.querySelectorAll('[data-testid="settings-links"] .link-row').length`
	var before, after int
	settingsURL := srv.appURL + "/orgs/" + org.Slug + "/settings"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open Settings › Profile",
			chromedp.Navigate(settingsURL),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="add-link"]`)),
			evalInto(countRows, &before)),
		step("add a link row",
			chromedp.Click(chromedp.CSS(`[data-testid="add-link"]`)),
			evalInto(countRows, &after)),
		step("fill in the link and save",
			chromedp.SetValue(chromedp.CSS(`[data-testid="settings-links"] .link-row:last-child .link-value`), "https://example.org"),
			chromedp.Click(chromedp.CSS(`[data-testid="save-links"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="flash-ok"]`))),
	); err != nil {
		t.Fatalf("browser run against %s: %v", settingsURL, err)
	}
	if after != before+1 {
		t.Fatalf("Add link: rows %d -> %d, want +1", before, after)
	}
	if links, err := srv.store.ListOrgLinks(srv.ctx, org.ID); err != nil || len(links) != 1 {
		t.Fatalf("links after save = %+v, %v", links, err)
	}
	watch.assertClean(t)
}
