package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/coder/websocket"

	"github.com/MeshTender/MeshTender/internal/mqtttest"
	"github.com/MeshTender/MeshTender/internal/relay"
	"github.com/MeshTender/MeshTender/internal/store"
)

func forkCmd(template string) *store.Command {
	c := qcmd(template, template, 0)
	c.Firmware = store.FirmwareJhuebert
	return c
}

// TestFirmwareEvidence pins which replies say what about the firmware. Only the
// fork's own command families count: mainline falls through to CommonCLI's
// "Unknown command" for them, while the fork always answers. `clock mesh` and
// the get/set power settings prove nothing (mainline answers `clock mesh` as
// `clock`, and get/set with its own unknown-config error).
func TestFirmwareEvidence(t *testing.T) {
	t.Parallel()
	clockMesh := cmd("clock.mesh", "clock mesh", 0)
	clockMesh.Firmware = store.FirmwareJhuebert
	rxps := cmd("get.radio_rxps", "get radio.rxps", 0)
	rxps.Firmware = store.FirmwareJhuebert
	for _, tc := range []struct {
		name   string
		cmd    *store.Command
		reply  string
		family string
		ok     bool
	}{
		{"fork status", forkCmd("filter"), "filter on; rules 0/32; chans 1/32", store.FirmwareJhuebert, true},
		{"fork usage error", forkCmd("fleet tag"), "Err - usage: tag [list|add <t>|del <t>|clear]", store.FirmwareJhuebert, true},
		{"subcommand", forkCmd("radio2 status"), "radio2 off", store.FirmwareJhuebert, true},
		{"mainline", forkCmd("battery"), "Unknown command", store.FirmwareMainline, true},
		{"mainline padded", forkCmd("bot"), "Unknown command\x00\x00", store.FirmwareMainline, true},
		{"empty reply", forkCmd("ota"), "", "", false},
		{"clock mesh", clockMesh, "11:02 - 13/12/2026 UTC", "", false},
		{"power setting", rxps, "Unknown command", "", false},
		{"mainline command", cmd("ver", "ver", 0), "v1.19.0 (Build: 3 Dec 2026)", "", false},
	} {
		family, ok := firmwareEvidence(tc.cmd, tc.reply)
		if family != tc.family || ok != tc.ok {
			t.Errorf("%s: firmwareEvidence(%q, %q) = %q, %v; want %q, %v",
				tc.name, tc.cmd.Template, tc.reply, family, ok, tc.family, tc.ok)
		}
	}
}

// TestForkCommandWarning: fork commands warn unless the repeater is known to
// run the fork, and only the probe commands promise to update the record.
func TestForkCommandWarning(t *testing.T) {
	t.Parallel()
	clockMesh := cmd("clock.mesh", "clock mesh", 0)
	clockMesh.Firmware = store.FirmwareJhuebert
	if w := forkCommandWarning(cmd("ver", "ver", 0), ""); w != "" {
		t.Errorf("mainline command warned: %q", w)
	}
	if w := forkCommandWarning(forkCmd("filter"), store.FirmwareJhuebert); w != "" {
		t.Errorf("known fork repeater warned: %q", w)
	}
	unknown := forkCommandWarning(forkCmd("filter"), "")
	if !strings.Contains(unknown, "doesn't know yet") || !strings.Contains(unknown, "will remember") {
		t.Errorf("unknown-firmware warning = %q", unknown)
	}
	mainline := forkCommandWarning(forkCmd("filter"), store.FirmwareMainline)
	if !strings.Contains(mainline, `"Unknown command"`) || !strings.Contains(mainline, "official firmware") || !strings.Contains(mainline, "will remember") {
		t.Errorf("mainline warning = %q", mainline)
	}
	noProbe := forkCommandWarning(clockMesh, "")
	if strings.Contains(noProbe, "will remember") || !strings.Contains(noProbe, "may not work") {
		t.Errorf("non-probe warning = %q", noProbe)
	}
}

// TestForkProbeWordsInCatalog: each probe family is in the real catalog, as
// fork commands with the fork's tokenizer — so the list can't drift from the
// catalog unnoticed. Requires the *_test database.
func TestForkProbeWordsInCatalog(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	found := map[string]bool{}
	for _, c := range cat {
		first := strings.Fields(c.Template)[0]
		if !forkProbeWords[first] {
			continue
		}
		found[first] = true
		if c.Firmware != store.FirmwareJhuebert || c.Tokenizer != store.TokenizerQuoted {
			t.Errorf("command %q: firmware %q tokenizer %q; a probe family must be the fork's", c.Key, c.Firmware, c.Tokenizer)
		}
	}
	for w := range forkProbeWords {
		if !found[w] {
			t.Errorf("probe family %q has no catalog command", w)
		}
	}
}

