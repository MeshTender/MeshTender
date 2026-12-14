package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/hardware"

	"github.com/MeshTender/MeshTender/internal/ingest"
	"github.com/MeshTender/MeshTender/internal/mesh"
	"github.com/MeshTender/MeshTender/internal/relay"
	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/web"
	"github.com/MeshTender/MeshTender/internal/wsbridge"
)

const (
	consoleIdleTimeout = 5 * time.Minute
	// consoleEndTimeout bounds the deferred EndConsoleSession stamp that runs when
	// a console handler returns (including on shutdown drain). It uses a fresh
	// background context — the session context is already canceled by then — so
	// the stamp still lands. WSDrainTimeout MUST exceed this (plus unwind slack) or
	// the drain gives up before the stamp completes and the session is orphaned as
	// "in progress" forever (see TestDrainWebSockets).
	consoleEndTimeout = 5 * time.Second
	// maxCommandLen bounds a single CLI command; MeshCore commands are short and
	// a LoRa frame is tiny, so anything longer is malformed/abusive.
	maxCommandLen = 200
	// sendInterval is the minimum spacing between our LoRa transmissions, so a
	// user can't flood the shared mesh through their modem.
	sendInterval = time.Second
)

// commandPrefix is the literal leading part of a catalog template (before any
// "<arg>"), e.g. "set tx <0-22>" → "set tx".
func commandPrefix(template string) string {
	if i := strings.Index(template, "<"); i >= 0 {
		template = template[:i]
	}
	return strings.TrimSpace(template)
}

// arityVariadic marks a command that accepts any number of arguments (e.g. a
// rest-of-line free-text arg like "set name <text>", or "region def …").
const arityVariadic = -1

// resolveCommand maps typed CLI text to the exact catalog command the firmware
// would run; see resolveCommandText, which also returns the text to send. It
// returns nil when no command matches — callers MUST treat nil as "deny".
func resolveCommand(typed string, catalog []*store.Command) *store.Command {
	c, _ := resolveCommandText(typed, catalog)
	return c
}

// resolveCommandText maps typed CLI text to the exact catalog command the
// firmware would run, matched by command TOKEN and argument count (arity), and
// returns the canonical text to transmit in its place. It returns a nil command
// when nothing matches — callers MUST treat nil as "deny", never as "send
// anyway".
//
// Security model: authorization is by the exact (token, arity) tuple, never a
// loose prefix. A command's token is the literal words before its first "<arg>"
// (e.g. "set tx", "region put", "setperm"); arity is the count of remaining
// words, or -1 for variadic. The firmware runs exactly one command per message —
// no ';'/newline chaining — and overloads commands by argument count (e.g.
// `region put <name>` vs `region put <name> <parent>`). The longest matching
// token wins ("region put" over "region"), so a shorter command can't shadow a
// more specific one. Args themselves are not constrained — granting a command
// grants all of its argument values.
//
// Words are counted with the command's own tokenizer (store.Command.Tokenizer),
// because the firmware has two: upstream splits on bare spaces, while the
// jhuebert fork's commands group "quoted words" and strip the quotes. Counting
// the wrong way lets `radio2 "off"` pass as a one-argument preset while the
// device runs `off`.
//
// The canonical text is what makes the count binding: the firmware's own
// parsers split on EACH space (a double space is an empty word to
// Utils::parseTextParts), so sending the text as typed could still be read with
// different words than we authorized — `region put  a` would reach the device
// as a put with an empty name under parent `a`. Sending the words we counted,
// re-joined with single spaces, leaves the device nothing to read differently.
func resolveCommandText(typed string, catalog []*store.Command) (*store.Command, string) {
	plain := strings.Fields(typed)
	quoted, quotedOK := quotedWords(typed)
	var best *store.Command
	var bestWords []string
	bestTokenLen := -1
	for _, c := range catalog {
		words := plain
		if c.Tokenizer == store.TokenizerQuoted {
			if !quotedOK {
				continue // unbalanced quotes: the firmware refuses the line
			}
			words = quoted
		}
		token := strings.Fields(commandPrefix(c.Template))
		if len(token) == 0 || len(token) > len(words) {
			continue
		}
		if !slices.Equal(words[:len(token)], token) {
			continue
		}
		argc := len(words) - len(token)
		if c.Arity != arityVariadic && argc != c.Arity {
			continue
		}
		if len(token) > bestTokenLen {
			best, bestWords, bestTokenLen = c, words, len(token)
		}
	}
	if best == nil {
		return nil, ""
	}
	return best, canonicalCommandText(typed, best, bestWords, bestTokenLen)
}

