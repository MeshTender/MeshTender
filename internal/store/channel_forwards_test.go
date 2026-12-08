package store

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"
)

func webhookHash(url string) []byte {
	h := sha256.Sum256([]byte(url))
	return h[:]
}

// TestChannelForwards: a relay is Public (no channel) or one of the org's own
// channels; the same channel can't go to the same webhook twice, Public
// included, but one webhook can carry several channels; an update keeps the
// webhook unless given a new one; and deleting a channel deletes its relays.
func TestChannelForwards(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	owner := mustUser(t, st, ctx, "fwdowner")
	org := mustOrg(t, st, ctx, "FwdOrg", owner)
	other := mustOrg(t, st, ctx, "FwdOther", owner)
	lakeshore, err := st.CreateOrgChannel(ctx, org, OrgChannel{Name: "#lakeshore"})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := st.CreateOrgChannel(ctx, org, OrgChannel{Name: "Ops", SecretSealed: []byte("ops-key")})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateOrgChannel(ctx, other, OrgChannel{Name: "#elsewhere"})
	if err != nil {
		t.Fatal(err)
	}

	hookA := ChannelForward{Kind: ForwardKindDiscord, WebhookSealed: []byte("sealed-a"), WebhookHash: webhookHash("a")}
	hookB := ChannelForward{Kind: ForwardKindDiscord, WebhookSealed: []byte("sealed-b"), WebhookHash: webhookHash("b")}
	with := func(f ChannelForward, ch *int64, showPath bool) ChannelForward {
		f.OrgChannelID, f.ShowPath = ch, showPath
		return f
	}

	public, err := st.CreateChannelForward(ctx, org, with(hookA, nil, true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateChannelForward(ctx, org, with(hookA, &lakeshore, false)); err != nil {
		t.Errorf("a second channel on the same webhook: %v", err)
	}
	opsFwd, err := st.CreateChannelForward(ctx, org, with(hookB, &ops, false))
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]ChannelForward{
		"Public twice":  with(hookA, nil, false),
		"channel twice": with(hookA, &lakeshore, true),
	} {
		if _, err := st.CreateChannelForward(ctx, org, f); !errors.Is(err, ErrDuplicate) {
			t.Errorf("%s = %v, want ErrDuplicate", name, err)
		}
	}
	if _, err := st.CreateChannelForward(ctx, org, with(hookB, &foreign, false)); !errors.Is(err, ErrNotFound) {
		t.Errorf("another org's channel = %v, want ErrNotFound", err)
	}
	bad := with(hookB, nil, false)
	bad.Kind = "slack"
	if _, err := st.CreateChannelForward(ctx, org, bad); err == nil {
		t.Error("an unknown kind was accepted")
	}
	// Another org may use the same webhook for its own Public channel.
	if _, err := st.CreateChannelForward(ctx, other, with(hookA, nil, false)); err != nil {
		t.Errorf("another org's Public on the same webhook: %v", err)
	}

	list, err := st.ListChannelForwards(ctx, org)
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v, %v; want 3", list, err)
	}
	if list[0].OrgChannelID != nil || list[1].ChannelName != "#lakeshore" || list[2].ChannelName != "Ops" {
		t.Errorf("list order = %q %q %q; want Public, #lakeshore, Ops", list[0].ChannelName, list[1].ChannelName, list[2].ChannelName)
	}

	// Without a new webhook the stored one stays; changing the channel to one
	// already on that webhook is a duplicate.
	if err := st.UpdateChannelForward(ctx, org, opsFwd, ChannelForward{OrgChannelID: &ops, ShowChannel: true}); err != nil {
		t.Fatal(err)
	}
	if f, _ := st.GetChannelForward(ctx, org, opsFwd); string(f.WebhookSealed) != "sealed-b" || !f.ShowChannel {
		t.Errorf("after update: %+v; want the webhook kept", f)
	}
	if err := st.UpdateChannelForward(ctx, org, public, ChannelForward{OrgChannelID: &lakeshore}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("update onto a duplicate = %v, want ErrDuplicate", err)
	}
	if err := st.UpdateChannelForward(ctx, other, opsFwd, ChannelForward{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update another org's relay = %v, want ErrNotFound", err)
	}

	if err := st.DeleteOrgChannel(ctx, org, ops); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetChannelForward(ctx, org, opsFwd); !errors.Is(err, ErrNotFound) {
		t.Errorf("relay of a deleted channel = %v, want ErrNotFound", err)
	}
	if err := st.DeleteChannelForward(ctx, org, public); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteChannelForward(ctx, org, public); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete twice = %v, want ErrNotFound", err)
	}
}

