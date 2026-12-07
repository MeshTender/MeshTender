//go:build browser

package e2e

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestE2EPasswordRecoveryRoundTrip drives the entire recovery story in a real
// browser, the way a locked-out user lives it: add an address, confirm it from the
// link, lose the password, ask for a reset from the sign-in page, follow that link,
// choose a new password, and sign in with it.
//
// The links come out of the captured mail, so nothing here reaches into the store for
// a token — the browser follows exactly what a recipient would click. Cookies are
// cleared before the reset half so the visitor really is signed out, which is the only
// state in which someone reaches for "Forgot password?".
//
// It also proves the four new pages run clean under the strict CSP, which no Go test
// can check.
func TestE2EPasswordRecoveryRoundTrip(t *testing.T) {
	srv := newE2EServer(t)

	const (
		username    = "recovery-user"
		address     = "recovery@example.test"
		oldPassword = "the-original-password"
		newPassword = "a-completely-new-password"
	)
	// The account starts signed in with a password. Sign-up itself is covered by the
	// signup-emphasis tests; seeding here keeps this test about recovery.
	user, cookie := srv.login(t, username)
	srv.setPassword(t, user.ID, oldPassword)

	bctx, cancel, watch := startBrowser(t)
	defer cancel()

	// --- add an address, then confirm it from the emailed link ---------------
	var confirmedState string
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		pageEnable(),
		setSessionCookie(cookie),
		step("open the email row on the account page",
			chromedp.Navigate(srv.authURL+"/account"),
			expandSection("manage-email", `#email`)),
		step("save an address",
			chromedp.SendKeys(chromedp.CSS(`#email`), address),
			chromedp.Click(chromedp.CSS(`[data-testid="email-save"]`)),
			// The saved-address row is the state we need, and unlike a flash alert it can't
			// be left over from an earlier action. The save's flash reopens the row, so
			// there's nothing to expand here.
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="email-remove"]`))),
	); err != nil {
		t.Fatalf("add address: %v", err)
	}

	// The confirmation link, read from the message we would have sent.
	verifyPath := srv.mail.lastLink(t)
	if !strings.HasPrefix(verifyPath, "/verify-email/") {
		t.Fatalf("first message linked to %q, want a /verify-email/ link", verifyPath)
	}
	if err := chromedp.Do(bctx,
		step("follow the confirmation link",
			chromedp.Navigate(srv.authURL+verifyPath),
			// The confirmation redirects to /account (this browser is signed in); wait for
			// it to land before navigating again, or the next Navigate races the redirect
			// and fails with ERR_ABORTED.
			waitForLocation(srv.authURL+"/account")),
		step("see the address confirmed",
			chromedp.Navigate(srv.authURL+"/account"),
			// A fresh load has no flash, so the email row is closed again.
			expandSection("manage-email", `[data-testid="email-remove"]`),
			// The confirmed/unconfirmed badge is on the row summary, not inside the panel.
			into(chromedp.Text(chromedp.CSS(`.badge`)), &confirmedState)),
	); err != nil {
		t.Fatalf("confirm address: %v", err)
	}
	if !strings.Contains(strings.ToLower(confirmedState), "confirmed") {
		t.Fatalf("address state after following the link = %q, want confirmed", confirmedState)
	}

	// --- locked out: clear the session and reset from the sign-in page --------
	var sentText, resetHeading, successText string
	if err := chromedp.Do(bctx,
		// A locked-out visitor has no session; anything else would skip /login entirely.
		clearBrowserCookies(),
		step("open sign-in",
			chromedp.Navigate(srv.authURL+"/login"),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="forgot-link"]`))),
		step("open Forgot password",
			chromedp.Click(chromedp.CSS(`[data-testid="forgot-link"]`)),
			chromedp.WaitVisible(chromedp.CSS(`#identifier`))),
		step("ask for a reset link",
			chromedp.SendKeys(chromedp.CSS(`#identifier`), address),
			chromedp.Click(chromedp.CSS(`[data-testid="forgot-submit"]`)),
			// Wait on the URL, not on .card-title: the form page has a card title too, so a
			// selector wait returns instantly and reads the pre-submit heading.
			waitForLocation(srv.authURL+"/forgot?sent=1"),
			into(chromedp.Text(chromedp.CSS(`.card-title`)), &sentText)),
	); err != nil {
		t.Fatalf("request reset: %v", err)
	}
	if !strings.Contains(sentText, "Check your email") {
		t.Fatalf("after submitting the reset form the page said %q", sentText)
	}

	resetPath := srv.mail.lastLink(t)
	if !strings.HasPrefix(resetPath, "/reset/") {
		t.Fatalf("second message linked to %q, want a /reset/ link", resetPath)
	}

	if err := chromedp.Do(bctx,
		step("follow the reset link",
			chromedp.Navigate(srv.authURL+resetPath),
			chromedp.WaitVisible(chromedp.CSS(`#new_pw`)),
			// The form must name the account: one address can hold several, each with its
			// own link in the same message.
			into(chromedp.Text(chromedp.CSS(`.card-body`)), &resetHeading)),
		step("choose a new password",
			chromedp.SendKeys(chromedp.CSS(`#new_pw`), newPassword),
			chromedp.SendKeys(chromedp.CSS(`#confirm_pw`), newPassword),
			chromedp.Click(chromedp.CSS(`[data-testid="reset-submit"]`)),
			// Lands back on sign-in with the success flash.
			chromedp.WaitVisible(chromedp.CSS(`.alert-success`)),
			into(chromedp.Text(chromedp.CSS(`.alert-success`)), &successText)),
	); err != nil {
		t.Fatalf("complete reset: %v", err)
	}
	if !strings.Contains(resetHeading, "@"+username) {
		t.Errorf("reset form didn't name the account (@%s):\n%s", username, resetHeading)
	}
	if !strings.Contains(successText, "Password updated") {
		t.Errorf("success flash = %q", successText)
	}

	// --- the new password actually signs in ----------------------------------
	var dashURL string
	if err := chromedp.Do(bctx,
		step("sign in with the new password",
			chromedp.WaitVisible(chromedp.CSS(`#password`)),
			chromedp.SendKeys(chromedp.CSS(`#username`), username),
			chromedp.SendKeys(chromedp.CSS(`#password`), newPassword),
			chromedp.Submit(chromedp.CSS(`#password`)),
			// Sign-in redirects auth host → handoff → app host.
			waitForLocation(srv.appURL),
			into(chromedp.Location(), &dashURL)),
	); err != nil {
		t.Fatalf("sign in with the new password: %v", err)
	}
	if !strings.HasPrefix(dashURL, srv.appURL) {
		t.Errorf("after signing in the browser is at %q, want the app host %q", dashURL, srv.appURL)
	}

	// The old password must be dead. Checked through the real form rather than the
	// store, since that's what an attacker holding it would use.
	var loginError string
	if err := chromedp.Do(bctx,
		clearBrowserCookies(),
		step("open sign-in",
			chromedp.Navigate(srv.authURL+"/login"),
			chromedp.WaitVisible(chromedp.CSS(`#password`))),
		step("be refused the old password",
			chromedp.SendKeys(chromedp.CSS(`#username`), username),
			chromedp.SendKeys(chromedp.CSS(`#password`), oldPassword),
			chromedp.Submit(chromedp.CSS(`#password`)),
			chromedp.WaitVisible(chromedp.CSS(`.alert-danger`)),
			into(chromedp.Text(chromedp.CSS(`.alert-danger`)), &loginError)),
	); err != nil {
		t.Fatalf("old password check: %v", err)
	}
	if !strings.Contains(loginError, "Invalid") {
		t.Errorf("signing in with the old password gave %q, want it rejected", loginError)
	}

	watch.assertClean(t)
}

