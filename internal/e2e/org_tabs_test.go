//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestE2EOrgNavigation walks the org tabs as an admin under the strict CSP:
// Check-ins shows Nets and member activity on one page, and Settings switches between its
// sections, each keeping its top-level tab active. Home links to the
// recommended configuration once there is some, which opens outside Settings
// for a plain member.
func TestE2EOrgNavigation(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2eorgtabs")
	// CreateOrg makes the creator an admin member, so Settings shows.
	org, err := srv.store.CreateOrg(srv.ctx, "Tabs Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	activeTab := `document.querySelector('[data-testid="org-tabs"] .nav-link.active').dataset.testid`
	var afterActivity, afterObservers, publicHref string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the org's home",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="org-public-page"]`)),
			attributeInto(chromedp.CSS(`[data-testid="org-public-page"]`), "href", &publicHref)),
		step("open Check-ins",
			chromedp.Click(chromedp.CSS(`[data-testid="org-tab-checkins"]`)),
			// Nets and member activity share the Check-ins page.
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="checkins-nets"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="checkins-activity"]`)),
			evalInto(activeTab, &afterActivity)),
		step("open Settings",
			chromedp.Click(chromedp.CSS(`[data-testid="org-tab-settings"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="settings-profile"]`))),
		step("open Settings › MQTT",
			chromedp.Click(chromedp.CSS(`[data-testid="org-settings-mqtt"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="broker-card"]`)),
			evalInto(activeTab, &afterObservers)),
	); err != nil {
		t.Fatalf("navigate org tabs: %v", err)
	}
	if afterActivity != "org-tab-checkins" || afterObservers != "org-tab-settings" {
		t.Errorf("active tab: activity %q, observers %q", afterActivity, afterObservers)
	}
	if !strings.HasSuffix(publicHref, "/orgs/"+org.Slug) || !strings.HasPrefix(publicHref, srv.rootURL) {
		t.Errorf("public page link = %q, want the root host's org page", publicHref)
	}

	// A plain member reaches the recommended configuration through the Guide
	// tab's Repeater setup: the Guide tab is active and there's no Settings.
	if _, err := srv.store.CreateProfile(srv.ctx, org.ID, "Std", nil); err != nil {
		t.Fatal(err)
	}
	member, memberCookie := srv.login(t, "e2eorgtabsmember")
	if err := srv.store.AddOrgMember(srv.ctx, org.ID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}
	var memberTab string
	var settingsShown bool
	if err := chromedp.Do(bctx,
		setSessionCookie(memberCookie),
		step("open the org's Guide as a member",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug),
			chromedp.Click(chromedp.CSS(`[data-testid="org-tab-guide"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="org-guide-repeaters"]`))),
		step("open the recommended configuration",
			chromedp.Click(chromedp.CSS(`[data-testid="org-guide-repeaters"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="org-guide-repeaters"][aria-current="page"]`)),
			evalInto(activeTab, &memberTab),
			evalInto(`!!document.querySelector('[data-testid="org-tab-settings"]')`, &settingsShown)),
	); err != nil {
		t.Fatalf("member to recommended configuration: %v", err)
	}
	if memberTab != "org-tab-guide" || settingsShown {
		t.Errorf("member on recommended config: active %q, Settings shown %v", memberTab, settingsShown)
	}
	watch.assertClean(t)
}
