//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestE2EConsoleTabCompletion: the console's command input completes from the
// allowed commands with Tab, before any modem is connected: as far as every match
// agrees, then through the choices a placeholder lists ("set repeat <on|off>").
// It never traps focus (WCAG 2.1.2): with nothing to complete, or after Escape,
// Tab moves on. A chip fills the input and lists its arguments, and the chip
// filter narrows the list.
func TestE2EConsoleTabCompletion(t *testing.T) {
	srv := newE2EServer(t)
	owner, cookie := srv.login(t, "console-owner")
	rep := srv.newRepeater(t, owner.ID, "Hilltop") // the owner may run every command

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	const (
		in      = `#cmdinput`
		value   = `document.querySelector("#cmdinput").value`
		listed  = `Array.from(document.querySelectorAll("#cmdsuggest:not([hidden]) code")).map(function (c) { return c.textContent; })`
		focused = `document.activeElement ? document.activeElement.id : ""`
		// Rendered chips: the filter hides each one's row wrapper, not the chip.
		visible = `Array.prototype.filter.call(document.querySelectorAll('[data-testid="allowed-commands"] .chip'), function (c) { return c.offsetParent !== null; }).length`
	)
	var afterSet, afterShared, afterRepeat, afterOn, afterChip string
	var repeatChoices, chipArgs []string
	var focusEmpty, focusEscaped, afterEscaped string
	var sendDisabled bool
	var allChips, filtered int
	if err := chromedp.Do(bctx,
		setSessionCookie(cookie),
		step("open the console",
			chromedp.Navigate(srv.appURL+"/repeaters/"+rep.PublicID+"/configure"),
			chromedp.WaitVisible(chromedp.CSS(in)),
			evalInto(`document.querySelector("#cmdsend").disabled`, &sendDisabled)),

		step("complete a command with Tab",
			chromedp.SendKeys(chromedp.CSS(in), "set rep"),
			chromedp.SendKeys(chromedp.CSS(in), kb.Tab),
			evalInto(value, &afterSet),
			chromedp.SendKeys(chromedp.CSS(in), kb.Tab), // as far as "on" and "off" agree
			evalInto(value, &afterShared),
			chromedp.SendKeys(chromedp.CSS(in), kb.Tab), // then through the choices
			evalInto(listed, &repeatChoices),
			evalInto(value, &afterRepeat),
			chromedp.SendKeys(chromedp.CSS(in), kb.Escape),
			chromedp.Evaluate[chromedp.Void](`document.querySelector("#cmdinput").value = "set repeat o"`),
			chromedp.SendKeys(chromedp.CSS(in), "f"),
			chromedp.SendKeys(chromedp.CSS(in), kb.Tab),
			evalInto(value, &afterOn)),

		step("insert a command from its chip",
			chromedp.Evaluate[chromedp.Void](`document.querySelector("#cmdinput").value = ""`),
			chromedp.Click(chromedp.CSS(`.chip[data-template="set tx <0-22>"]`)),
			evalInto(value, &afterChip),
			evalInto(listed, &chipArgs)),

		// Tab never traps focus: on an empty input it moves on, and after Escape
		// it moves on even with something left to complete.
		step("Tab moves focus on",
			chromedp.Evaluate[chromedp.Void](`document.querySelector("#cmdinput").value = ""`),
			chromedp.Focus(chromedp.CSS(in)),
			chromedp.SendKeys(chromedp.CSS(in), kb.Tab),
			evalInto(focused, &focusEmpty),
			chromedp.Focus(chromedp.CSS(in)),
			chromedp.SendKeys(chromedp.CSS(in), "get fl"),
			chromedp.SendKeys(chromedp.CSS(in), kb.Escape),
			chromedp.SendKeys(chromedp.CSS(in), kb.Tab),
			evalInto(focused, &focusEscaped),
			evalInto(value, &afterEscaped)),

		step("filter the command chips",
			evalInto(visible, &allChips),
			chromedp.SendKeys(chromedp.CSS(`[data-testid="command-filter"]`), "flood"),
			evalInto(visible, &filtered)),
	); err != nil {
		t.Fatalf("browser run: %v", err)
	}

	if !sendDisabled {
		t.Error("Send is enabled with no modem connected")
	}
	if afterSet != "set repeat " {
		t.Errorf(`"set rep" + Tab = %q, want "set repeat "`, afterSet)
	}
	if afterShared != "set repeat o" {
		t.Errorf(`second Tab = %q, want "set repeat o"`, afterShared)
	}
	if strings.Join(repeatChoices, ",") != "set repeat on,set repeat off" || afterRepeat != "set repeat on" {
		t.Errorf("third Tab: list %q, input %q; want both choices listed and the first taken", repeatChoices, afterRepeat)
	}
	if afterOn != "set repeat off" {
		t.Errorf(`"set repeat of" + Tab = %q, want "set repeat off"`, afterOn)
	}
	if afterChip != "set tx " || len(chipArgs) != 1 || chipArgs[0] != "set tx <0-22>" {
		t.Errorf("chip: input %q, list %q; want the command filled in and its template listed", afterChip, chipArgs)
	}
	if focusEmpty == "cmdinput" {
		t.Error("Tab on an empty input kept focus in it")
	}
	if focusEscaped == "cmdinput" || afterEscaped != "get fl" {
		t.Errorf("Esc then Tab: focus on %q, input %q; want focus moved on and the text left alone", focusEscaped, afterEscaped)
	}
	if filtered == 0 || filtered >= allChips {
		t.Errorf("filter \"flood\" left %d of %d chips", filtered, allChips)
	}
	watch.assertClean(t)
}
