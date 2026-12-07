//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestE2ENodesFilter drives the client-side filtering on the Nodes list in a
// real browser: search, and each Show choice (companions, repeaters,
// observers, and repeaters shared with me, which are a subset of repeaters). The filter
// controls stay the same whichever is chosen, a link can open the list already
// filtered with ?show=, and listfilter.js runs clean under the strict CSP.
func TestE2ENodesFilter(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "nodesfilter")
	other, err := srv.store.CreateUser(srv.ctx, "nodesowner", "")
	if err != nil {
		t.Fatalf("create other user: %v", err)
	}
	if _, err := srv.store.CreateCompanion(srv.ctx, user.ID, "Pocket T1", strings.Repeat("ab", 32)); err != nil {
		t.Fatalf("create companion: %v", err)
	}
	srv.newRepeater(t, user.ID, "Alpha")
	srv.newRepeater(t, user.ID, "Delta")
	gamma := srv.newRepeater(t, other.ID, "Gamma")
	if _, err := srv.store.AddShare(srv.ctx, gamma.ID, user.ID); err != nil {
		t.Fatalf("share gamma to me: %v", err)
	}
	if _, err := srv.store.CreateUserObserver(srv.ctx, user.ID, strings.Repeat("cd", 32)); err != nil {
		t.Fatalf("add observer: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	const visible = `document.querySelectorAll('[data-filter-item]:not([hidden])').length`
	const controls = `document.querySelectorAll('[role="search"] input, [role="search"] select').length`
	show := func(v string) string {
		return `(function(){var s=document.getElementById('node-search');s.value='';` +
			`var k=document.getElementById('node-show');k.value='` + v + `';k.dispatchEvent(new Event('change'));})()`
	}
	type result struct{ rows, controls int }
	var all, searched, companions, repeaters, observers, shared, back, linked result
	read := func(r *result) action {
		return chromedp.Steps(evalInto(visible, &r.rows), evalInto(controls, &r.controls))
	}
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open your nodes",
			chromedp.Navigate(srv.appURL+"/nodes"),
			chromedp.WaitVisible(chromedp.ID(`#node-show`)),
			read(&all)),
		step("search", chromedp.Evaluate[chromedp.Void](`(function(){var s=document.getElementById('node-search');s.value='alpha';s.dispatchEvent(new Event('input'));})()`), read(&searched)),
		step("show companions", chromedp.Evaluate[chromedp.Void](show("companion")), read(&companions)),
		step("show repeaters", chromedp.Evaluate[chromedp.Void](show("repeater")), read(&repeaters)),
		step("show observers", chromedp.Evaluate[chromedp.Void](show("observer")), read(&observers)),
		step("show shared with me", chromedp.Evaluate[chromedp.Void](show("shared")), read(&shared)),
		step("show all", chromedp.Evaluate[chromedp.Void](show("")), read(&back)),
		step("open a link to shared with me",
			chromedp.Navigate(srv.appURL+"/nodes?show=shared"),
			chromedp.WaitVisible(chromedp.ID(`#node-show`)),
			read(&linked)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	watch.assertClean(t)

	for _, c := range []struct {
		name string
		got  result
		rows int
	}{
		{"all", all, 5}, {"search alpha", searched, 1}, {"companions", companions, 1},
		{"repeaters", repeaters, 3}, {"observers", observers, 1}, {"shared with me", shared, 1}, {"back to all", back, 5},
		{"?show=shared", linked, 1},
	} {
		if c.got.rows != c.rows {
			t.Errorf("%s: %d rows visible, want %d", c.name, c.got.rows, c.rows)
		}
		if c.got.controls != 2 {
			t.Errorf("%s: %d filter controls, want the same 2 (search and Show) every time", c.name, c.got.controls)
		}
	}
}
