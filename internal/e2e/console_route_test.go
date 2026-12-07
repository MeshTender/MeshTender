//go:build browser

package e2e

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2EConsoleRoute covers the route in the connection Options: the org's
// default scope region is preselected in the region list, "Another region…"
// reveals a field to type one, only the chosen route's field shows, and the
// choice is remembered on the next visit.
func TestE2EConsoleRoute(t *testing.T) {
	srv := newE2EServer(t)
	owner, cookie := srv.login(t, "owner")
	rep := srv.newRepeater(t, owner.ID, "Hilltop")
	org, err := srv.store.CreateOrg(srv.ctx, "Scoped Org", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	region := store.RegionInput{Token: "wny", DisplayName: "Western NY", Layer: 1, AllowFlood: true, DefaultScope: true}
	if _, err := srv.store.CreateRegion(srv.ctx, org.ID, region); err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	visible := func(sel string, out *bool) action {
		return evalInto(`(function () { var e = document.querySelector('`+sel+`'); return !!e && e.offsetParent !== null; })()`, out)
	}
	var scopeChecked, scopeShown, typedHidden, typedShown, pathShown, pathChecked, pathShownAgain, scopeShownAgain bool
	var scope string
	url := srv.appURL + "/repeaters/" + rep.PublicID + "/configure"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the connection options for the KISS modem",
			chromedp.Navigate(url),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="transport"]`)),
			chooseTransport("air"),
			chromedp.Click(chromedp.CSS(`[data-testid="conn-options"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="route"]`))),
		step("see the default scope preselected",
			evalInto(`document.querySelector('[data-testid="route-scope"]').checked`, &scopeChecked),
			into(chromedp.Value(chromedp.CSS(`#scope-region`)), &scope),
			visible(`#scope-region`, &scopeShown),
			visible(`#path`, &pathShown),
			evalInto(`document.getElementById("scope").hidden`, &typedHidden)),
		step("choose another region",
			chromedp.SetValue(chromedp.CSS(`#scope-region`), ""),
			chromedp.Evaluate[chromedp.Void](`document.getElementById("scope-region").dispatchEvent(new Event("change"))`),
			visible(`#scope`, &typedShown)),
		step("choose direct through repeaters",
			chromedp.Click(chromedp.CSS(`[data-testid="route-path"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#path`)),
			visible(`#scope-region`, &scopeShownAgain)),
		step("come back and find it remembered",
			chromedp.Navigate(url),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="transport"]`)),
			chromedp.Click(chromedp.CSS(`[data-testid="conn-options"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="route"]`)),
			evalInto(`document.querySelector('[data-testid="route-path"]').checked`, &pathChecked),
			visible(`#path`, &pathShownAgain)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	if !scopeChecked || scope != "wny" || !scopeShown || pathShown || !typedHidden {
		t.Errorf("default: scope checked %v, region %q, list shown %v; path shown %v; typed field hidden %v", scopeChecked, scope, scopeShown, pathShown, typedHidden)
	}
	if !typedShown {
		t.Error("choosing another region didn't show a field to type it")
	}
	if scopeShownAgain {
		t.Error("the region field still shows after choosing direct")
	}
	if !pathChecked || !pathShownAgain {
		t.Errorf("after reload: path checked %v, shown %v", pathChecked, pathShownAgain)
	}
	watch.assertClean(t)
}

// TestE2EConsoleRegionIsntRememberedHalfTyped is the regression test for a
// region remembered as it was typed: typing "n" into the "Another region…"
// field and moving on saved "n", which then filled the field on every later
// visit. A region is only remembered when a session starts with it.
func TestE2EConsoleRegionIsntRememberedHalfTyped(t *testing.T) {
	srv := newE2EServer(t)
	owner, cookie := srv.login(t, "owner")
	rep := srv.newRepeater(t, owner.ID, "Hilltop")
	org, err := srv.store.CreateOrg(srv.ctx, "Scoped Org", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	region := store.RegionInput{Token: "wny", DisplayName: "Western NY", Layer: 1, AllowFlood: true, DefaultScope: true}
	if _, err := srv.store.CreateRegion(srv.ctx, org.ID, region); err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	chooseRegion := func(v string) action {
		return chromedp.Steps(
			chromedp.SetValue(chromedp.CSS(`#scope-region`), v),
			chromedp.Evaluate[chromedp.Void](`document.getElementById("scope-region").dispatchEvent(new Event("change"))`),
		)
	}
	openOptions := chromedp.Steps(
		chromedp.WaitVisible(chromedp.CSS(`[data-testid="transport"]`)),
		chooseTransport("air"),
		chromedp.Click(chromedp.CSS(`[data-testid="conn-options"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#scope-region`)),
	)
	var listed, typed string
	url := srv.appURL + "/repeaters/" + rep.PublicID + "/configure"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("start typing another region, then leave",
			chromedp.Navigate(url),
			openOptions,
			chooseRegion(""),
			chromedp.SendKeys(chromedp.CSS(`#scope`), "n"),
			chromedp.Evaluate[chromedp.Void](`document.getElementById("scope").dispatchEvent(new Event("change"))`)),
		step("come back and choose another region",
			chromedp.Navigate(url),
			openOptions,
			into(chromedp.Value(chromedp.CSS(`#scope-region`)), &listed),
			chooseRegion(""),
			into(chromedp.Value(chromedp.CSS(`#scope`)), &typed)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	if listed != "wny" {
		t.Errorf("region list = %q, want the default wny", listed)
	}
	if typed != "" {
		t.Errorf("another-region field = %q, want it empty", typed)
	}
	watch.assertClean(t)
}
