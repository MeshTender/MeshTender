package core

import (
	"strings"

	"github.com/MeshTender/MeshTender/internal/store"
)

// The console learns which firmware a repeater runs from its own replies, so it
// can list the jhuebert fork's commands for repeaters that run it and warn
// before sending one to a repeater that may not (store.Repeater.FirmwareFamily).
// None of this gates authorization: a command resolves and is permitted exactly
// as before, whatever the record says.
//
// "Mainline" (store.FirmwareMainline) is upstream MeshCore; what users read
// calls it the official firmware.

// forkProbeWords are the jhuebert fork's command families whose replies tell
// the two firmwares apart. Mainline has nothing matching these words, so its
// CLI falls all the way through CommonCLI::handleCommand to the reply
// "Unknown command", while the fork always answers them itself (a status, an
// OK, or an "Err - usage" line). The fork's other commands prove nothing:
// mainline answers `clock mesh` as `clock` (a prefix match) and `get/set
// radio.rxps`/`cpu.freq` with its own unknown-config error.
var forkProbeWords = map[string]bool{
	"filter": true, "fleet": true, "radio2": true, "ota": true, "battery": true, "bot": true,
}

// mainlineUnknownReply is upstream CommonCLI's reply to a command it doesn't
// have.
const mainlineUnknownReply = "Unknown command"

// isForkProbe reports whether a reply to cmd tells mainline and the fork apart
// (see forkProbeWords).
func isForkProbe(cmd *store.Command) bool {
	if cmd.Firmware != store.FirmwareJhuebert {
		return false
	}
	words := strings.Fields(cmd.Template)
	return len(words) > 0 && forkProbeWords[words[0]]
}

// firmwareEvidence reports which firmware family a reply to cmd shows the
// repeater running, and whether it shows anything at all. Only replies to the
// fork's probe commands count, and an empty reply never does.
func firmwareEvidence(cmd *store.Command, reply string) (family string, ok bool) {
	if !isForkProbe(cmd) {
		return "", false
	}
	switch strings.Trim(reply, " \t\r\n\x00") {
	case "":
		return "", false
	case mainlineUnknownReply:
		return store.FirmwareMainline, true
	default:
		return store.FirmwareJhuebert, true
	}
}

// forkCommandWarning is the console's caution before sending cmd to a repeater
// last seen running `family` ("" when no reply has said yet). It is empty when
// there is nothing to warn about: a mainline command, or a repeater known to
// run the fork.
func forkCommandWarning(cmd *store.Command, family string) string {
	if cmd.Firmware != store.FirmwareJhuebert || family == store.FirmwareJhuebert {
		return ""
	}
	var b strings.Builder
	b.WriteString("This command comes from the jhuebert fork of the repeater firmware")
	if family == store.FirmwareMainline {
		b.WriteString(`, and this repeater has answered "Unknown command" to one before, so it probably runs the official firmware.`)
	} else {
		b.WriteString(", and MeshTender doesn't know yet whether this repeater runs it.")
	}
	if isForkProbe(cmd) {
		b.WriteString(" If the repeater answers it, MeshTender will remember that it runs the fork.")
	} else {
		b.WriteString(" It may not work.")
	}
	return b.String()
}

// firmwareStatus is the console status pushed when a reply changes what is
// known about the repeater's firmware: its state ("firmware-jhuebert" or
// "firmware-mainline") lets the page update its command list, and its message
// is the log line the user sees.
func firmwareStatus(family string) (state, message string) {
	if family == store.FirmwareJhuebert {
		return "firmware-jhuebert", "This repeater runs the jhuebert fork, so MeshTender will list the fork's commands for it from now on."
	}
	return "firmware-mainline", `This repeater answered "Unknown command", so it isn't running the jhuebert fork. MeshTender will stop listing the fork's commands for it.`
}

// hasForkCommands reports whether any of cmds needs the jhuebert fork, so the
// command list knows whether it needs the legend for the dot marking them.
func hasForkCommands(cmds []*store.Command) bool {
	for _, c := range cmds {
		if c.Firmware == store.FirmwareJhuebert {
			return true
		}
	}
	return false
}
