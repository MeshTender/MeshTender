//go:build browser

package e2e

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/config"
	"github.com/MeshTender/MeshTender/internal/observe/observetest"
	"github.com/MeshTender/MeshTender/internal/store"
)

// TestE2ECompanionRegistrationAndOrgPages registers a companion through the real
// form, simulates the advert the ingester would record, and walks the companion,
// activity and observers pages: the new forms, the timestamp localization and
// the data-confirm delete all have to work under the strict CSP.
func TestE2ECompanionRegistrationAndOrgPages(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2ecompanion")
	org, err := srv.store.CreateOrg(srv.ctx, "Checkin Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	rep := srv.newRepeater(t, user.ID, "Hilltop")
	key := observetest.NewIdentity(t).String()

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var pending bool
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the register form",
			chromedp.Navigate(srv.appURL+"/nodes"),
			chromedp.Click(chromedp.CSS(`[data-testid="node-new"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="node-new-companion"]`)),
			chromedp.Click(chromedp.CSS(`[data-testid="node-new-companion"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#companion-name`))),
		step("register the companion",
			chromedp.SendKeys(chromedp.CSS(`#companion-name`), "My T1"),
			chromedp.SendKeys(chromedp.CSS(`#companion-key`), key),
			chromedp.Submit(chromedp.CSS(`#companion-name`)),
			waitForLocation(srv.appURL+"/companions/"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="companion-pending"]`)),
			evalInto(`!!document.querySelector('[data-testid="companion-pending"]')`, &pending)),
	); err != nil {
		t.Fatalf("register companion: %v", err)
	}
	if !pending {
		t.Fatal("no confirmation instructions after registering")
	}

	// What the ingester records when an observer hears the flood advert.
	list, err := srv.store.ListCompanionsForUser(srv.ctx, user.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("companions = %v, %v", list, err)
	}
	hash, _ := hex.DecodeString(rep.PublicKeyHex[:6])
	now := time.Now().Add(time.Second)
	if _, err := srv.store.RecordAdvertHeard(srv.ctx, store.AdvertHeard{
		CompanionID: list[0].ID, ObserverPublicKeyHex: strings.Repeat("ab", 32), ReceivedAt: now,
		AdvertTS: uint32(now.Unix()), Relays: [][]byte{hash}, //nolint:gosec // test clock
	}); err != nil {
		t.Fatal(err)
	}

	var companionText, activityText, observersText string
	if err := chromedp.Do(bctx,
		step("see the check-in on the companion page",
			chromedp.Reload(),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="checkins"]`)),
			into(chromedp.Text(chromedp.CSS(`#main-content`)), &companionText)),
		step("see it in the org's check-ins",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug+"/activity"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="activity"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="activity"]`)), &activityText)),
		// The broker lives under Settings.
		step("open the org's Settings",
			chromedp.Click(chromedp.CSS(`[data-testid="org-tab-settings"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="org-settings-nav"]`))),
		step("open Settings › MQTT",
			chromedp.Click(chromedp.CSS(`[data-testid="org-settings-mqtt"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="broker-card"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="broker-card"]`)), &observersText)),
	); err != nil {
		t.Fatalf("browse check-in pages: %v", err)
	}
	// Counts, never the repeaters that carried it.
	if strings.Contains(companionText, "Waiting for an advert") || !strings.Contains(companionText, "1 repeater") ||
		strings.Contains(companionText, "Hilltop") {
		t.Errorf("companion page after the advert: %q", companionText)
	}
	if !strings.Contains(activityText, "My T1") || strings.Contains(activityText, "Hilltop") {
		t.Errorf("activity: %q", activityText)
	}
	if !strings.Contains(observersText, "No broker configured") {
		t.Errorf("broker card: %q", observersText)
	}

	// Remove it through the data-confirm form. It lands back on the Nodes list,
	// which still holds the user's repeater.
	acceptDialogs(t, bctx)
	var nodesText string
	if err := chromedp.Do(bctx,
		step("open the companion",
			chromedp.Navigate(srv.appURL+"/companions/"+list[0].PublicID)),
		step("delete it",
			chromedp.Click(chromedp.CSS(`form[action$="/delete"] button`)),
			waitForLocation(srv.appURL+"/nodes"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="node-list"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="node-list"]`)), &nodesText)),
	); err != nil {
		t.Fatalf("delete companion: %v", err)
	}
	if strings.Contains(nodesText, "My T1") || !strings.Contains(nodesText, "Hilltop") {
		t.Errorf("nodes after deleting the companion: %q", nodesText)
	}
	if left, _ := srv.store.ListCompanionsForUser(srv.ctx, user.ID); len(left) != 0 {
		t.Error("companion not deleted")
	}
	watch.assertClean(t)
}

