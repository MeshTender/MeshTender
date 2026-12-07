//go:build browser

package e2e

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestStepNamesAHang pins what the step helpers are for: a step that never
// finishes fails at its own limit, not the test's, and the error says which
// step it was. Needs no browser — the actions are plain functions.
func TestStepNamesAHang(t *testing.T) {
	t.Parallel()
	hang := chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		<-ctx.Done()
		return ctx.Err()
	})
	start := time.Now()
	_, err := stepWithin("wait for the broker card", 50*time.Millisecond, hang)(t.Context(), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline", err)
	}
	if !strings.Contains(err.Error(), `"wait for the broker card"`) {
		t.Errorf("err = %q, want the step's name", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("hung for %v; the step's limit is 50ms", took)
	}
}

// TestStepRunsItsActionsInOrder: a step is its actions, in order, stopping at
// the first failure — which it reports under its name.
func TestStepRunsItsActionsInOrder(t *testing.T) {
	t.Parallel()
	var ran []string
	act := func(name string, err error) action {
		return chromedp.Func(func(context.Context, *chromedp.Target) error {
			ran = append(ran, name)
			return err
		})
	}
	if _, err := step("ok", act("a", nil), act("b", nil))(t.Context(), nil); err != nil || strings.Join(ran, ",") != "a,b" {
		t.Fatalf("ran %v, err %v", ran, err)
	}
	ran = nil
	boom := errors.New("boom")
	_, err := step("click save", act("a", boom), act("b", nil))(t.Context(), nil)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), `"click save"`) || strings.Join(ran, ",") != "a" {
		t.Fatalf("ran %v, err %v", ran, err)
	}
}