// TestSetRepeaterFirmware: the newest evidence wins, and the store reports
// whether it changed what was known. Requires the *_test database.
func TestSetRepeaterFirmware(t *testing.T) {
	t.Parallel()
	h := newRelayHarness(t, false)
	for _, step := range []struct {
		family  string
		changed bool
	}{
		{store.FirmwareJhuebert, true},
		{store.FirmwareJhuebert, false},
		{store.FirmwareMainline, true},
		{store.FirmwareJhuebert, true},
	} {
		changed, err := h.st.SetRepeaterFirmware(h.ctx, h.rep.ID, step.family)
		if err != nil || changed != step.changed {
			t.Fatalf("SetRepeaterFirmware(%s) = %v, %v; want %v", step.family, changed, err, step.changed)
		}
		rep, err := h.st.GetRepeaterForUser(h.ctx, h.user.ID, h.rep.ID)
		if err != nil || rep.FirmwareFamily != step.family || rep.FirmwareFamilyAt == nil {
			t.Fatalf("after %s: family %q at %v, %v", step.family, rep.FirmwareFamily, rep.FirmwareFamilyAt, err)
		}
	}
	if _, err := h.st.SetRepeaterFirmware(h.ctx, 1<<40, store.FirmwareJhuebert); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown repeater: err = %v, want ErrNotFound", err)
	}
}

// TestConsoleLearnsFirmware drives the console (through an observer, as in
// TestConsoleRelayRoundTrip) against a repeater whose replies the test scripts:
// a fork command to a repeater of unknown firmware warns first, and its answer
// records the fork and tells the page; once known, the warning stops; an
// "Unknown command" answer flips the record back to mainline.
func TestConsoleLearnsFirmware(t *testing.T) {
	t.Parallel()
	h := newRelayHarness(t, true)
	shared, err := h.repeater.SharedSecret(h.server)
	if err != nil {
		t.Fatal(err)
	}
	replies := map[string]string{
		"filter":  "filter on; rules 0/32; chans 1/32",
		"battery": "Unknown command",
	}
	var sent atomic.Int64
	h.broker.OnPublish(func(m mqtttest.Message) {
		if m.Topic != relay.TxTopic(h.observer.Identity) || m.Retain {
			return
		}
		h.answer(m.Payload, "")
		pkt := h.framePacket(m.Payload)
		switch pkt.PayloadType() {
		case meshcore.PayloadTypeAnonReq:
			h.uplink(buildResponsePacket(t, h.repeater, h.server))
		case meshcore.PayloadTypeTxtMsg:
			tm, err := meshcore.TextMessageFromBytes(pkt.Payload)
			if err != nil {
				return
			}
			plain := tm.Decrypt(shared)
			if plain == nil {
				return
			}
			reply, ok := replies[strings.TrimRight(string(plain[5:]), "\x00")]
			if !ok {
				return
			}
			// A fresh timestamp per reply: a byte-identical packet is
			// (rightly) dropped as a duplicate, and "filter" is asked twice.
			rp := meshcore.BuildTextPlaintext(time.Unix(1_700_002_000+sent.Add(1), 0), 1<<2, []byte(reply))
			rtm, err := meshcore.NewTextMessage(h.repeater, h.server, rp, shared)
			if err != nil {
				return
			}
			payload, _ := rtm.ToBytes()
			raw, _ := (&meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeFlood, meshcore.PayloadTypeTxtMsg, 0), Payload: payload}).ToBytes()
			h.uplink(raw)
		}
	})

	ws := h.dial()
	readUntil(t, ws, "ready")
	// run sends text and returns the states that arrive up to and including
	// the next firmware status, or up to the reply when none is expected.
	run := func(text, until string) []string {
		t.Helper()
		if err := ws.Write(h.ctx, websocket.MessageText, []byte(`{"type":"cmd","text":"`+text+`"}`)); err != nil {
			t.Fatal(err)
		}
		var states []string
		for {
			state, _ := readStatus(t, ws)
			states = append(states, state)
			if state == until {
				return states
			}
		}
	}
	family := func() string {
		t.Helper()
		rep, err := h.st.GetRepeaterForUser(h.ctx, h.user.ID, h.rep.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rep.FirmwareFamily
	}

	if got := run("filter", "firmware-jhuebert"); !hasBefore(got, "warning", "reply") {
		t.Errorf("first fork command on an unknown repeater: states %v, want a warning before the reply", got)
	}
	if f := family(); f != store.FirmwareJhuebert {
		t.Fatalf("after a fork answer: family %q, want jhuebert", f)
	}
	// Known now: no warning, and no second firmware status (the next run
	// would see a stray one first).
	if got := run("filter", "reply"); slices.Contains(got, "warning") {
		t.Errorf("fork command on a known fork repeater warned: states %v", got)
	}
	if got := run("battery", "firmware-mainline"); slices.Contains(got, "warning") || slices.Contains(got, "firmware-jhuebert") {
		t.Errorf("mainline answer: states %v, want no warning and only firmware-mainline", got)
	}
	if f := family(); f != store.FirmwareMainline {
		t.Fatalf("after an Unknown command answer: family %q, want mainline", f)
	}
}

// readStatus reads the next console status, failing on an error, denial or
// silence.
func readStatus(t *testing.T, ws *websocket.Conn) (state, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("reading status: %v", err)
		}
		var m struct{ State, Message string }
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.State == "error" || m.State == "noreply" || m.State == "denied" {
			t.Fatalf("got %q: %s", m.State, m.Message)
		}
		return m.State, m.Message
	}
}

// hasBefore reports whether a appears in states before b does.
func hasBefore(states []string, a, b string) bool {
	for _, x := range states {
		switch x {
		case a:
			return true
		case b:
			return false
		}
	}
	return false
}