// TestE2ENetScheduleAndRoster creates a net through the real form (the
// time-zone picker runs in its required mode, so a zone must be preselected
// and there's no auto-detect option), then opens a live session's roster.
func TestE2ENetScheduleAndRoster(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2enets")
	org, err := srv.store.CreateOrg(srv.ctx, "Net Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var zone string
	var hasAuto bool
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the new-net form",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug+"/settings/nets/new"),
			// Options in a closed select never count as visible; wait for the
			// picker to have rebuilt the list instead.
			chromedp.Poll[chromedp.Void](`document.querySelector("#net-timezone optgroup") !== null`),
			evalInto(`document.getElementById("net-timezone").value`, &zone),
			evalInto(`!!document.querySelector('#net-timezone option[value=""]')`, &hasAuto)),
		step("create the net",
			chromedp.SendKeys(chromedp.CSS(`#net-name`), "Sunday Net"),
			chromedp.Submit(chromedp.CSS(`#net-name`)),
			// A new net lands on its settings page.
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="net-schedule-form"]`))),
	); err != nil {
		t.Fatalf("create net: %v", err)
	}
	if zone == "" || hasAuto {
		t.Errorf("time-zone picker: value %q, auto-detect option present %v", zone, hasAuto)
	}

	// A net whose window is open now, with one companion heard in it.
	now := time.Now().UTC()
	in := store.NetInput{Name: "Live Net", Weekday: now.Weekday(), StartMinute: max(0, now.Hour()*60+now.Minute()-10),
		DurationMinutes: 120, Timezone: "UTC", Active: true}
	net, err := srv.store.CreateNet(srv.ctx, org.ID, in, user.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := srv.store.NextNetSession(srv.ctx, net.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := srv.store.CreateCompanion(srv.ctx, user.ID, "Live T1", observetest.NewIdentity(t).String())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Second)
	if _, err := srv.store.RecordAdvertHeard(srv.ctx, store.AdvertHeard{CompanionID: c.ID,
		ObserverPublicKeyHex: strings.Repeat("ab", 32), ReceivedAt: at, AdvertTS: uint32(at.Unix()), //nolint:gosec // test clock
		ZeroHop: true}); err != nil {
		t.Fatal(err)
	}

	var roster string
	if err := chromedp.Do(bctx,
		step("open the live session's roster",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/nets/%d/sessions/%d", srv.appURL, org.Slug, net.ID, sess.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="roster"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="roster"]`)), &roster)),
	); err != nil {
		t.Fatalf("roster: %v", err)
	}
	if !strings.Contains(roster, "Live T1") || !strings.Contains(roster, "Zero-hop") {
		t.Errorf("roster: %q", roster)
	}
	watch.assertClean(t)
}

