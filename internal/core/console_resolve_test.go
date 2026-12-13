package core

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/MeshTender/MeshTender/internal/store"
)

// cmd builds a catalog entry; resolveCommand only reads Template and Arity, and
// Key is carried for readable assertions.
func cmd(key, template string, arity int) *store.Command {
	return &store.Command{Key: key, Template: template, Arity: arity, Tokenizer: store.TokenizerPlain}
}

// qcmd builds a catalog entry for a jhuebert-fork command, whose firmware
// parser groups "quoted words" (store.TokenizerQuoted).
func qcmd(key, template string, arity int) *store.Command {
	c := cmd(key, template, arity)
	c.Tokenizer = store.TokenizerQuoted
	return c
}

// resolveTestCatalog mirrors the real catalog's tricky cases: overloaded tokens
// (region put), prefix-related tokens (region vs region get/put),
// dotted sub-keys (set flood.max vs set flood.max.advert), comma-arg commands
// (set radio = one token), and variadic free-text (set name).
func resolveTestCatalog() []*store.Command {
	return []*store.Command{
		cmd("ver", "ver", 0),
		cmd("advert", "advert", 0),
		cmd("advert.zerohop", "advert.zerohop", 0),
		cmd("erase", "erase", 0),
		cmd("setperm.set", "setperm <pubkey> <level>", 2),
		cmd("set.tx", "set tx <0-22>", 1),
		cmd("set.radio", "set radio <f,bw,sf,cr>", 1),
		cmd("set.name", "set name <text>", arityVariadic),
		cmd("set.flood_max", "set flood.max <n>", 1),
		cmd("set.flood_max_advert", "set flood.max.advert <n>", 1),
		cmd("region", "region", 0),
		cmd("region.get", "region get <name>", 1),
		cmd("region.put_root", "region put <name>", 1),
		cmd("region.put_sub", "region put <name> <parent>", 2),
		cmd("region.def", "region def <tokens>", arityVariadic),
		cmd("region.home_get", "region home", 0),
		cmd("region.home_set", "region home <name>", 1),
	}
}

func TestResolveCommand(t *testing.T) {
	t.Parallel()
	cat := resolveTestCatalog()
	cases := []struct {
		typed, want string // want == "" means must be denied (nil)
	}{
		// Exact no-arg commands; extra tokens must NOT be swallowed.
		{"ver", "ver"},
		{"ver extra", ""},
		{"advert", "advert"},
		{"advert.zerohop", "advert.zerohop"},
		{"advert evil", ""}, // no args allowed on a 0-arity command
		{"erase", "erase"},

		// setperm takes exactly a key and a level; anything else is denied.
		{"setperm KEY 3", "setperm.set"},
		{"setperm KEY", ""},
		{"setperm KEY 3 junk", ""},
		{"setperm", ""},

		// Single-arg vs missing/extra args.
		{"set tx 20", "set.tx"},
		{"set tx", ""},
		{"set tx 20 30", ""},

		// Comma-arg radio is ONE whitespace token (arity 1); space form is denied
		// (the firmware parses it comma-separated, so the space form is invalid).
		{"set radio 868,250,11,5", "set.radio"},
		{"set radio 868 250 11 5", ""},

		// Variadic free-text takes any number of trailing tokens.
		{"set name My Cool Repeater", "set.name"},
		{"set name", "set.name"},

		// Dotted sub-keys are distinct words — no prefix collision.
		{"set flood.max 5", "set.flood_max"},
		{"set flood.max.advert 5", "set.flood_max_advert"},

		// region: bare is a 0-arg read; "region <unknown>" must be DENIED rather
		// than falling through to the bare read (the catch-all bug this prevents).
		{"region", "region"},
		{"region foo", ""},
		{"region get EU", "region.get"},
		{"region get", ""},

		// Longest token wins: "region put" over "region"; arity picks root vs sub.
		{"region put EU", "region.put_root"},
		{"region put EU NA", "region.put_sub"},
		{"region put EU NA X", ""},
		{"region def A B C", "region.def"},

		// Optional-arg get/set split by arity.
		{"region home", "region.home_get"},
		{"region home EU", "region.home_set"},

		// Whitespace is normalized.
		{"setperm   KEY   3", "setperm.set"},
		{"  set tx 20  ", "set.tx"},

		// Total nonsense.
		{"totally bogus", ""},
		{"", ""},
	}
	for _, tc := range cases {
		got := resolveCommand(tc.typed, cat)
		gotKey := ""
		if got != nil {
			gotKey = got.Key
		}
		if gotKey != tc.want {
			t.Errorf("resolveCommand(%q) = %q, want %q", tc.typed, gotKey, tc.want)
		}
	}
}

