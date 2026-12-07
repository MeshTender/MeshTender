//go:build browser

package e2e

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/observe"
	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2EConsoleThroughObserver picks an observer from the Configure tab's
// "Send with" list. Connecting needs no serial port (the headless browser has
// none, so the KISS modem can't connect), and the server's answer reaches the
// log under the CSP. The org's broker is on loopback, which the relay's
// address guard refuses, so the answer is that refusal.
func TestE2EConsoleThroughObserver(t *testing.T) {
	srv := newE2EServer(t)
	owner, cookie := srv.login(t, "owner")
	rep := srv.newRepeater(t, owner.ID, "Hilltop")
	observer, err := meshcore.GenerateLocalIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	org, err := srv.store.CreateOrg(srv.ctx, "Relay Org", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.CreateOrgObserver(srv.ctx, org.ID, "Roof", observer.String(), owner.ID); err != nil {
		t.Fatal(err)
	}
	status := &observe.Status{FirmwareVersion: "v1.18.0.4313-meshtender-6626f0c8"}
	if err := srv.store.ReportObserver(srv.ctx, org.ID, observer.String(), "BUF", time.Now(), status); err != nil {
		t.Fatal(err)
	}
	// The org recommends a default scope, so the region list preselects it and
	// the session floods in it.
	region := store.RegionInput{Token: "wny", DisplayName: "Western NY", Layer: 1, AllowFlood: true, DefaultScope: true}
	if _, err := srv.store.CreateRegion(srv.ctx, org.ID, region); err != nil {
		t.Fatal(err)
	}
	broker := store.OrgBroker{OrgID: org.ID, URL: "ws://127.0.0.1:1/mqtt", TopicPrefix: "meshcore", Enabled: true}
	if err := srv.store.UpsertOrgBroker(srv.ctx, broker, nil, false, owner.ID); err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var option, button, refusal, logText string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the Configure tab",
			chromedp.Navigate(srv.appURL+"/repeaters/"+rep.PublicID+"/configure"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="transport"]`))),
		step("choose the observer",
			into(chromedp.TextContent(chromedp.CSS(`[data-testid="transport"] optgroup option`)), &option),
			chooseTransport("observer:"+observer.String()),
			into(chromedp.Text(chromedp.CSS(`#connect-label`)), &button)),
		step("connect without a serial port",
			chromedp.WaitEnabled(chromedp.CSS(`[data-testid="connect"]`)),
			chromedp.Click(chromedp.CSS(`[data-testid="connect"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#log li.ev-error`)),
			into(chromedp.Text(chromedp.CSS(`#log li.ev-error`)), &refusal),
			into(chromedp.Text(chromedp.CSS(`#log`)), &logText)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	if want := "Roof (Relay Org)"; strings.TrimSpace(option) != want {
		t.Errorf("observer option = %q, want %q", option, want)
	}
	if button != "Connect observer" {
		t.Errorf("button = %q, want Connect observer", button)
	}
	if !strings.HasPrefix(refusal, "Couldn't reach the observer") {
		t.Errorf("log error = %q, want the relay's dial refusal", refusal)
	}
	if !strings.Contains(logText, "Flooding in the region #wny.") {
		t.Errorf("log = %q, want the session flooding in the default scope region", logText)
	}

	// A region typed in and used for a session is remembered for next time.
	var listed, typed string
	if err := chromedp.Do(bctx,
		step("connect in a region that isn't on the list",
			chromedp.Navigate(srv.appURL+"/repeaters/"+rep.PublicID+"/configure"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="transport"]`)),
			chooseTransport("observer:"+observer.String()),
			chromedp.Click(chromedp.CSS(`[data-testid="conn-options"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#scope-region`)),
			chromedp.SetValue(chromedp.CSS(`#scope-region`), ""),
			chromedp.Evaluate[chromedp.Void](`document.getElementById("scope-region").dispatchEvent(new Event("change"))`),
			chromedp.SendKeys(chromedp.CSS(`#scope`), "buf"),
			chromedp.Click(chromedp.CSS(`[data-testid="connect"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#log li.ev-error`))),
		step("come back to it remembered",
			chromedp.Navigate(srv.appURL+"/repeaters/"+rep.PublicID+"/configure"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="transport"]`)),
			into(chromedp.Value(chromedp.CSS(`#scope-region`)), &listed),
			into(chromedp.Value(chromedp.CSS(`#scope`)), &typed)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	if listed != "" || typed != "buf" {
		t.Errorf("after a session in #buf: list %q, typed %q; want another region, buf", listed, typed)
	}
	watch.assertClean(t)
}