// TestE2ENetControlAcknowledgesAndRosterRefreshes: on a manual-acknowledgement
// net, net control clicks Acknowledge, and the in-progress roster picks up a
// check-in that arrives while the page is open (htmx polling, under the CSP).
func TestE2ENetControlAcknowledgesAndRosterRefreshes(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2enetcontrol")
	org, err := srv.store.CreateOrg(srv.ctx, "Ack Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	now := time.Now().UTC()
	net, err := srv.store.CreateNet(srv.ctx, org.ID, store.NetInput{Name: "Ack Net", Weekday: now.Weekday(),
		StartMinute: max(0, now.Hour()*60+now.Minute()-10), DurationMinutes: 120, Timezone: "UTC", Active: true, ManualAck: true}, user.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := srv.store.NextNetSession(srv.ctx, net.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	checkIn := func(owner int64, name string) {
		c, err := srv.store.CreateCompanion(srv.ctx, owner, name, observetest.NewIdentity(t).String())
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(time.Second)
		if _, err := srv.store.RecordAdvertHeard(srv.ctx, store.AdvertHeard{CompanionID: c.ID,
			ObserverPublicKeyHex: strings.Repeat("ab", 32), ReceivedAt: at, AdvertTS: uint32(at.Unix())}); err != nil { //nolint:gosec // test clock
			t.Fatal(err)
		}
	}
	checkIn(user.ID, "NC T1")

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the session",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/nets/%d/sessions/%d", srv.appURL, org.Slug, net.ID, sess.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="acknowledge"]`))),
		step("acknowledge the check-in",
			chromedp.Click(chromedp.CSS(`[data-testid="acknowledge"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="acked"]`))),
	); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}

	// Another member checks in while the page sits open.
	late, err := srv.store.CreateUser(srv.ctx, "e2elatecomer", "Late Comer")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.AddOrgMember(srv.ctx, org.ID, late.ID, "member"); err != nil {
		t.Fatal(err)
	}
	checkIn(late.ID, "Late T1")
	if err := chromedp.Do(bctx,
		// Slow on purpose: an in-progress roster refreshes every 10s (htmx
		// polling), so this can take up to two of those.
		stepWithin("see the roster pick up the late check-in", 25*time.Second,
			chromedp.Poll[chromedp.Void](`document.querySelector('[data-testid="roster"]').innerText.includes("Late Comer")`)),
	); err != nil {
		t.Fatalf("roster didn't refresh with the new check-in: %v", err)
	}
	watch.assertClean(t)
}

// TestE2ENetControlAddsCheckIn: net control finds a member who wasn't heard
// with the "Add a check-in" search (htmx, under the CSP), sees their status, and
// adds them; the session log shows the hand-added check-in.
func TestE2ENetControlAddsCheckIn(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2enetadd")
	org, err := srv.store.CreateOrg(srv.ctx, "Add Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	radioless, err := srv.store.CreateUser(srv.ctx, "e2eradioless", "Radioless Rita")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.AddOrgMember(srv.ctx, org.ID, radioless.ID, "member"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	net, err := srv.store.CreateNet(srv.ctx, org.ID, store.NetInput{Name: "Add Net", Weekday: now.Weekday(),
		StartMinute: max(0, now.Hour()*60+now.Minute()-10), DurationMinutes: 120, Timezone: "UTC", Active: true}, user.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := srv.store.NextNetSession(srv.ctx, net.ID, now)
	if err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	var status, added string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the session",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/nets/%d/sessions/%d", srv.appURL, org.Slug, net.ID, sess.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="add-search"]`))),
		step("search for the member",
			chromedp.SendKeys(chromedp.CSS(`[data-testid="add-search"]`), "rita"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="add-member"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="add-status"]`)), &status)),
		step("add their check-in by hand",
			chromedp.SetValue(chromedp.CSS(`#add-note`), "on the phone"),
			chromedp.Click(chromedp.CSS(`[data-testid="add-member"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="added-by-hand"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="roster"]`)), &added)),
	); err != nil {
		t.Fatalf("add a check-in: %v", err)
	}
	if !strings.Contains(status, "no companion") {
		t.Errorf("search status = %q", status)
	}
	if !strings.Contains(added, "Radioless Rita") || !strings.Contains(added, "on the phone") {
		t.Errorf("session log = %q", added)
	}
	watch.assertClean(t)
}