// canonicalCommandText rebuilds the text to send for a resolved command from
// the words it was matched on (see resolveCommandText).
//
// A quoted-tokenizer command is re-serialized word by word, quoting a word only
// when it holds a space or is empty, so the fork's nextToken reads back exactly
// these words. A plain fixed-arity command is its words joined by single spaces.
// A plain variadic command keeps its argument text as typed (it is free text —
// a name, a password, a region definition — and no count rides on it): only the
// gap after the command words is reduced to one space, and a tail of nothing but
// spaces is kept as a single space, because upstream reads `set guest.password `
// (trailing space) as "clear it".
func canonicalCommandText(typed string, c *store.Command, words []string, tokenLen int) string {
	if c.Tokenizer == store.TokenizerQuoted {
		out := make([]string, len(words))
		for i, w := range words {
			if w == "" || strings.Contains(w, " ") {
				w = `"` + w + `"`
			}
			out[i] = w
		}
		return strings.Join(out, " ")
	}
	if c.Arity != arityVariadic {
		return strings.Join(words, " ")
	}
	text := strings.Join(words[:tokenLen], " ")
	rest := afterWords(typed, tokenLen)
	switch trimmed := strings.TrimLeftFunc(rest, unicode.IsSpace); {
	case trimmed != "":
		return text + " " + trimmed
	case rest != "":
		return text + " "
	default:
		return text
	}
}

// afterWords returns s after its first n words, split as strings.Fields splits
// them (so it agrees with the plain tokenizer), starting at the whitespace that
// follows the n-th word.
func afterWords(s string, n int) string {
	i := 0
	for ; n > 0; n-- {
		for i < len(s) {
			r, size := utf8.DecodeRuneInString(s[i:])
			if !unicode.IsSpace(r) {
				break
			}
			i += size
		}
		for i < len(s) {
			r, size := utf8.DecodeRuneInString(s[i:])
			if unicode.IsSpace(r) {
				break
			}
			i += size
		}
	}
	return s[i:]
}

// quotedWords splits s the way the jhuebert fork's CLI does (CliUtil.h
// nextToken + cliQuotesBalanced): words are separated by runs of spaces (only
// ' '), a double quote toggles a quoted span in which spaces are part of the
// word, and the quote characters themselves are dropped wherever they appear —
// `cl"ear"` is `clear`, and `""` is one empty word. An odd number of quotes is
// refused by the firmware, so it reports ok=false.
func quotedWords(s string) (words []string, ok bool) {
	if strings.Count(s, `"`)%2 != 0 {
		return nil, false
	}
	i := 0
	for {
		for i < len(s) && s[i] == ' ' {
			i++
		}
		if i == len(s) {
			return words, true
		}
		var w strings.Builder
		inQuote := false
		for ; i < len(s); i++ {
			ch := s[i]
			if ch == '"' {
				inQuote = !inQuote
				continue
			}
			if ch == ' ' && !inQuote {
				break
			}
			w.WriteByte(ch)
		}
		words = append(words, w.String())
	}
}