// TestE2ERemoveEmailConfirmDialog covers the destructive control the HTTP tests can't:
// removal is gated behind ui.js's window.confirm, so the markup being right proves
// nothing on its own — an unanswered dialog silently blocks the whole page.
func TestE2ERemoveEmailConfirmDialog(t *testing.T) {
	srv := newE2EServer(t)
	user, cookie := srv.login(t, "remove-email-user")

	bctx, cancel, watch := startBrowser(t)
	defer cancel()
	acceptDialogs(t, bctx)

	const address = "removeme@example.test"
	if err := chromedp.Do(bctx,
		networkEnable(),
		logEnable(),
		pageEnable(),
		setSessionCookie(cookie),
		step("open the email row on the account page",
			chromedp.Navigate(srv.authURL+"/account"),
			expandSection("manage-email", `#email`)),
		step("save an address",
			chromedp.SendKeys(chromedp.CSS(`#email`), address),
			chromedp.Click(chromedp.CSS(`[data-testid="email-save"]`)),
			chromedp.WaitVisible(chromedp.CSS(`[data-testid="email-remove"]`))),
	); err != nil {
		t.Fatalf("add address: %v", err)
	}

	stored2, err := srv.store.GetUserByID(srv.ctx, user.ID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if stored2.Email == nil {
		t.Fatal("precondition: address wasn't saved")
	}

	// Click Remove and accept the confirm dialog.
	if err := chromedp.Do(bctx,
		step("remove the address and confirm",
			chromedp.Click(chromedp.CSS(`[data-testid="email-remove"]`)),
			// The address row disappearing is the only unambiguous signal: a success flash
			// from the save is still on the page, so waiting on one would pass even if the
			// confirm dialog had blocked the click entirely — which is the exact failure
			// this test exists to catch.
			chromedp.WaitNotPresent(chromedp.CSS(`[data-testid="email-remove"]`))),
	); err != nil {
		t.Fatalf("remove address: %v", err)
	}

	after, err := srv.store.GetUserByID(srv.ctx, user.ID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if after.Email != nil {
		t.Errorf("Email = %v after confirming removal, want nil", after.Email)
	}
	watch.assertClean(t)
}
