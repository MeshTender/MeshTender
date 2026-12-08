//go:build browser

package e2e

import (
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2ERelays: on the new-relay form, choosing a private channel shows the
// warning and the preview follows the channel and the toggles; saving lists
// the relay without its webhook's token — all under the strict CSP.
func TestE2ERelays(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2erelays")
	org, err := srv.store.CreateOrg(srv.ctx, "Relay Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	ops, err := srv.store.CreateOrgChannel(srv.ctx, org.ID, store.OrgChannel{Name: "Ops", SecretSealed: []byte("sealed")})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	// choose picks a channel the way a person does: the value, then a change event.
	choose := func(value string) action {
		return chromedp.Evaluate[chromedp.Void](`(function () { var s = document.querySelector('[data-testid="relay-channel"]'); s.value = ` +
			strconv.Quote(value) + `; s.dispatchEvent(new Event("change")); })()`)
	}
	// shown reports whether the element matching css is laid out (not hidden).
	shown := func(css string, out *bool) action {
		return evalInto(`(function () { var e = document.querySelector(`+strconv.Quote(css)+`); return !!e && e.getClientRects().length > 0; })()`, out)
	}
	var warnPublic, warnOps, channelBefore, channelAfter, pathShown bool
	var preview, list string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the new-relay page",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug+"/settings/relays/new"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="relay-webhook"]`)),
			shown(`[data-testid="relay-private-warning"]`, &warnPublic),
			shown(`[data-relay-preview-channel]`, &channelBefore),
			shown(`[data-relay-preview-path]`, &pathShown)),
		step("choose the private channel and show its name",
			choose(strconv.FormatInt(ops, 10)),
			chromedp.Click(chromedp.CSS(`[data-testid="relay-show-channel"]`)),
			shown(`[data-testid="relay-private-warning"]`, &warnOps),
			shown(`[data-relay-preview-channel]`, &channelAfter),
			into(chromedp.Text(chromedp.CSS(`[data-testid="relay-preview"]`)), &preview)),
		step("save it",
			chromedp.SendKeys(chromedp.CSS(`[data-testid="relay-webhook"]`), "https://discord.com/api/webhooks/111122223333444455/made-up-token"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="relay-save"]`))),
			into(chromedp.Text(chromedp.CSS(`[data-testid="relay-list"]`)), &list)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}
	if warnPublic || !warnOps {
		t.Errorf("private warning shown for Public %v, for Ops %v; want only for Ops", warnPublic, warnOps)
	}
	if channelBefore || !channelAfter || !pathShown {
		t.Errorf("preview channel shown before %v, after %v, path %v; want hidden, then shown, path shown", channelBefore, channelAfter, pathShown)
	}
	if !strings.Contains(preview, "Ops:") || !strings.Contains(preview, "via:") {
		t.Errorf("preview = %q, want the Ops channel name and the path", preview)
	}
	if !strings.Contains(list, "Ops") || !strings.Contains(list, "ending in 4455") || strings.Contains(list, "made-up-token") {
		t.Errorf("relay list = %q, want Ops to the webhook ending in 4455, without its token", list)
	}
	watch.assertClean(t)
}
