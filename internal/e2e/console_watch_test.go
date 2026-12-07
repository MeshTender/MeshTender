//go:build browser

package e2e

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestE2EConsoleWatchRecordsCSPViolations proves the harness's CSP check can fail.
// Every browser test ends with watch.assertClean, which only means something if
// the watcher actually hears the browser's violation messages; a listener wired to
// the wrong events, or a domain left disabled, would pass every test while seeing
// nothing. So this causes a real violation and requires the watcher to record it.
func TestE2EConsoleWatchRecordsCSPViolations(t *testing.T) {
	srv := newE2EServer(t)
	_, cookie := srv.login(t, "e2econsolewatch")

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	// The same violation as TestCSPViolationIsReportedByARealBrowser: an image
	// from a host img-src doesn't allow, blocked before any request leaves the
	// browser. It resolves once the page's own securitypolicyviolation event fires.
	const violate = `new Promise((resolve) => {
	  document.addEventListener("securitypolicyviolation", (e) => {
	    if (e.blockedURI.includes("console-watch.invalid")) resolve(true);
	  });
	  const img = document.createElement("img");
	  img.src = "https://console-watch.invalid/pixel.png";
	  document.body.appendChild(img);
	})`

	var blocked bool
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open your nodes",
			chromedp.Navigate(srv.appURL+"/nodes"),
			chromedp.WaitVisible(chromedp.CSS(`body`))),
		step("violate the CSP",
			evalInto(violate, &blocked, chromedp.EvalAwaitPromise)),
	); err != nil {
		t.Fatalf("drive browser: %v", err)
	}
	if !blocked {
		t.Fatal("the browser never blocked the image, so there was nothing to hear")
	}

	// The console message travels separately from the page event that resolved
	// the promise, so give it the same bound a step gets.
	deadline := time.Now().Add(stepTimeout)
	for len(watch.violations()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the browser blocked an image under the CSP, but the console watcher " +
				"recorded no violation, so assertClean can't catch one either")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