// TestChannelForwardFailure: a webhook that refuses us is marked failed on every
// relay that uses it, in every org, and drops out of the active list; giving a
// relay a new webhook clears it.
func TestChannelForwardFailure(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	owner := mustUser(t, st, ctx, "failowner")
	org := mustOrg(t, st, ctx, "FailOrg", owner)
	other := mustOrg(t, st, ctx, "FailOther", owner)
	tag, err := st.CreateOrgChannel(ctx, org, OrgChannel{Name: "#tag"})
	if err != nil {
		t.Fatal(err)
	}
	priv, err := st.CreateOrgChannel(ctx, org, OrgChannel{Name: "Ops", SecretSealed: []byte("ops-key")})
	if err != nil {
		t.Fatal(err)
	}
	dead := ChannelForward{Kind: ForwardKindDiscord, WebhookSealed: []byte("dead"), WebhookHash: webhookHash("dead")}
	live := ChannelForward{Kind: ForwardKindDiscord, WebhookSealed: []byte("live"), WebhookHash: webhookHash("live")}
	mk := func(org int64, f ChannelForward, ch *int64) int64 {
		f.OrgChannelID = ch
		id, err := st.CreateChannelForward(ctx, org, f)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a := mk(org, dead, nil)
	mk(org, dead, &tag)
	mk(other, dead, nil)
	mk(org, live, &priv)

	active, err := st.ListActiveForwards(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mine := 0
	for _, f := range active {
		if f.OrgID != org && f.OrgID != other {
			continue // other tests' orgs
		}
		mine++
		switch {
		case f.OrgChannelID == nil && (f.ChannelName != "" || f.ChannelSecret != nil):
			t.Errorf("Public relay carries a channel: %+v", f)
		case f.ChannelName == "Ops" && string(f.ChannelSecret) != "ops-key":
			t.Errorf("private relay's key = %q", f.ChannelSecret)
		}
	}
	if mine != 4 {
		t.Fatalf("active = %d, want 4", mine)
	}

	reason := strings.Repeat("é", MaxForwardError+10)
	if err := st.MarkForwardWebhookFailed(ctx, webhookHash("dead"), reason, time.Now()); err != nil {
		t.Fatal(err)
	}
	active, err = st.ListActiveForwards(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range active {
		if bytes.Equal(f.WebhookHash, webhookHash("dead")) {
			t.Errorf("failed webhook still active: %+v", f)
		}
	}
	f, err := st.GetChannelForward(ctx, org, a)
	if err != nil || f.FailedAt == nil || len([]rune(f.LastError)) != MaxForwardError {
		t.Fatalf("after failure: %+v, %v; want failed with the reason cut to %d", f, err, MaxForwardError)
	}

	fresh := ChannelForward{Kind: ForwardKindDiscord, WebhookSealed: []byte("fresh"), WebhookHash: webhookHash("fresh")}
	if err := st.UpdateChannelForward(ctx, org, a, fresh); err != nil {
		t.Fatal(err)
	}
	if f, _ := st.GetChannelForward(ctx, org, a); f.FailedAt != nil || f.LastError != "" || string(f.WebhookSealed) != "fresh" {
		t.Errorf("after a new webhook: %+v; want it working again", f)
	}
}
