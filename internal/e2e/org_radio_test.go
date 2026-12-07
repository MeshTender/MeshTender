//go:build browser

package e2e

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// pickPreset selects a preset in the radio picker the way a user does: set the
// value and fire change (SetValue alone fires nothing).
func pickPreset(id string) action {
	return chromedp.Evaluate[chromedp.Void](`(() => { const s = document.getElementById("radio-preset");
		s.value = "` + id + `"; s.dispatchEvent(new Event("change", {bubbles: true})); })()`)
}

// editRadioField types a new value into one radio field, firing input.
func editRadioField(id, value string) action {
	return chromedp.Evaluate[chromedp.Void](`(() => { const f = document.getElementById("` + id + `");
		f.value = "` + value + `"; f.dispatchEvent(new Event("input", {bubbles: true})); })()`)
}

// radioState reads the picker and the four fields as "preset freq bw sf cr".
const radioState = `["radio-preset","radio_freq_mhz","radio_bw_khz","radio_sf","radio_cr"]
	.map(id => document.getElementById(id).value).join(" ")`

// TestE2EOrgRadioSettings: an admin sets the org's radio on Settings › Radio.
// The delegated preset script (radio-preset.js) drives the picker under the CSP:
// a preset fills the fields, editing one moves the picker to Custom, and the
// saved values come back. The path hash size saves beside it. The same shared
// picker drives the add-repeater form.
func TestE2EOrgRadioSettings(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "e2eradio")
	org, err := srv.store.CreateOrg(srv.ctx, "Radio Org", user.ID)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var afterPreset, afterEdit, saved, pathHash string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open the org's radio settings",
			chromedp.Navigate(srv.appURL+"/orgs/"+org.Slug+"/settings/radio"),
			chromedp.WaitVisible(chromedp.CSS(`#radio-preset`))),
		step("pick a preset",
			pickPreset("ch"),
			evalInto(radioState, &afterPreset)),
		step("edit a radio field",
			editRadioField("radio_sf", "9"),
			evalInto(radioState, &afterEdit)),
		step("save the radio",
			chromedp.Click(chromedp.CSS(`[data-testid="save-radio"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="flash-ok"]`)),
			evalInto(radioState, &saved)),
		step("save a path hash size",
			chromedp.SetValue(chromedp.CSS(`#path_hash_mode`), "1"),
			reloadedBy(chromedp.Click(chromedp.CSS(`[data-testid="save-path-hash"]`))),
			into(chromedp.Value(chromedp.CSS(`#path_hash_mode`)), &pathHash)),
	); err != nil {
		t.Fatalf("set org radio: %v", err)
	}
	if afterPreset != "ch 869.618 62.5 8 8" {
		t.Errorf("after picking Switzerland: %q", afterPreset)
	}
	if afterEdit != "custom 869.618 62.5 9 8" {
		t.Errorf("after editing SF: %q", afterEdit)
	}
	if saved != "custom 869.618 62.5 9 8" {
		t.Errorf("radio after saving = %q", saved)
	}
	if pathHash != "1" {
		t.Errorf("path hash mode after saving = %q, want 1 (2 bytes)", pathHash)
	}

	var addForm string
	if err := chromedp.Do(bctx,
		step("open the add-repeater details",
			chromedp.Navigate(srv.appURL+"/repeaters/add?step=details&method=kiss"),
			chromedp.WaitVisible(chromedp.CSS(`#radio-preset`))),
		step("pick a preset",
			pickPreset("nz"),
			evalInto(radioState, &addForm)),
	); err != nil {
		t.Fatalf("add-repeater preset: %v", err)
	}
	if addForm != "nz 917.375 250 11 5" {
		t.Errorf("add-repeater after picking New Zealand: %q", addForm)
	}
	watch.assertClean(t)
}