// validCommandText reports whether s is a single line of printable text — the
// only shape a CLI command can legitimately take. Rejecting control characters
// (newlines especially) is defense in depth: the firmware runs one command per
// message today, but we never want to forward bytes that could split or be
// re-interpreted, and it keeps the command log/echo clean.
func validCommandText(s string) bool {
	if strings.TrimSpace(s) == "" || len(s) > maxCommandLen {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// allowedCommands returns the catalog commands the user may run on the repeater.
// It filters the catalog by store.ListSendableCommandIDs — the same authorization
// query the runtime gate (store.CanSendCommand) uses — so the sidebar list can
// never disagree with what the user is actually permitted to send. This covers
// owners, stewards, share grants, AND org participation (an org admin/member with
// access via a shared org previously got an empty sidebar despite being able to
// run commands).
func (s *Handlers) allowedCommands(ctx context.Context, rep *store.Repeater, userID int64, catalog []*store.Command) []*store.Command {
	ids, err := s.Store.ListSendableCommandIDs(ctx, userID, rep.ID)
	if err != nil {
		return nil
	}
	allowed := make(map[int64]bool, len(ids))
	for _, id := range ids {
		allowed[id] = true
	}
	var out []*store.Command
	for _, c := range catalog {
		if allowed[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// locationCommandKeys are the catalog commands the console's "Fetch location"
// action transmits. The button is a shortcut for running these two, not a way
// around the permission model: it is authorized and audited exactly as though the
// user had typed them, so a person who may not run "get lat" cannot cause one to
// be transmitted by clicking instead.
var locationCommandKeys = [2]string{"get.lat", "get.lon"}

// locationCommands resolves the pair from the catalog. ok is false if either is
// missing — the catalog is data, so a row can be retired, and a fetch that can't
// name the commands it sends can't audit them either.
func locationCommands(catalog []*store.Command) (lat, lon *store.Command, ok bool) {
	for _, c := range catalog {
		switch c.Key {
		case locationCommandKeys[0]:
			lat = c
		case locationCommandKeys[1]:
			lon = c
		}
	}
	return lat, lon, lat != nil && lon != nil
}

// canFetchLocation reports whether every location command is in the user's
// allowed set, which is what decides whether the console offers the button. The
// server checks again before sending (see fetchLocation) — this only keeps the UI
// from advertising an action that would be refused.
func canFetchLocation(allowed []*store.Command) bool {
	have := 0
	for _, c := range allowed {
		for _, key := range locationCommandKeys {
			if c.Key == key {
				have++
			}
		}
	}
	return have == len(locationCommandKeys)
}

// pageConfigure is a repeater's Configure tab: one connection to it (a USB
// cable or a KISS modem), a console, and the panes that feed it — the commands
// this user may send, the organization configuration, and (owner only) the
// history of what's been sent over the air. ?pane= picks the pane shown first.
func (s *Handlers) pageConfigure(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	uid := s.Auth.CurrentUserID(ctx)
	rep, id, ok := s.requireRepeaterAccess(w, r)
	if !ok {
		return
	}
	isOwner := !rep.Shared
	catalog, err := s.Store.ListCommands(ctx)
	if err != nil {
		s.ServerError(w, r, "could not load commands", err)
		return
	}
	allowed := s.allowedCommands(ctx, rep, uid, catalog)
	sort.Slice(allowed, func(i, j int) bool { return allowed[i].Template < allowed[j].Template })
	configOrgs, err := s.Store.ListRepeaterConfigOrgs(ctx, id)
	if err != nil {
		s.ServerError(w, r, "could not load organizations", err)
		return
	}
	pane := r.URL.Query().Get("pane")
	switch pane {
	case "commands", "configuration":
	case "history":
		if !isOwner {
			pane = "commands"
		}
	default:
		pane = "commands"
	}
	// The observers this user can send through are offered alongside the USB
	// cable and the KISS modem; the page adds the chosen one to the console's
	// WebSocket as ?via= (see wsConsole). ?via= on the page preselects one, if
	// it's on the list.
	observers, err := s.Store.ListRelayObservers(ctx, uid)
	if err != nil {
		s.ServerError(w, r, "could not load observers", err)
		return
	}
	via, _ := normalizePublicKey(r.URL.Query().Get("via"))
	if !slices.ContainsFunc(observers, func(o store.RelayObserver) bool { return o.PublicKeyHex == via }) {
		via = ""
	}
	debug := r.URL.Query().Get("debug") == "1"
	// The regions of the repeater's orgs are suggested for scoping floods, and
	// the one an org recommends as its default scope is preselected: a mesh
	// that drops unscoped floods would drop an unscoped login. Private ($)
	// regions can't be used: their key isn't derived from the name.
	regionNames, err := s.Store.ListRepeaterRegionNames(ctx, id)
	if err != nil {
		s.ServerError(w, r, "could not load regions", err)
		return
	}
	var scopeRegions []store.RegionName
	var defaultScope string
	for _, rn := range regionNames {
		if strings.HasPrefix(rn.Token, "$") {
			continue
		}
		scopeRegions = append(scopeRegions, rn)
		if rn.DefaultScope && defaultScope == "" {
			defaultScope = rn.Token
		}
	}
	data := map[string]any{
		"Repeater":         rep,
		"Nav":              web.RepeaterNav(rep, isOwner, "configure"),
		"IsOwner":          isOwner,
		"Pane":             pane,
		"Commands":         allowed,
		"CommandGroups":    groupCatalog(allowed),
		"HasForkCommands":  hasForkCommands(allowed),
		"Firmware":         rep.FirmwareFamily,
		"CanFetchLocation": canFetchLocation(allowed),
		"ShowConfig":       len(configOrgs) > 0,
		"Debug":            debug,
		"Observers":        observers,
		"ScopeRegions":     scopeRegions,
		"DefaultScope":     defaultScope,
		"Via":              via,
	}
	if isOwner {
		sessions, hasMore, err := s.Store.ListCommandLogSessionsPage(ctx, id, decodeLogCursor(r.URL.Query().Get("before")))
		if err != nil {
			s.ServerError(w, r, "could not load history", err)
			return
		}
		data["Sessions"] = sessions
		if hasMore && len(sessions) > 0 {
			last := sessions[len(sessions)-1]
			data["NextBefore"] = encodeLogCursor(last.StartedAt, last.ID)
		}
	}
	s.Render(w, r, "configure.html", data)
}

// redirectToConfigure sends an old page's URL (the console, the Configuration
// and Activity tabs) to the Configure tab, opening pane if given and keeping the
// query (?debug=, ?before=).
func (s *Handlers) redirectToConfigure(pane string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if pane != "" {
			q.Set("pane", pane)
		}
		target := "/repeaters/" + repeaterParam(r) + "/configure"
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently) //nolint:gosec // G710: local path
	}
}

// wsConsole runs an interactive command session over the modem bridge.
func (s *Handlers) wsConsole(w http.ResponseWriter, r *http.Request) {
	uid := s.Auth.CurrentUserID(r.Context())
	id, ok := s.repeaterID(r)
	if !ok {
		s.NotFound(w, r)
		return
	}
	rep, err := s.Store.GetRepeaterForUser(r.Context(), uid, id)
	if err != nil {
		http.Error(w, "no access", http.StatusForbidden)
		return
	}
	repeaterID, err := meshcore.NewIdentityFromHex(rep.PublicKeyHex)
	if err != nil {
		s.ServerError(w, r, "stored repeater key invalid", err)
		return
	}
	catalog, err := s.Store.ListCommands(r.Context())
	if err != nil {
		s.ServerError(w, r, "could not load commands", err)
		return
	}

	// ?via=<observer key> sends through that observer (internal/relay) instead
	// of a KISS modem in the browser.
	via := r.URL.Query().Get("via")
	var viaKey string
	if via != "" {
		if viaKey, ok = normalizePublicKey(via); !ok {
			http.Error(w, "invalid observer key", http.StatusBadRequest)
			return
		}
	}

	var sess *modemSession
	if viaKey != "" {
		sess, ok = s.openPageSession(w, r, consoleIdleTimeout)
	} else {
		sess, ok = s.openModemSession(w, r, consoleIdleTimeout, hardware.WithTxFlowControl(0))
	}
	if !ok {
		return
	}
	defer sess.Close()
	ctx, bridge, modem := sess.Ctx, sess.Bridge, sess.Modem
	server := s.Identity.Local()

	// All commands go through one exchanger: rate-limited, monotonic timestamps,
	// automatic retry of lost packets. It sends through link, which is the modem
	// or, once dialed, the relay.
	var link mesh.Sender
	if modem != nil {
		link = modem
	}
	// tracker sees every packet the session sends and hears: through its own
	// modem or relay, and through every other observer (the replica's heard
	// hub). It hands each reply to the exchanger once.
	tracker := &heardTracker{server: server.Identity, via: viaKey}
	ex := mesh.NewExchanger(senderFunc(func(pkt []byte) error {
		tracker.noteSent(pkt)
		return link.SendData(pkt)
	}), server, repeaterID, sendInterval, perTryReply, maxSendTries)
	tracker.ex = ex
	userPathSet, ok := applyUserRoute(ex, r, bridge)
	if !ok {
		return
	}
	debug := r.URL.Query().Get("debug") == "1"
	if debug {
		tracker.debug = func(msg string) { _ = bridge.Status("debug", msg) }
	}
	if modem != nil {
		modem.SetDataHandler(func(data []byte, _ float32, _ int8, _ bool) {
			tracker.feed(data, "")
		})
	}
	heard, stopHeard := s.heard.subscribe()
	defer stopHeard()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-heard:
				tracker.heard(p)
			}
		}
	}()
	if modem != nil && debug {
		// Dump every inbound KISS frame as hex so we can see exactly what the modem
		// reports back (e.g. whether the repeater replies at all).
		bridge.SetObserver(func(f *hardware.KissFrame) {
			_ = bridge.Status("debug", fmt.Sprintf("rx frame cmd=0x%02x len=%d data=%x", f.Command, len(f.Data), f.Data))
		})
	}

	// Group this connection's commands into a session (required for logging).
	sessionID, err := s.Store.StartConsoleSession(ctx, id, uid)
	if err != nil {
		web.LogError(r, "console: start session", err, "repeater_id", id)
		_ = bridge.Status("error", "could not start session")
		return
	}
	defer func() {
		endCtx, c := context.WithTimeout(context.Background(), consoleEndTimeout)
		defer c()
		_ = s.Store.EndConsoleSession(endCtx, sessionID)
	}()

	// relayLost ends the session if the relay's broker connection drops; it
	// stays nil (never ready) for a modem session.
	var relayLost <-chan struct{}
	var cr *consoleRelay
	if modem == nil {
		sess.Start()
		if !sess.WaitReady() {
			return
		}
		// The observer is already on the mesh's channel, so there's no radio to
		// tune: connect to the broker it shares with MeshTender.
		_ = bridge.Status("info", "Connecting to the observer…")
		cr, err = s.dialConsoleRelay(ctx, uid, viaKey, debug, func(raw []byte) { tracker.feed(raw, "") }, bridge)
		switch {
		case errors.Is(err, errRelayNotAllowed):
			_ = bridge.Status("error", "You can only send through an observer that an organization you administer has approved and that can relay for MeshTender, and that organization needs an MQTT broker set up.")
			return
		case err != nil:
			web.LogError(r, "console: relay dial", err, "repeater_id", id)
			msg := ingest.CategoryMessage(ingest.Category(err))
			if ingest.Category(err) == ingest.CategorySubscribe {
				msg = "Connected, but the broker refused MeshTender's subscription to the observer's packets or its meshtender/v1/…/txresult topic. Check the account's read access."
			}
			_ = bridge.Status("error", "Couldn't reach the observer: "+msg)
			return
		}
		defer cr.Close()
		link, relayLost = cr, cr.Lost()
	} else {
		if err := modem.Connect(ctx); err != nil {
			// The user's own local modem — keep the detail for troubleshooting, and log
			// it so operators see connection failures.
			web.LogError(r, "console: modem connect", err, "repeater_id", id)
			_ = bridge.Status("error", "modem connect: "+err.Error())
			return
		}

		sess.Start()
		if !sess.WaitReady() {
			return
		}

		// Tune the modem to the repeater's channel.
		_ = bridge.Status("info", "Tuning radio…")
		if err := modem.SetRadio(&hardware.RadioConfig{
			FreqHz: uint32(rep.RadioFreqHz), //nolint:gosec // G115: radio config value is bounded (preset-constrained)
			BwHz:   uint32(rep.RadioBwHz),   //nolint:gosec // G115: radio config value is bounded (preset-constrained)
			SF:     uint8(rep.RadioSF),      //nolint:gosec // G115: radio config value is bounded (preset-constrained)
			CR:     uint8(rep.RadioCR),      //nolint:gosec // G115: radio config value is bounded (preset-constrained)
		}); err != nil {
			web.LogError(r, "console: set radio", err, "repeater_id", id)
			_ = bridge.Status("error", "set radio: "+err.Error())
			return
		}
	}
	// unanswered reports a relay whose observer has never reported on a frame,
	// so a missing reply can be blamed on the right thing.
	unanswered := func() bool { return cr != nil && !cr.answered.Load() }

	// Establish the session (flood) and learn the route home so commands can use
	// direct routing. If login gets no reply we proceed anyway — the repeater may
	// still have us cached as an admin client from an earlier session.
	_ = bridge.Status("info", "Establishing session…")
	tracker.begin()
	lr, err := ex.Login(ctx, "", func(attempt, max int) {
		if attempt > 1 {
			_ = bridge.Status("info", fmt.Sprintf("No reply yet — retrying (%d/%d)…", attempt, max))
		}
	})
	tracker.reportLater(ctx, tracker.end(), "login", bridge)
	switch {
	case errors.Is(err, mesh.ErrNoReply):
		_ = bridge.Status("warning", "Couldn't reach the repeater to establish a session — commands will still be attempted (flood), but may not work if it doesn't recognize MeshTender.")
		if unanswered() {
			_ = bridge.Status("warning", relayNoReplyHint)
		}
	case err != nil:
		if errors.Is(err, relay.ErrClosed) {
			_ = bridge.Status("error", relayLostMessage)
		}
		return // context canceled, or the relay dropped
	default:
		if userPathSet {
			reportPathOutcome(bridge, lr)
		}
		// A successful login proves we reached the repeater, so connecting the console
		// IS how a repeater becomes confirmed — for guest access too, which records the
		// access level. This is cheap (no extra
		// packets). Fetching the location is deferred to an explicit "getloc" request
		// so a plain console session doesn't pay for a location round-trip it doesn't
		// need; the page offers a "Fetch location" button that sends it.
		if err := s.Store.SetRepeaterConfirmed(ctx, id, uid, lr.IsAdmin, int16(lr.Permissions)); err != nil {
			web.LogError(r, "console: save confirmation", err, "repeater_id", id)
		} else if lr.IsAdmin {
			_ = bridge.Status("confirmed", "Repeater confirmed with admin access. ✓")
		} else {
			// Guests can't run CLI commands, so say so rather than leaving the user to
			// discover it one refused command at a time.
			_ = bridge.Status("warning", fmt.Sprintf("Repeater reached, but MeshTender only has GUEST access (permissions=%d). Guest is open to anyone with a blank password, so MeshTender can't administer this repeater — re-run `%s` to grant admin.", lr.Permissions, s.Identity.SetPermCommand()))
		}
	}
	// "ready" is what the page waits for before offering the command box.
	_ = bridge.Status("ready", "Connected. Ready for commands.")

	// permitted reports whether this user may send cmd on this repeater, using the
	// one authorization query the sidebar is also built from. An error is treated as
	// a refusal: a permission check that didn't run hasn't granted anything.
	permitted := func(cmd *store.Command, text string) bool {
		ok, err := s.Store.CanSendCommand(ctx, uid, id, cmd.ID)
		if err != nil {
			web.LogError(r, "console: permission check", err, "repeater_id", id, "command_id", cmd.ID)
			_ = bridge.Status("error", "permission check failed")
			return false
		}
		if !ok {
			_ = bridge.Status("denied", "Not permitted: "+text)
		}
		return ok
	}

	// logBeforeSend records a command in the audit log BEFORE it is transmitted, and
	// reports whether sending may proceed. If the log write fails the command must
	// not go out: an unlogged command on a shared repeater is worse than a refused
	// one, because the owner can't see it happened. Every path that transmits to the
	// repeater goes through here — typed commands and the "Fetch location" button
	// alike — so there is one place that invariant lives.
	logBeforeSend := func(text string, cmd *store.Command) (int64, bool) {
		logID, err := s.Store.LogCommand(ctx, id, uid, sessionID, cmd.ID, text)
		if err != nil {
			web.LogError(r, "console: log command", err, "repeater_id", id, "command_id", cmd.ID)
			_ = bridge.Status("error", "Could not record the command — not sending it. Please try again.")
			return 0, false
		}
		return logID, true
	}

	markReply := func(logID int64, reply string) {
		if logID == 0 {
			return
		}
		if err := s.Store.MarkCommandReply(ctx, logID, reply); err != nil {
			web.LogError(r, "console: mark command reply", err, "log_id", logID)
		}
	}

	// firmware is what this session knows of the repeater's firmware family,
	// kept current as replies arrive (see console_firmware.go). The command
	// loop is sequential, so no locking is needed.
	firmware := rep.FirmwareFamily

	runCommand := func(text string) {
		sess.ResetIdle()
		if !validCommandText(text) {
			_ = bridge.Status("denied", "Invalid command.")
			return
		}
		cmd, canonical := resolveCommandText(text, catalog)
		if cmd == nil {
			_ = bridge.Status("denied", "Unknown command: "+text)
			return
		}
		if !permitted(cmd, text) {
			return
		}
		// From here on the canonical form is what we log and transmit: it is
		// the exact words authorization counted (see resolveCommandText).
		text = canonical

		logID, ok := logBeforeSend(text, cmd)
		if !ok {
			return
		}
		if warn := forkCommandWarning(cmd, firmware); warn != "" {
			_ = bridge.Status("warning", warn)
		}

		tracker.begin()
		reply, err := ex.Command(ctx, text, func(attempt, max int) {
			if attempt == 1 {
				_ = bridge.Status("sent", "→ "+text)
			} else {
				_ = bridge.Status("info", fmt.Sprintf("no reply — retrying (%d/%d)…", attempt, max))
			}
		})
		tracker.reportLater(ctx, tracker.end(), "command", bridge)
		switch {
		case err == nil:
			markReply(logID, reply)
			_ = bridge.Status("reply", reply)
			// A "get lat"/"get lon" the user ran themselves carries the repeater's
			// current coordinate — capture it so the stored location tracks what the
			// device reports, without a separate fetch. Keyed on the resolved catalog
			// token (not raw text) so only these two commands trigger it.
			s.storeCoordFromReply(ctx, r, cmd, reply, id, bridge)
			if family, ok := firmwareEvidence(cmd, reply); ok {
				changed, err := s.Store.SetRepeaterFirmware(ctx, id, family)
				if err != nil {
					web.LogError(r, "console: record firmware", err, "repeater_id", id)
				} else {
					firmware = family
					if changed {
						_ = bridge.Status(firmwareStatus(family))
					}
				}
			}
		case errors.Is(err, mesh.ErrNoReply):
			_ = bridge.Status("noreply", "No reply received after several tries — the command may still have run.")
			if unanswered() {
				_ = bridge.Status("warning", relayNoReplyHint)
			}
		default:
			// context canceled or a build/transmit error; a dropped relay is
			// reported by the loop below.
		}
	}

	// fetchLocation serves the "Fetch location" button. It reads the repeater's
	// coordinates by transmitting real "get lat"/"get lon" commands, so it is
	// authorized and audited exactly as typing them would be — the button saves the
	// user two round-trips of typing, it does not grant anything extra. Both
	// commands are required: a caller permitted to read only one coordinate would
	// otherwise half-fetch a location.
	fetchLocation := func() {
		latCmd, lonCmd, ok := locationCommands(catalog)
		if !ok {
			_ = bridge.Status("error", "The command catalog has no location commands, so the location can't be read.")
			return
		}
		for _, c := range []*store.Command{latCmd, lonCmd} {
			if !permitted(c, c.Template) {
				return
			}
		}
		audit := locationAudit{
			before: func(text string) (int64, bool) {
				cmd := latCmd
				if text == lonCmd.Template {
					cmd = lonCmd
				}
				return logBeforeSend(text, cmd)
			},
			after: markReply,
		}
		if _, _, ok := s.fetchAndStoreLocation(ctx, r, ex, bridge, id, false, audit); ok {
			_ = bridge.Status("location", "Location updated from the repeater.")
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-relayLost:
			_ = bridge.Status("error", relayLostMessage)
			return
		case msg := <-sess.Messages():
			switch msg.Type {
			case "cmd":
				runCommand(msg.Text)
			case "getloc":
				// Handled in the same loop as commands so it never drives the
				// exchanger concurrently with a command. Emits a "location" status on
				// success so an open config panel refreshes its region commands.
				sess.ResetIdle()
				fetchLocation()
			}
		}
	}
}

// storeCoordFromReply persists the coordinate reported by a "get lat"/"get lon"
// command the user ran directly in the console, so the stored location tracks
// what the device reports without a separate fetch. It matches on the resolved
// catalog token (not the raw typed text) so only those two commands trigger it,
// and no-ops for any other command or an unparseable reply. A single "get lat"
// updates only the latitude — SetRepeaterLatitude/Longitude write one column so
// reading one coordinate never clobbers the other. On success it emits a
// "location" status so an open config panel refreshes its region commands.
func (s *Handlers) storeCoordFromReply(ctx context.Context, r *http.Request, cmd *store.Command, reply string, id int64, bridge *wsbridge.Conn) {
	value, ok := parseLocationFloat(reply)
	if !ok {
		return
	}
	var update func(context.Context, int64, float64) error
	switch commandPrefix(cmd.Template) {
	case "get lat":
		update = s.Store.SetRepeaterLatitude
	case "get lon":
		update = s.Store.SetRepeaterLongitude
	default:
		return
	}
	if err := update(ctx, id, value); err != nil {
		web.LogError(r, "console: store coordinate", err, "repeater_id", id, "command_id", cmd.ID)
		return
	}
	_ = bridge.Status("location", "Location updated from the repeater.")
}