// TestResolveCommandText pins both tokenizers and the canonical text the
// console transmits in place of what was typed. Each case is checked against
// the firmware parser it mirrors: upstream splits on bare spaces with quotes as
// ordinary characters (CommonCLI.cpp takeToken, Utils::parseTextParts), the
// jhuebert fork's commands use CliUtil.h nextToken (quotes group words and are
// stripped; an odd count is refused).
func TestResolveCommandText(t *testing.T) {
	t.Parallel()
	cat := append(resolveTestCatalog(),
		cmd("guest.password", "set guest.password <pw>", arityVariadic),
		qcmd("radio2", "radio2", 0),
		qcmd("radio2.off", "radio2 off", 0),
		qcmd("radio2.preset", "radio2 <preset>", 1),
		qcmd("filter.list", "filter list", 0),
		qcmd("filter.clear", "filter clear", 0),
		qcmd("filter.chan_del", "filter chan del <name>", 1),
		qcmd("filter.chan_add_psk", "filter chan add <name> <psk>", 2),
		qcmd("filter.add", "filter add <conditions>", arityVariadic),
	)
	for _, tc := range []struct {
		typed, want, text string // want == "" means denied
	}{
		// Upstream: a double space is an empty word to parseTextParts, so the
		// raw text `region put  a` would reach the device as a put with an
		// empty name under parent `a`. We send the words we counted.
		{"region put  EU", "region.put_root", "region put EU"},
		{"  setperm   KEY   3  ", "setperm.set", "setperm KEY 3"},
		{"set tx\u00a020", "set.tx", "set tx 20"}, // the firmware splits on ' ' only

		// Upstream quotes are literal characters in the word they touch.
		{`region def "na ny wny"`, "region.def", `region def "na ny wny"`},
		{`region get "EU"`, "region.get", `region get "EU"`},
		{`region get "E U"`, "", ""}, // two words to upstream: no such form
		{`region get "EU`, "region.get", `region get "EU`},

		// Upstream variadic free text keeps its spacing, but the gap after the
		// command words is one space; a spaces-only tail stays one space
		// because `set guest.password ` (trailing space) clears the password.
		{"set name   My  Repeater ", "set.name", "set name My  Repeater "},
		{"set guest.password ", "guest.password", "set guest.password "},
		{"set guest.password", "guest.password", "set guest.password"},

		// Fork: quotes group words and are stripped, so `radio2 "off"` is the
		// `off` subcommand — counted as a one-word preset it would have been
		// authorized as one while the device turned radio2 off.
		{`radio2 "off"`, "radio2.off", "radio2 off"},
		{"radio2 915.0,250,10,5", "radio2.preset", "radio2 915.0,250,10,5"},
		{`radio2 "915.0,250,10,5"`, "radio2.preset", "radio2 915.0,250,10,5"},
		{`filter cl"ear"`, "filter.clear", "filter clear"},
		{`"filter" list`, "filter.list", "filter list"},
		{"filter   list", "filter.list", "filter list"},

		// Fork: a quoted name with spaces is ONE argument, and is re-quoted
		// so the device reads the same single word back.
		{`filter chan del "My Chan"`, "filter.chan_del", `filter chan del "My Chan"`},
		{`filter chan del My" "Chan`, "filter.chan_del", `filter chan del "My Chan"`},
		{`filter chan del ""`, "filter.chan_del", `filter chan del ""`},
		{`filter chan del My Chan`, "", ""},
		{`filter chan add "My Chan" 00112233445566778899aabbccddeeff`, "filter.chan_add_psk",
			`filter chan add "My Chan" 00112233445566778899aabbccddeeff`},
		{`filter add text="^RX  in place" type=txt`, "filter.add", `filter add "text=^RX  in place" type=txt`},

		// Fork: an odd number of quotes is refused by the firmware outright.
		{`filter chan del "My Chan`, "", ""},
		{`radio2 "off`, "", ""},
	} {
		got, text := resolveCommandText(tc.typed, cat)
		gk := ""
		if got != nil {
			gk = got.Key
		}
		if gk != tc.want || text != tc.text {
			t.Errorf("resolveCommandText(%q) = %q, %q; want %q, %q", tc.typed, gk, text, tc.want, tc.text)
		}
	}
}

