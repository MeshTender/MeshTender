//go:build browser

package e2e

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/MeshTender/MeshTender/internal/store"
)

// commandListState reports, as a string the test compares, what the Configure
// command list actually shows: whether each probe is rendered visible
// (offsetParent, so a `hidden` that lost to a display utility still counts as
// shown).
const commandListState = `(function () {
  function shown(sel) { var el = document.querySelector(sel); return !!el && el.offsetParent !== null; }
  function row(t) { return shown('[data-testid="command-list"] .chip[data-template="' + t + '"]'); }
  return [
    "ver=" + row("ver"),
    "filter=" + row("filter"),
    "radio2=" + row("radio2"),
    "legend=" + shown('[data-testid="fork-legend"] .status-dot'),
    "note-unknown=" + shown('[data-testid="fork-note-unknown"]'),
    "note-mainline=" + shown('[data-testid="fork-note-mainline"]'),
    "fork-dot=" + shown('[data-testid="command-list"] .chip[data-template="filter"] .status-dot'),
    "ver-dot=" + shown('[data-testid="command-list"] .chip[data-template="ver"] .status-dot'),
  ].join(" ");
})()`

// referenceState reports what the Command reference modal shows: whether it's
// open, and its rows and firmware tag for a mainline and a fork command.
const referenceState = `(function () {
  function shown(sel) { var el = document.querySelector(sel); return !!el && el.offsetParent !== null; }
  function row(t) { return shown('[data-testid="command-reference"] .chip[data-template="' + t + '"]'); }
  return [
    "open=" + shown('[data-testid="command-reference"] .modal-dialog'),
    "ver=" + row("ver"),
    "filter=" + row("filter"),
    "fork-badge=" + shown('[data-testid="command-reference"] .badge'),
  ].join(" ");
})()`

// firmwareEvent replays the status the server pushes when a reply settles the
// repeater's firmware (core.firmwareStatus), the way the transports re-emit it.
func firmwareEvent(state string) string {
	return `document.dispatchEvent(new CustomEvent("mesh:status", {detail: {state: "` + state + `", message: ""}}))`
}

// TestE2EConsoleCommandList: the Configure tab lists every command one per
// line, grouped by feature, and filters by text. On a repeater not known to run
// the jhuebert fork, the fork's commands carry a purple dot that a legend
// explains; once a reply shows it runs the fork (or on a repeater already known
// to), the dots and legend go, and a mainline answer brings them back. The
// Command reference modal lists the same commands with what they do; picking
// one fills the command line.
func TestE2EConsoleCommandList(t *testing.T) {
	srv := newE2EServer(t)
	owner, cookie := srv.login(t, "lister")
	unknown := srv.newRepeater(t, owner.ID, "Unknown Firmware")
	fork := srv.newRepeater(t, owner.ID, "Fork Firmware")
	if _, err := srv.store.SetRepeaterFirmware(srv.ctx, fork.ID, store.FirmwareJhuebert); err != nil {
		t.Fatalf("set firmware: %v", err)
	}

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	var initial, learned, mainline, searched, onFork, filled string
	var refOpened, refFilled, refFocus string
	var groupHidden, buttonFits bool
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		setSessionCookie(cookie),
		step("open an unknown-firmware repeater's command list",
			// Just above the lg breakpoint, where the commands column is
			// narrowest beside the console.
			chromedp.EmulateViewport(1000, 900),
			chromedp.Navigate(srv.appURL+"/repeaters/"+unknown.PublicID+"/configure"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="command-list"]`)),
			evalInto(commandListState, &initial),
			// Beside the full-width filter box, flexbox will squeeze the
			// button narrower than its label unless it's told not to shrink.
			evalInto(`(function (b) { return b.scrollWidth <= b.clientWidth; })(document.querySelector('[data-testid="open-command-reference"]'))`, &buttonFits)),
		step("a reply shows the repeater runs the fork",
			chromedp.Evaluate[chromedp.Void](firmwareEvent("firmware-jhuebert")),
			evalInto(commandListState, &learned)),
		step("a reply shows the repeater runs mainline",
			chromedp.Evaluate[chromedp.Void](firmwareEvent("firmware-mainline")),
			evalInto(commandListState, &mainline)),
		step("filter the list by text",
			chromedp.SendKeys(chromedp.CSS(`[data-testid="command-filter"]`), "radio2"),
			evalInto(commandListState, &searched),
			evalInto(`document.querySelector('[data-testid="command-list"] .chip[data-template="filter"]').closest("[data-filter-group]").hidden`, &groupHidden)),
		step("open a repeater known to run the fork",
			chromedp.Navigate(srv.appURL+"/repeaters/"+fork.PublicID+"/configure"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="command-list"]`)),
			evalInto(commandListState, &onFork)),
		step("a click fills the command line",
			chromedp.Click(chromedp.CSS(`[data-testid="command-list"] .chip[data-template="ver"]`)),
			into(chromedp.Value(chromedp.CSS(`#cmdinput`)), &filled)),
		step("open the command reference",
			chromedp.Navigate(srv.appURL+"/repeaters/"+unknown.PublicID+"/configure"),
			chromedp.Click(chromedp.CSS(`[data-testid="open-command-reference"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="command-reference"] .modal-dialog`)),
			evalInto(referenceState, &refOpened)),
		step("picking a command fills the command line and closes the reference",
			chromedp.Click(chromedp.CSS(`[data-testid="command-reference"] .chip[data-template="filter"]`)),
			chromedp.WaitNotVisible(chromedp.CSS(`[data-testid="command-reference"] .modal-dialog`)),
			into(chromedp.Value(chromedp.CSS(`#cmdinput`)), &refFilled),
			pollInto(`document.activeElement && document.activeElement.id`, &refFocus)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}

	for _, c := range []struct{ name, got, want string }{
		{"unknown firmware", initial, "ver=true filter=true radio2=true legend=true note-unknown=true note-mainline=false fork-dot=true ver-dot=false"},
		{"learned fork", learned, "ver=true filter=true radio2=true legend=false note-unknown=false note-mainline=false fork-dot=false ver-dot=false"},
		{"learned mainline", mainline, "ver=true filter=true radio2=true legend=true note-unknown=false note-mainline=true fork-dot=true ver-dot=false"},
		{"searched radio2", searched, "ver=false filter=false radio2=true legend=true note-unknown=false note-mainline=true fork-dot=false ver-dot=false"},
		{"known fork", onFork, "ver=true filter=true radio2=true legend=false note-unknown=false note-mainline=false fork-dot=false ver-dot=false"},
		{"reference opened", refOpened, "open=true ver=true filter=true fork-badge=true"},
	} {
		if c.got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.name, c.got, c.want)
		}
	}
	if !buttonFits {
		t.Error("the Command reference button is narrower than its label (it shrank in the filter row)")
	}
	if !groupHidden {
		t.Error("the Filter group still shows its heading while a search filters out all its commands")
	}
	if filled != "ver" {
		t.Errorf("clicking ver filled %q", filled)
	}
	if refFilled != "filter" || refFocus != "cmdinput" {
		t.Errorf("picking from the reference: input %q, focus on %q; want filter in the focused command line", refFilled, refFocus)
	}
	watch.assertClean(t)
}