// TestE2ENetAirSettings: an admin saves a net's on-air settings through the
// real form in Settings › Nets — choosing Hashtag reveals only the hashtag
// field — and the net's page summarizes them.
func TestE2ENetAirSettings(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2enetair")
	org, err := srv.store.CreateOrg(srv.ctx, "Air Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	net, err := srv.store.CreateNet(srv.ctx, org.ID, store.NetInput{Name: "Air Net", Weekday: time.Sunday, StartMinute: 19 * 60,
		DurationMinutes: 60, Timezone: "UTC", Active: true}, user.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.CreateRegion(srv.ctx, org.ID, store.RegionInput{Token: "us-ny", DisplayName: "New York", AllowFlood: true}); err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	const hidden = `document.querySelector('[data-air-field="%s"]').classList.contains("d-none")`
	var hashtagHiddenBefore, hashtagHiddenAfter, privateHiddenAfter bool
	var summary, page string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the net's settings",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/settings/nets/%d", srv.appURL, org.Slug, net.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="net-air-save"]`)),
			evalInto(fmt.Sprintf(hidden, "hashtag"), &hashtagHiddenBefore)),
		step("choose a hashtag channel",
			chromedp.Click(chromedp.CSS(`[data-testid="air-kind-hashtag"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#air-hashtag`)),
			evalInto(fmt.Sprintf(hidden, "hashtag"), &hashtagHiddenAfter),
			evalInto(fmt.Sprintf(hidden, "private"), &privateHiddenAfter)),
		step("save the on-air settings",
			chromedp.SetValue(chromedp.CSS(`#air-hashtag`), "wnynet"),
			chromedp.Evaluate[chromedp.Void](`(() => { const s = document.getElementById("air-scope"); s.value = s.options[1].value; })()`),
			chromedp.SetValue(chromedp.CSS(`#air-sender`), "Net Control"),
			chromedp.Click(chromedp.CSS(`[data-testid="net-air-save"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="flash-ok"]`))),
		step("see them summarized on the net's page",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/nets/%d", srv.appURL, org.Slug, net.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="net-air-summary"]`)),
			into(chromedp.Text(chromedp.CSS(`[data-testid="net-air-summary"]`)), &summary),
			into(chromedp.Text(chromedp.CSS(`.page-body`)), &page)),
	); err != nil {
		t.Fatalf("save on-air settings: %v", err)
	}
	if !hashtagHiddenBefore || hashtagHiddenAfter || !privateHiddenAfter {
		t.Errorf("channel fields: hashtag hidden %v → %v, private hidden after %v", hashtagHiddenBefore, hashtagHiddenAfter, privateHiddenAfter)
	}
	for _, want := range []string{"#wnynet", "us-ny"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q: %q", want, summary)
		}
	}
	if !strings.Contains(page, "news:") {
		t.Error("the net page doesn't say how to add to the session log")
	}
	if a, err := srv.store.GetNetAir(srv.ctx, org.ID, net.ID); err != nil || a.OnAirName != "Net Control" {
		t.Errorf("on-air settings = %+v, %v", a, err)
	}
	watch.assertClean(t)
}

