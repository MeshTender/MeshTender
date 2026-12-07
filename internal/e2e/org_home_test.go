//go:build browser

package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2EOrgHomeLiveNetBanner: while a net is in session, the org's Home shows
// a banner whose "Open roster" goes to the session's roster; and a member with
// no companion is nudged to the Guide's Get on the air — all under the strict
// CSP.
func TestE2EOrgHomeLiveNetBanner(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2ehomelive")
	org, err := srv.store.CreateOrg(srv.ctx, "Home Live Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	now := time.Now()
	start := now.Add(-10 * time.Minute).UTC()
	if _, err := srv.store.CreateNet(srv.ctx, org.ID, store.NetInput{Name: "Banner Net", Weekday: start.Weekday(),
		StartMinute: start.Hour()*60 + start.Minute(), DurationMinutes: 60, Timezone: "UTC", Active: true}, user.ID, now); err != nil {
		t.Fatalf("create net: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var banner string
	homeURL := srv.appURL + "/orgs/" + org.Slug
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the org's Home",
			chromedp.Navigate(homeURL),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="home-live-net"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="home-live-net"]`)), &banner)),
		step("open the live net's roster",
			chromedp.Click(chromedp.CSS(`[data-testid="home-live-roster"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="roster-card"]`))),
		step("follow the companion nudge to the Guide",
			chromedp.Navigate(homeURL),
			chromedp.Click(chromedp.CSS(`[data-testid="home-companion-nudge-link"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="guide-radio"]`))),
	); err != nil {
		t.Fatalf("browser run against %s: %v", homeURL, err)
	}
	if !strings.Contains(banner, "Banner Net") || !strings.Contains(banner, "0 checked in") {
		t.Fatalf("banner = %q", banner)
	}
	watch.assertClean(t)
}