// TestQuotedWords pins the mirror of the fork's CliUtil.h nextToken.
func TestQuotedWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want []string
		ok   bool
	}{
		{"", nil, true},
		{"   ", nil, true},
		{"a b", []string{"a", "b"}, true},
		{"  a   b  ", []string{"a", "b"}, true},
		{`"a b" c`, []string{"a b", "c"}, true},
		{`a"b c"d e`, []string{"ab cd", "e"}, true},
		{`"" x`, []string{"", "x"}, true},
		{`""""`, []string{""}, true},
		{`"a""b"`, []string{"ab"}, true},
		{"a\tb", []string{"a\tb"}, true}, // only ' ' separates
		{`"a`, nil, false},
		{`a "b" "c`, nil, false},
	} {
		got, ok := quotedWords(tc.in)
		if ok != tc.ok || !slices.Equal(got, tc.want) {
			t.Errorf("quotedWords(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// TestCommandTokenizerConsistent: the firmware picks a command's parser by its
// first word (MyMesh::handleCommand dispatches `filter`, `fleet`, … to the
// fork's handlers and everything else to CommonCLI), so every catalog row that
// shares a first word must share a tokenizer — one row disagreeing would count
// that command's arguments differently from the device. Requires the *_test
// database.
func TestCommandTokenizerConsistent(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	byFirst := map[string]*store.Command{}
	for _, c := range cat {
		if c.Tokenizer != store.TokenizerPlain && c.Tokenizer != store.TokenizerQuoted {
			t.Errorf("command %q has unknown tokenizer %q", c.Key, c.Tokenizer)
			continue
		}
		first := strings.Fields(c.Template)[0]
		if other, seen := byFirst[first]; seen && other.Tokenizer != c.Tokenizer {
			t.Errorf("commands %q (%s) and %q (%s) share first word %q but not a tokenizer",
				other.Key, other.Tokenizer, c.Key, c.Tokenizer, first)
		} else if !seen {
			byFirst[first] = c
		}
	}
}

func TestValidCommandText(t *testing.T) {
	t.Parallel()
	ok := []string{"ver", "set tx 20", "set name My Repeater", "setperm abc 3"}
	for _, s := range ok {
		if !validCommandText(s) {
			t.Errorf("validCommandText(%q) = false, want true", s)
		}
	}
	bad := []string{
		"",
		"   ",
		"ver\nreboot",                        // newline (chaining attempt)
		"ver\rreboot",                        // carriage return
		"set name a\x00b",                    // null
		"cmd\x7f",                            // delete
		strings.Repeat("a", maxCommandLen+1), // too long
	}
	for _, s := range bad {
		if validCommandText(s) {
			t.Errorf("validCommandText(%q) = true, want false", s)
		}
	}
}

// TestCommandFeatureCoverage ensures every catalog command carries a feature and
// a valid operation, and that its feature is listed in featureOrder so it renders
// in a known position (a feature missing from featureOrder still shows, but at
// the end — this catches the Go list drifting from the DB). Requires the *_test
// database. The DB also enforces feature<>” and operation IN (...) via CHECK.
func TestCommandFeatureCoverage(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	validOp := map[string]bool{"read": true, "write": true, "delete": true, "action": true}
	for _, c := range cat {
		if c.Feature == "" {
			t.Errorf("command %q has no feature", c.Key)
		} else if featureRank(c.Feature) == len(featureOrder) {
			t.Errorf("command %q feature %q is not in featureOrder", c.Key, c.Feature)
		}
		if !validOp[c.Operation] {
			t.Errorf("command %q has invalid operation %q", c.Key, c.Operation)
		}
	}
}

// TestResolveCommandRealCatalog enforces, against the actual seeded catalog, the
// two invariants the console parser's safety depends on:
//  1. No two commands share a (token, arity) — resolution is never ambiguous.
//  2. Every fixed-arity command's arity equals its template's "<arg>" count, and
//     each command's own template round-trips back to itself through the parser.
//
// loadRealCatalog migrates the *_test database and returns the seeded catalog,
// skipping the test when the DB isn't configured.
func loadRealCatalog(t *testing.T) []*store.Command {
	t.Helper()
	st, ctx := coreStore(t)
	cat, err := st.ListCommands(ctx)
	if err != nil {
		t.Fatalf("list commands: %v", err)
	}
	if len(cat) == 0 {
		t.Fatal("empty catalog")
	}
	return cat
}

// Requires the *_test database (it runs migrations).
func TestResolveCommandRealCatalog(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	argGroup := regexp.MustCompile(`<[^>]*>`)
	seen := map[string]string{} // (token|arity) -> key
	for _, c := range cat {
		token := commandPrefix(c.Template)
		groups := len(argGroup.FindAllString(c.Template, -1))

		// (1) uniqueness of (token, arity)
		k := fmt.Sprintf("%q|%d", token, c.Arity)
		if other, dup := seen[k]; dup {
			t.Errorf("commands %q and %q share token %q + arity %d (ambiguous)", other, c.Key, token, c.Arity)
		}
		seen[k] = c.Key

		// (2) fixed arity must match the template's arg-group count
		if c.Arity >= 0 && groups != c.Arity {
			t.Errorf("command %q: arity %d but template %q has %d <arg> groups", c.Key, c.Arity, c.Template, groups)
		}

		// (3) the command's own template round-trips back to itself
		n := c.Arity
		if n < 0 {
			n = 1 // variadic: one sample arg
		}
		sample := token
		for i := 0; i < n; i++ {
			sample += " x"
		}
		got := resolveCommand(sample, cat)
		if got == nil || got.Key != c.Key {
			gk := "<nil>"
			if got != nil {
				gk = got.Key
			}
			t.Errorf("round-trip: %q (for %q) resolved to %q", sample, c.Key, gk)
		}
	}
}

// TestResolveFirmware118Commands pins the commands added for MeshCore firmware
// v1.18.0 (migration 0046) against the real catalog, including that `power` and
// `gps diag` don't collide with the neighboring powersaving/poweroff/gps tokens.
// Requires the *_test database.
func TestResolveFirmware118Commands(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	for _, tc := range []struct{ typed, want string }{
		{"power", "power"},
		{"powersaving", "powersaving.status"},
		{"poweroff", "poweroff"},
		{"gps diag", "gps.diag"},
		{"get radio.fem.txgain", "get.radio_fem_txgain"},
		{"set radio.fem.txgain on", "set.radio_fem_txgain"},
		{"set radio.fem.txgain", ""},
	} {
		got := resolveCommand(tc.typed, cat)
		gk := ""
		if got != nil {
			gk = got.Key
		}
		if gk != tc.want {
			t.Errorf("resolveCommand(%q) = %q, want %q", tc.typed, gk, tc.want)
		}
	}
}

// TestResolveFirmware119Commands pins the commands added for MeshCore firmware
// v1.19.0 (migration 0063) against the real catalog: bare `gps` now resolves to
// the status read, the GPS subcommands split by arity (`gps period` reads,
// `gps period 5m` writes), `gps once -s` is its own exact form, and stray
// arguments still resolve to nothing. Requires the *_test database.
func TestResolveFirmware119Commands(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	for _, tc := range []struct{ typed, want string }{
		{"gps", "gps.status"},
		{"gps bogus", ""},
		{"gps on", "gps.on"},
		{"gps once", "gps.once"},
		{"gps once -s", "gps.once_sync"},
		{"gps once -x", ""},
		{"gps fix", "gps.fix"},
		{"gps fix_stats", "gps.fix_stats"},
		{"gps period", "gps.period_get"},
		{"gps period 5m", "gps.period_set"},
		{"gps firstfix", "gps.firstfix_get"},
		{"gps firstfix 1h", "gps.firstfix_set"},
		{"gps guard", ""}, // GPS_GUARD builds only — not cataloged
		{"get ro.password", "get.ro_password"},
		{"set ro.password hunter2", "set.ro_password"},
		{"set ro.password", "set.ro_password"}, // no value clears it
		{"get advert.loc", "get.advert_loc"},
		{"set advert.loc share", "set.advert_loc"},
		{"set advert.loc", ""},
	} {
		got := resolveCommand(tc.typed, cat)
		gk := ""
		if got != nil {
			gk = got.Key
		}
		if gk != tc.want {
			t.Errorf("resolveCommand(%q) = %q, want %q", tc.typed, gk, tc.want)
		}
	}
}

// TestResolveSetperm pins migration 0065 against the real catalog. The firmware
// replies "Err - bad params" to `setperm <pubkey>` with no level
// (simple_repeater/MyMesh.cpp looks for the space before the level), so that
// form is denied rather than offered as a removal; removal is level 0, which
// ClientACL::applyPermissions deletes instead of storing, and is the same
// two-word command as any other level. Requires the *_test database.
func TestResolveSetperm(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	for _, tc := range []struct{ typed, want string }{
		{"setperm KEY 3", "setperm.set"},
		{"setperm KEY 0", "setperm.set"},
		{"setperm KEY", ""},
		{"setperm", ""},
		{"setperm KEY 3 junk", ""},
	} {
		got := resolveCommand(tc.typed, cat)
		gk := ""
		if got != nil {
			gk = got.Key
		}
		if gk != tc.want {
			t.Errorf("resolveCommand(%q) = %q, want %q", tc.typed, gk, tc.want)
		}
	}
}

// TestOwnerOnlyCommands pins the commands that hand over the whole repeater —
// identity, the admin password, firmware, power, and the ACL (granting
// `setperm <key> 3` lets the grantee log in without MeshTender and run all of
// these; migration 0066) — as risky and outside every default tier. Requires
// the *_test database.
func TestOwnerOnlyCommands(t *testing.T) {
	t.Parallel()
	cat := loadRealCatalog(t)
	byKey := make(map[string]*store.Command, len(cat))
	for _, c := range cat {
		byKey[c.Key] = c
	}
	for _, key := range []string{"setperm.set", "password", "set.role", "set.public_key", "start.ota", "poweroff", "shutdown"} {
		c := byKey[key]
		if c == nil {
			t.Errorf("command %q missing from the catalog", key)
			continue
		}
		if !c.Risky || c.InShareDefault || c.OrgMemberAllowed || c.OrgAdminAllowed {
			t.Errorf("command %q: risky=%v share=%v member=%v admin=%v; want owner-only",
				key, c.Risky, c.InShareDefault, c.OrgMemberAllowed, c.OrgAdminAllowed)
		}
	}
}