// TestE2ENetModemPanel: on a live session net control gets the modem panel
// (its scripts load under the CSP; the serial connect itself needs hardware),
// and the roster shows who was acknowledged on the air and the channel log.
func TestE2ENetModemPanel(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2enetmodem")
	org, err := srv.store.CreateOrg(srv.ctx, "Modem Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	if err := srv.store.SetOrgRadio(srv.ctx, org.ID, &config.RadioDefaults{FreqHz: 910_525_000, BwHz: 62_500, SF: 7, CR: 5}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	net, err := srv.store.CreateNet(srv.ctx, org.ID, store.NetInput{Name: "Modem Net", Weekday: now.Weekday(),
		StartMinute: max(0, now.Hour()*60+now.Minute()-10), DurationMinutes: 120, Timezone: "UTC", Active: true}, user.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := srv.store.NextNetSession(srv.ctx, net.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := srv.store.CreateCompanion(srv.ctx, user.ID, "Air T1", observetest.NewIdentity(t).String())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Second)
	if _, err := srv.store.RecordAdvertHeard(srv.ctx, store.AdvertHeard{CompanionID: c.ID,
		ObserverPublicKeyHex: strings.Repeat("ab", 32), ReceivedAt: at, AdvertTS: uint32(at.Unix())}); err != nil { //nolint:gosec // test clock
		t.Fatal(err)
	}
	if err := srv.store.MarkAired(srv.ctx, sess.ID, []int64{user.ID}, at); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.AddNetSessionMessage(srv.ctx, sess.ID, []byte("p"), "Bob", "road closed", at); err != nil {
		t.Fatal(err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	var connectShown bool
	var roster, channelLog string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the live session",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/nets/%d/sessions/%d", srv.appURL, org.Slug, net.ID, sess.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="net-modem"]`))),
		step("read the modem panel, roster and channel log",
			evalInto(`!!document.querySelector('[data-testid="nc-connect"]') && typeof window.MeshBridge === "object"`, &connectShown),
			into(chromedp.Text(chromedp.CSS(`[data-testid="roster"]`)), &roster),
			into(chromedp.Text(chromedp.CSS(`[data-testid="channel-log"]`)), &channelLog)),
	); err != nil {
		t.Fatalf("modem panel: %v", err)
	}
	if !connectShown {
		t.Error("connect button or MeshBridge missing")
	}
	if !strings.Contains(roster, "copied on air") {
		t.Errorf("roster: %q", roster)
	}
	if !strings.Contains(channelLog, "Bob") || !strings.Contains(channelLog, "road closed") || strings.Contains(channelLog, "unverified") {
		t.Errorf("channel log: %q", channelLog)
	}
	watch.assertClean(t)
}

// TestE2ENetSessionActionsKeepThePage: net control's modem is connected through
// the live session page, so nothing net control does there may load a new page
// — that ends the modem session (it did: Acknowledge dropped the modem before
// the "Copied" went out). The log filter, Acknowledge, Undo and Add a check-in
// each swap the live part in place; a marker set on window survives them all.
func TestE2ENetSessionActionsKeepThePage(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2enetkeep")
	org, err := srv.store.CreateOrg(srv.ctx, "Keep Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	if err := srv.store.SetOrgRadio(srv.ctx, org.ID, &config.RadioDefaults{FreqHz: 910_525_000, BwHz: 62_500, SF: 7, CR: 5}); err != nil {
		t.Fatal(err)
	}
	radioless, err := srv.store.CreateUser(srv.ctx, "e2ekeeprita", "Radioless Rita")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.AddOrgMember(srv.ctx, org.ID, radioless.ID, "member"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	net, err := srv.store.CreateNet(srv.ctx, org.ID, store.NetInput{Name: "Keep Net", Weekday: now.Weekday(),
		StartMinute: max(0, now.Hour()*60+now.Minute()-10), DurationMinutes: 120, Timezone: "UTC", Active: true, ManualAck: true}, user.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := srv.store.NextNetSession(srv.ctx, net.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := srv.store.CreateCompanion(srv.ctx, user.ID, "Keep T1", observetest.NewIdentity(t).String())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Second)
	if _, err := srv.store.RecordAdvertHeard(srv.ctx, store.AdvertHeard{CompanionID: c.ID,
		ObserverPublicKeyHex: strings.Repeat("ab", 32), ReceivedAt: at, AdvertTS: uint32(at.Unix())}); err != nil { //nolint:gosec // test clock
		t.Fatal(err)
	}

	const samePage = `window.__samePage === true`
	stillSamePage := func(after string) action {
		return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			same, err := chromedp.Evaluate[bool](samePage)(ctx, t)
			if err != nil {
				return err
			}
			if !same {
				return fmt.Errorf("the page reloaded after %s, which drops the modem", after)
			}
			return nil
		})
	}
	// htmx wires up swapped-in content as it settles, a moment after the swap;
	// a click before that would be an ordinary form post. Too quick for a
	// person, not for a test, so each action waits for the settle.
	settled := chromedp.Steps(
		chromedp.Poll[chromedp.Void](`window.__settled === true`),
		chromedp.Evaluate[chromedp.Void](`window.__settled = false`),
	)
	// htmx starts a form's request while handling its submit event, so a submit
	// from a key press has already counted by the time the key press returns.
	noAddPost := chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		posts, err := chromedp.Evaluate[int](`window.__addPosts`)(ctx, t)
		if err != nil {
			return err
		}
		if posts != 0 {
			return fmt.Errorf("pressing Enter in the member search submitted the form %d time(s)", posts)
		}
		return nil
	})
	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	var search, location string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the live session",
			chromedp.Navigate(fmt.Sprintf("%s/orgs/%s/nets/%d/sessions/%d", srv.appURL, org.Slug, net.ID, sess.ID)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="net-modem"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="acknowledge"]`)),
			chromedp.Evaluate[chromedp.Void](`window.__samePage = true;
				document.body.addEventListener("htmx:afterSettle", () => { window.__settled = true; })`)),
		step("show only check-ins",
			chromedp.Click(chromedp.CSS(`[data-testid="log-filter-checkins"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="log-filter-checkins"].active`)),
			stillSamePage("filtering the log"),
			settled),
		step("acknowledge the check-in",
			chromedp.Click(chromedp.CSS(`[data-testid="acknowledge"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="acked"]`)),
			stillSamePage("acknowledging"),
			settled,
			evalInto(`location.search`, &location)),
		step("undo the acknowledgement",
			chromedp.Click(chromedp.CSS(`[data-testid="log-actions"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="undo"]`)),
			chromedp.Click(chromedp.CSS(`[data-testid="undo"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="acknowledge"]`)),
			stillSamePage("undoing"),
			settled),
		step("add a check-in by hand",
			chromedp.SendKeys(chromedp.CSS(`[data-testid="add-search"]`), "rita"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="add-member"]`)),
			settled,
			// Enter in the search picks no one, so it mustn't submit the form.
			// The form posts with htmx, so a submit wouldn't reload the page;
			// count the form's own requests to see one.
			chromedp.Evaluate[chromedp.Void](`window.__addPosts = 0;
				const addForm = document.querySelector("[data-nc-add]");
				addForm.addEventListener("htmx:beforeRequest", e => { if (e.target === addForm) window.__addPosts++; })`),
			pressEnter(`[data-testid="add-search"]`),
			noAddPost,
			stillSamePage("pressing Enter in the member search"),
			chromedp.Click(chromedp.CSS(`[data-testid="add-member"]`))),
		step("see the hand-added check-in",
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="added-by-hand"]`)),
			stillSamePage("adding a check-in")),
		step("see the search start over",
			// The search starts over, so Rita's stale Add button is gone.
			chromedp.WaitNotPresent(chromedp.CSS(`[data-testid="add-member"]`)),
			into(chromedp.Value(chromedp.CSS(`[data-testid="add-search"]`)), &search)),
	); err != nil {
		t.Fatalf("net control actions: %v", err)
	}
	if location != "?log=checkins" {
		t.Errorf("after acknowledging, location.search = %q, want the filter kept", location)
	}
	if search != "" {
		t.Errorf("member search = %q after adding, want it cleared", search)
	}
	watch.assertClean(t)
}
