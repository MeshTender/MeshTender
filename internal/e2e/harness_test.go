//go:build browser

// Package e2e holds browser (end-to-end) tests: they drive a real headless
// Chrome against a live server, validating things Go tests can't — rendered
// DOM, client JS, and (critically) that the strict CSP doesn't break a page
// (CSP violations only surface in the browser console).
//
// The suite is deliberately its own black-box package, depending only on the
// public surface of the app (core.NewServer, the store/auth/identity
// constructors, the /session/callback handoff), so browser tests accumulate
// here without cluttering — or coupling to the internals of — the shipping
// packages. Add a new feature's test as its own <feature>_test.go and reuse the
// e2eServer harness below.
//
// Everything is gated behind the `browser` build tag so the default
// `go test ./...` (and current CI) never needs a browser. Run it with
// `mise run e2e`, which starts a chromedp/headless-shell container. If that
// container isn't reachable the tests t.Skip rather than fail.
//
// Networking note: the browser runs inside the container while the test server
// runs on the Docker host, so the httptest listener binds 0.0.0.0 and the
// browser reaches it via host.docker.internal (both addresses are
// env-overridable for CI — see devtoolsBase/browserHost).
package e2e

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/security"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"golang.org/x/crypto/bcrypt"

	"github.com/MeshTender/MeshTender/internal/auth"
	"github.com/MeshTender/MeshTender/internal/config"
	"github.com/MeshTender/MeshTender/internal/core"
	"github.com/MeshTender/MeshTender/internal/identity"
	mailer "github.com/MeshTender/MeshTender/internal/mail"
	"github.com/MeshTender/MeshTender/internal/store"
	"github.com/MeshTender/MeshTender/internal/testdb"
)

// TestMain manages the shared testdb container/template for the whole package,
// and the fake firmware host every test server installs from.
func TestMain(m *testing.M) {
	stop := startFirmwareHost()
	code := testdb.RunMain(m)
	stop()
	os.Exit(code)
}

// firmwareHostAddr is the fake firmware host's host:port (see
// startFirmwareHost).
var firmwareHostAddr string

// startFirmwareHost serves a small index.json for the server's firmware
// catalog: a room server and a repeater build. It's TLS because the test
// servers are Secure, so the catalog reaches the firmware host over https.
// The catalog uses http.DefaultTransport, which is told to trust this server's
// certificate here, before any test runs, so nothing races the change. The
// browser never fetches from it — that only happens when a board is flashed.
func startFirmwareHost() (stop func()) {
	var fw *httptest.Server
	fw = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.json" {
			http.NotFound(w, r)
			return
		}
		build := func(env, board, role string) string {
			return `{"env":"` + env + `","board":"` + board + `","role":"` + role + `","chipFamily":"ESP32-S3",` +
				`"latest":"v1.18.0.4313","builds":[{"version":"v1.18.0.4313","publishedAt":"2026-11-22T13:47:22Z",` +
				`"ota":{"url":"` + fw.URL + `/v/` + env + `.bin"},"full":{"url":"` + fw.URL + `/v/` + env + `-merged.bin","offset":0}}]}`
		}
		_, _ = io.WriteString(w, `{"schema":1,"channels":[{"name":"stable","path":"v","firmware":[`+
			build("heltec_v4_room_server_observer_mqtt", "Heltec v4", "room_server")+","+
			build("heltec_v3_repeater_observer_mqtt", "Heltec v3", "repeater")+`]}]}`)
	}))
	roots := x509.NewCertPool()
	roots.AddCert(fw.Certificate())
	http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	firmwareHostAddr = strings.TrimPrefix(fw.URL, "https://")
	return fw.Close
}

// migrate applies the schema to the template database (cloned per test by
// testdb.Fresh), releasing its connection before the clone.
func migrate(dsn string) error {
	ctx := context.Background()
	st, err := store.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Migrate(ctx)
}

// The harness talks to a browser it doesn't launch, over addresses that differ
// between local Docker and CI, so both are env-overridable:
//   - devtoolsBase: where headless-shell's DevTools endpoint lives. Locally the
//     published port on the Docker host; in CI the service hostname.
//   - browserHost: how the browser reaches back to this process's test server.
//     Locally host.docker.internal; in CI this step's service hostname.
func devtoolsBase() string { return envOr("E2E_DEVTOOLS_URL", "http://127.0.0.1:9222") }
func browserHost() string  { return envOr("E2E_BROWSER_HOST", "host.docker.internal") }

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// e2eServer is a running app server wired to a fresh test DB. hostURL reaches it
// from this process (the seed-session Go client); appURL/authURL/rootURL are the
// three surfaces as the browser addresses them — all three resolve back here
// because the container maps every *.browserHost() name to the reachable host
// (see the --host-resolver-rules flag in the `e2e` mise task / CI service).
type e2eServer struct {
	store   *store.Store
	ctx     context.Context
	srv     *core.Server
	ts      *httptest.Server
	hostURL string // https://127.0.0.1:PORT — reachable from this process
	appURL  string // https://app.<browserHost>:PORT  — the product surface
	authURL string // https://auth.<browserHost>:PORT — sign-in + account
	rootURL string // https://root.<browserHost>:PORT — public discovery
	apiURL  string // https://api.<browserHost>:PORT  — integrations' server-to-server calls
	// mail captures what the app would have sent. Account-recovery tests read the
	// links out of it, which is the only way to drive those flows the way a real
	// recipient does — the token exists nowhere else in plaintext.
	mail *captureSender
}

// captureSender records messages instead of delivering them.
type captureSender struct {
	mu   sync.Mutex
	sent []mailer.Message
}

func (c *captureSender) Send(_ context.Context, m mailer.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, m)
	return nil
}

// lastLink returns the path of the first recovery link in the most recent message.
// Tests navigate to that path, so the browser follows exactly what a recipient
// would click.
func (c *captureSender) lastLink(t *testing.T) string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sent) == 0 {
		t.Fatal("no mail was sent")
	}
	body := c.sent[len(c.sent)-1].Text
	match := recoveryLinkRe.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("no recovery link in message body:\n%s", body)
	}
	return match[1]
}

// recoveryLinkRe captures the path of a verification, reset, or recovery link.
var recoveryLinkRe = regexp.MustCompile(`https?://[^/\s]+(/(?:verify-email|reset|recover)/[A-Za-z0-9_-]+)`)

// Surface hostnames. All three are subdomains of browserHost() so a single
// host-resolver rule (MAP *.<browserHost> <browserHost>) makes every surface
// reachable from the browser at once — the Dispatcher then routes by Host header.
func appHost() string  { return "app." + browserHost() }
func authHost() string { return "auth." + browserHost() }
func rootHost() string { return "root." + browserHost() }
func apiHost() string  { return "api." + browserHost() }

// newE2EServer stands up the app over HTTPS (a self-signed cert) on a 0.0.0.0
// listener so the browser container can connect back to it, across all three
// surfaces at once.
//
// The suite is HTTPS throughout for two reasons: WebAuthn ceremonies require a
// secure context (a plain-HTTP non-localhost origin is not one), and serving TLS
// exercises the same Secure/__Host- cookie path production uses. The browser
// trusts the self-signed cert via Security.setIgnoreCertificateErrors (applied
// for every test in startBrowser); the host-side client skips verification too.
func newE2EServer(t *testing.T) *e2eServer {
	t.Helper()
	ctx := context.Background()
	st, err := store.New(ctx, testdb.Fresh(t, migrate))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(st.Close)

	// One fixed key for both the identity service and the config below, mirroring
	// production where main.go threads a single MESHTENDER_MASTER_KEY through both. A
	// random key here with a zero-valued cfg.MasterKey silently breaks anything that
	// decrypts via the config (the identity backup page, for one).
	masterKey := [32]byte{
		0x54, 0x65, 0x73, 0x74, 0x4d, 0x61, 0x73, 0x74,
		0x65, 0x72, 0x4b, 0x65, 0x79, 0x2d, 0x64, 0x6f,
		0x2d, 0x6e, 0x6f, 0x74, 0x2d, 0x75, 0x73, 0x65,
		0x2d, 0x69, 0x6e, 0x2d, 0x70, 0x72, 0x6f, 0x64,
	}
	idSvc, err := identity.LoadOrCreate(ctx, st, masterKey)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	sender := &captureSender{}

	// Listen up front so the RP origins can include the concrete (dynamic) port.
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	origin := func(h string) string { return fmt.Sprintf("https://%s:%d", h, port) }

	// The RP ID is the auth host. WebAuthn ceremonies only run there (signup), and
	// its own host is a valid RP ID for that origin. Using the auth host (rather
	// than the bare browserHost parent) also guarantees the RP ID contains a dot,
	// which WebAuthn requires — browserHost() is a single label in CI (the step
	// name, e.g. "e2e"), which would fail go-webauthn's domain validation.
	authSvc, err := auth.New(st, st.Pool(), auth.Config{
		RPID: authHost(), RPDisplayName: "test",
		RPOrigins: []string{origin(appHost()), origin(authHost()), origin(rootHost())},
		AppHost:   appHost(), AuthHost: authHost(), RootHost: rootHost(),
		Secure: true,
		// Mail is reported as configured so the recovery UI is live, while nothing
		// leaves the process. sender captures the links the tests follow.
		Mail: sender, MailEnabled: true,
	})
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	t.Cleanup(authSvc.Close)
	srv, err := core.NewServer(st, authSvc, idSvc, &config.Config{
		PrimaryHost: appHost(), AuthHost: authHost(), RootHost: rootHost(), APIHost: apiHost(), Secure: true,
		FirmwareHost: firmwareHostAddr, // see startFirmwareHost
		MasterKey:    masterKey,
	})
	if err != nil {
		t.Fatalf("server: %v", err)
	}

	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.Listener.Close() // drop the default 127.0.0.1 listener
	ts.Listener = ln
	ts.StartTLS()
	t.Cleanup(ts.Close)

	ts.URL = fmt.Sprintf("https://127.0.0.1:%d", port)
	return &e2eServer{
		store:   st,
		ctx:     ctx,
		srv:     srv,
		ts:      ts,
		hostURL: ts.URL,
		appURL:  origin(appHost()),
		authURL: origin(authHost()),
		rootURL: origin(rootHost()),
		apiURL:  origin(apiHost()),
		mail:    sender,
	}
}

// login creates a user, establishes an authenticated session via the
// /session/callback handoff (the same seam the HTTP handler tests use, but
// reached only through public APIs), and returns the user plus the session
// cookie to inject into the browser.
func (e *e2eServer) login(t *testing.T, username string) (*store.User, *http.Cookie) {
	t.Helper()
	u, err := e.store.CreateUser(e.ctx, username, "")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	loginID, err := e.store.CreateLogin(e.ctx, u.ID)
	if err != nil {
		t.Fatalf("create login: %v", err)
	}
	code, err := e.store.CreateAuthCode(e.ctx, u.ID, loginID, "/")
	if err != nil {
		t.Fatalf("create auth code: %v", err)
	}

	jar, _ := cookiejar.New(nil)
	req, _ := http.NewRequest(http.MethodGet, e.hostURL+"/session/callback?code="+code+"&state=s1", nil)
	req.AddCookie(&http.Cookie{Name: stateCookieName, Value: "s1"})
	// The server uses a self-signed cert; skip verification for the host client.
	client := &http.Client{
		Jar:           jar,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec // G402: test client to the harness's own self-signed server
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("session callback: %v", err)
	}
	resp.Body.Close()

	base, _ := url.Parse(e.hostURL)
	for _, c := range jar.Cookies(base) {
		if c.Name == sessionCookieName {
			return u, c
		}
	}
	t.Fatal("no session cookie after handoff")
	return nil, nil
}

// Cookie names as the server emits them over HTTPS (Secure ⇒ __Host- prefix; see
// auth.cookieName). The suite always serves TLS, so these are stable.
const (
	sessionCookieName = "__Host-meshtender_session"
	stateCookieName   = "__Host-mt_state"
)

// setPassword gives an existing account a password, so tests can drive the
// password-dependent flows (sign-in, recovery) without going through the sign-up
// form. MinCost keeps it cheap — these tests aren't measuring bcrypt.
func (e *e2eServer) setPassword(t *testing.T, userID int64, plaintext string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(plaintext), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if err := e.store.SetPassword(e.ctx, userID, string(hash)); err != nil {
		t.Fatalf("set password: %v", err)
	}
}

// waitForLocation polls the browser's URL until it carries prefix.
//
// chromedp has no "wait for this navigation to settle" primitive, and a form submit
// here can redirect more than once (auth host → handoff → app host). Waiting on an
// element instead is a trap: any selector that already matches the current page
// returns immediately, and a Navigate issued while a redirect is still in flight
// fails with ERR_ABORTED.
func waitForLocation(prefix string) action {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		var loc string
		for {
			got, err := chromedp.Location()(ctx, t)
			if err == nil {
				loc = got
				if strings.HasPrefix(loc, prefix) {
					return nil
				}
			}
			// No clock of its own: the step it runs in bounds it.
			select {
			case <-ctx.Done():
				return fmt.Errorf("browser never reached %s (last location %q): %w", prefix, loc, ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
}

// addPasskeyOnAccountPage registers a passkey through the account page's own UI
// (the browser needs virtualAuthenticator set up) and waits until the page has
// finished with it.
//
// It waits for the page's post-registration redirect, not for the credential row:
// the finish handler stores the credential BEFORE it rotates the session token, so
// navigating away as soon as the row lands can abort the response carrying the
// new cookie — leaving the browser holding the destroyed token, and every later
// request signed out.
func addPasskeyOnAccountPage(authURL string) action {
	return chromedp.Steps(
		chromedp.Navigate(authURL+"/account"),
		// The add-a-passkey form lives behind the Passkeys row's toggle.
		expandSection("manage-passkeys", "#add-passkey-btn"),
		chromedp.Click(chromedp.ID("add-passkey-btn")),
		waitForLocation(authURL+"/account?pk="),
	)
}

// expandSection opens a collapsed panel and waits for something inside it to be
// visible. The account page's Sign-in & security rows keep each credential's form
// behind a toggle button, so a test has to open the row before it can type in it.
// Only call it on a closed panel — a second click would collapse it again (rows
// carrying a flash message render already open).
func expandSection(toggleTestID, wantVisible string) action {
	toggle := chromedp.CSS(`[data-testid="` + toggleTestID + `"]`)
	return chromedp.Steps(
		chromedp.WaitVisible(toggle),
		chromedp.Click(toggle),
		// Wait out the expand animation before anything clicks inside the panel.
		// Bootstrap marks a collapse mid-transition with .collapsing and its
		// contents keep moving until that class is gone — a click dispatched at
		// coordinates sampled during the slide lands on whatever has scrolled into
		// that spot instead.
		chromedp.Poll[chromedp.Void](`!document.querySelector(".collapsing")`),
		chromedp.WaitVisible(chromedp.CSS(wantVisible)),
	)
}

// ---- maps ---------------------------------------------------------------
//
// The maps are MapLibre GL, which paints to a WebGL canvas: there is no per-shape
// DOM node to select, the way there was with Leaflet's SVG overlay pane. So map
// assertions go through window.MESHTENDER_MAPS, the registry basemap.js fills in
// (see its comment) — a deliberate test surface rather than a reach into internals.
//
// Note this makes the map tests depend on CARTO being reachable from the browser
// container: a MapLibre style has to load before any layer can be added to it, so a
// blocked network shows up here as mapReady timing out.

// mapReady waits until the map in the given container has its style loaded and the
// page's own layer on it.
func mapReady(elID, layer string) action {
	return chromedp.Poll[chromedp.Void](fmt.Sprintf(`(function () {
		var e = window.MESHTENDER_MAPS && window.MESHTENDER_MAPS[%q];
		return !!(e && e.map && e.map.isStyleLoaded() && e.map.getLayer(%q));
	})()`, elID, layer), chromedp.WithPollingTimeout(mapLoadTimeout))
}

// mapLoadTimeout is how long a map may take to load: its style, tiles and
// glyphs come from CARTO over the network, and CI's browser renders WebGL in
// software. A step that waits for a map runs with stepWithin and this limit.
const mapLoadTimeout = 30 * time.Second

// mapEval evaluates expr with `map` bound to the named container's MapLibre map,
// storing its result in res.
func mapEval[T any](elID, expr string, res *T) action {
	return evalInto(fmt.Sprintf(
		`(function (map) { %s })(window.MESHTENDER_MAPS[%q].map)`, expr, elID), res)
}

// countSourceFeatures counts the distinct features a source has rendered into the
// current viewport, separating clusters from individual features.
//
// Both sides dedupe on the feature id, because a source query returns a feature
// once per tile it touches — a region polygon spanning four tiles comes back four
// times, each clipped to its tile. That is why meshmap.js and regionmap.js give
// every feature an explicit id.
const countSourceFeatures = `
	var seen = {}, clusters = {};
	map.querySourceFeatures(SOURCE).forEach(function (f) {
		if (f.properties.cluster) clusters[f.properties.cluster_id] = 1;
		else seen[f.id] = 1;
	});
	return { features: Object.keys(seen).length, clusters: Object.keys(clusters).length };`

// sourceCounts is what countSourceFeatures returns.
type sourceCounts struct {
	Features int `json:"features"`
	Clusters int `json:"clusters"`
}

// countIn builds the counting expression for one source.
func countIn(source string) string {
	return "var SOURCE = " + strconv.Quote(source) + ";" + countSourceFeatures
}

// newRepeater creates a repeater owned by ownerID with a valid MeshCore key.
func (e *e2eServer) newRepeater(t *testing.T, ownerID int64, name string) *store.Repeater {
	t.Helper()
	id, _ := meshcore.GenerateLocalIdentity(rand.Reader)
	rep, err := e.store.CreateRepeater(e.ctx, &store.Repeater{
		OwnerID: ownerID, Name: name, PublicKeyHex: id.String(),
		RadioFreqHz: 869525000, RadioBwHz: 250000, RadioSF: 11, RadioCR: 5,
	})
	if err != nil {
		t.Fatalf("create repeater: %v", err)
	}
	return rep
}

// consoleWatch records browser console errors and CSP violations seen during a
// test, so a test can assert the page ran cleanly under the strict CSP.
type consoleWatch struct {
	mu   sync.Mutex
	msgs []string
}

func (w *consoleWatch) add(s string) {
	w.mu.Lock()
	w.msgs = append(w.msgs, s)
	w.mu.Unlock()
}

// violations returns any recorded message mentioning a CSP violation.
func (w *consoleWatch) violations() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, m := range w.msgs {
		if strings.Contains(strings.ToLower(m), "content security policy") {
			out = append(out, m)
		}
	}
	return out
}

// assertClean fails if any CSP violation was reported.
func (w *consoleWatch) assertClean(t *testing.T) {
	t.Helper()
	if v := w.violations(); len(v) > 0 {
		t.Fatalf("CSP violation(s) in browser console:\n%s", strings.Join(v, "\n"))
	}
}

// startBrowser connects to the headless-shell container and returns a chromedp
// context, a cancel func, and a console watcher. It skips the test if the
// container isn't reachable.
func startBrowser(t *testing.T) (context.Context, context.CancelFunc, *consoleWatch) {
	t.Helper()
	wsURL := devtoolsWebSocket(t)

	allocCtx, cancelAlloc := remote.NewAllocator(context.Background(), wsURL)
	ctx, cancelCtx := chromedp.NewContext(allocCtx)

	// Listen, not chromedp.Console: a listener sees an event before the action
	// that caused it returns, so a violation is recorded by the time a test calls
	// assertClean. Console's iterator delivers from another goroutine, later.
	watch := &consoleWatch{}
	err := chromedp.Listen(ctx, func(ev any) {
		switch e := ev.(type) {
		case *cdplog.EventEntryAdded:
			// CSP violations arrive here with source="security", level="error".
			if e.Entry != nil {
				watch.add(e.Entry.Text)
			}
		case *runtime.EventConsoleAPICalled:
			if e.Type == "error" {
				var parts []string
				for _, a := range e.Args {
					parts = append(parts, string(a.Value))
				}
				watch.add(strings.Join(parts, " "))
			}
		}
	})
	if err != nil {
		cancelCtx()
		cancelAlloc()
		t.Fatalf("listen to the browser console: %v", err)
	}

	// The suite serves a self-signed cert; trust it for every test (also gives
	// WebAuthn its required secure context). Listen above already created the
	// target it attaches to.
	//
	// And no motion. chromedp clicks by measuring where an element is, then
	// pressing the mouse there; anything still moving in between — a smooth
	// scroll to a URL's #anchor, a collapse opening, a fade — puts something
	// else under the pointer, and the click misses only when the timing is
	// unlucky (TestE2EPageIsStillOnceLoaded). Tabler honors the user setting
	// for reduced motion by turning all of that off, so ask for it: once a page
	// has loaded, it stays still. No test is about animation.
	if err := chromedp.Do(ctx,
		call(security.SetIgnoreCertificateErrors, security.SetIgnoreCertificateErrorsParams{Ignore: true}),
		call(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{
			{Name: "prefers-reduced-motion", Value: "reduce"},
		}}),
	); err != nil {
		cancelCtx()
		cancelAlloc()
		t.Fatalf("set up the browser: %v", err)
	}

	// Every test runs under testDeadline, so one that hangs fails on its own,
	// by name, rather than stalling until go test's -timeout kills the whole
	// run. Derived after the first Do: cancelling a derived context doesn't
	// close the tab, which cancelCtx does.
	ctx, cancelDeadline := context.WithTimeout(ctx, testDeadline)
	cancel := func() { cancelDeadline(); cancelCtx(); cancelAlloc() }
	return ctx, cancel, watch
}

// Time limits for browser tests. Nothing the app does in a browser should be
// slow: a page loads, a click lands, a server-rendered element appears, each
// in well under a second. A step that takes longer than stepTimeout has found
// a bug (or a hang), and should fail saying which step it was.
//
// stepTimeout leaves room for CI, where the suite runs about twice as slowly
// as on a developer's machine. The steps that are slow on purpose say so with
// stepWithin and a longer limit: a map waiting on CARTO's tiles and software
// WebGL, the fake repeater's device timing, the browser's batching of CSP
// reports. testDeadline is the backstop for everything not yet in steps.
const (
	stepTimeout  = 10 * time.Second
	testDeadline = 2 * time.Minute
)

// step runs actions as one named step that must finish within stepTimeout. A
// timeout or failure names the step:
//
//	chromedp.Do(ctx,
//		step("open the MQTT settings",
//			chromedp.Click(chromedp.CSS(`[data-testid="org-settings-mqtt"]`)),
//			chromedp.WaitVisible(chromedp.CSS(`[data-testid="broker-card"]`))),
//	)
func step(name string, actions ...action) action {
	return stepWithin(name, stepTimeout, actions...)
}

// stepWithin is step with its own limit, for a step that is slow on purpose;
// say why where it's used.
func stepWithin(name string, limit time.Duration, actions ...action) action {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		if _, err := chromedp.Steps(actions...)(ctx, t); err != nil {
			return fmt.Errorf("step %q: %w", name, err)
		}
		return nil
	})
}

// pressEnter presses Enter in the element sel matches the way a keyboard does.
// Use it, not chromedp's kb.Enter, wherever a page handles Enter itself.
//
// A keyboard sends a rawKeyDown and then a char event, and Chrome drops the
// char when the page cancels the keydown. kb.Enter sends a plain keyDown
// instead, which Chrome doesn't suppress that way, so its char always arrives
// as a keypress. That keypress runs the browser's default Enter handling
// (implicit form submission, a search input's search event) even when the
// page's keydown handler cancelled Enter, which a person typing can never
// cause.
func pressEnter(sel string) action {
	key := func(typ input.DispatchKeyEventType, text string) action {
		return call(input.DispatchKeyEvent, input.DispatchKeyEventParams{
			Type: typ, Key: "Enter", Code: "Enter", WindowsVirtualKeyCode: 13,
			Text: text, UnmodifiedText: text,
		})
	}
	return chromedp.Steps(
		chromedp.Focus(chromedp.CSS(sel)),
		key(input.DispatchKeyEventTypeRawKeyDown, ""),
		key(input.DispatchKeyEventTypeChar, "\r"),
		key(input.DispatchKeyEventTypeKeyUp, ""),
	)
}

// chooseTransport picks value ("usb", "air" or "observer:<key>") in the
// Configure tab's "Send with" select, firing the change event a person's choice
// would.
func chooseTransport(value string) action {
	return chromedp.Steps(
		chromedp.SetValue(chromedp.CSS(`[data-testid="transport"]`), value),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-testid="transport"]').dispatchEvent(new Event("change"))`),
	)
}

// modalShown waits until Bootstrap has finished showing the modal sel selects.
// Do this before typing into a modal: content loaded into it (over htmx, say)
// can be visible first, and when Bootstrap finishes it moves focus to the
// modal itself — a field focused before that loses every key typed after.
// Even with reduced motion that finish is on a timer, so on a loaded machine
// it can land mid-step. The modal holding focus (or something inside it) means
// it's done.
func modalShown(sel string) action {
	var shown bool
	return pollInto(`(function () { var m = document.querySelector(`+strconv.Quote(sel)+`);
		return !!m && m.classList.contains("show") && m.contains(document.activeElement); })()`, &shown)
}

// reloadedBy runs trigger (a click that submits a form, say) and waits for the
// page it causes to finish loading. A form that posts back to the page it's on
// reloads into the same markup, so waiting for an element would find it on the
// old page before it unloads, and anything read next would race the unload.
// The old document is marked first; only a new one lacks the mark.
//
// The wait asks from Go, not with chromedp.Poll: a poll runs inside the old
// document and dies with it ("Inspected target navigated or closed"), and the
// navigation is exactly what this waits for. Errors while the old page unloads
// mean "not yet"; the step bounds the whole wait.
func reloadedBy(trigger action) action {
	return chromedp.Steps(
		chromedp.Evaluate[chromedp.Void](`window.__e2eOldPage = true`),
		trigger,
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			for {
				loaded, err := chromedp.Evaluate[bool](`!window.__e2eOldPage && document.readyState === "complete"`)(ctx, t)
				if err == nil && loaded {
					return nil
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("no new page finished loading: %w", ctx.Err())
				case <-time.After(50 * time.Millisecond):
				}
			}
		}),
	)
}

// acceptDialogs auto-accepts window.confirm/alert dialogs for the rest of the
// browser context's life. Needed by any flow behind a [data-confirm] gate (see
// ui.js): the dialog blocks the page, so a click that opens one never completes
// and the submit never reaches the server.
//
// The handler answers from its own goroutine because a listener runs in the
// loop that reads the tab's messages, so a command sent inline would wait for a
// reply only that blocked loop can read.
func acceptDialogs(t *testing.T, ctx context.Context) *dialogLog {
	t.Helper()
	log := &dialogLog{}
	err := chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			log.add(e.Message)
			go func() {
				_, _ = chromedp.Call(ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true})
			}()
		}
	})
	if err != nil {
		t.Fatalf("listen for dialogs: %v", err)
	}
	return log
}

// dialogLog is what acceptDialogs has accepted, in order, so a test can wait
// for a dialog (an alert() refusing a form, say) rather than sleep and hope.
type dialogLog struct {
	mu       sync.Mutex
	messages []string
}

func (d *dialogLog) add(msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.messages = append(d.messages, msg)
}

// waitFor waits for a dialog whose message contains substr; the step it runs in
// bounds the wait.
func (d *dialogLog) waitFor(substr string) action {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			d.mu.Lock()
			seen := slices.ContainsFunc(d.messages, func(m string) bool { return strings.Contains(m, substr) })
			all := slices.Clone(d.messages)
			d.mu.Unlock()
			if seen {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("no dialog saying %q (dialogs so far: %q): %w", substr, all, ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
}

// devtoolsWebSocket asks the headless-shell container for its browser-level
// DevTools websocket URL, skipping the test if the container is down.
func devtoolsWebSocket(t *testing.T) string {
	t.Helper()
	base := devtoolsBase()
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(base + "/json/version")
	if err != nil {
		t.Skipf("headless-shell not reachable at %s (run `mise run e2e`): %v", base, err)
	}
	defer resp.Body.Close()
	var v struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || v.WebSocketDebuggerURL == "" {
		t.Skipf("headless-shell /json/version malformed: %v", err)
	}
	// The reported ws URL carries the browser's own view of its host (e.g.
	// 127.0.0.1:9222); rewrite it to the host we actually reached it on so the
	// same code works locally (published port) and in CI (service hostname).
	baseURL, err := url.Parse(base)
	if err != nil {
		t.Fatalf("bad E2E_DEVTOOLS_URL %q: %v", base, err)
	}
	wsu, err := url.Parse(v.WebSocketDebuggerURL)
	if err != nil {
		t.Fatalf("bad webSocketDebuggerUrl %q: %v", v.WebSocketDebuggerURL, err)
	}
	wsu.Host = baseURL.Host
	return wsu.String()
}

// setSessionCookie injects the app session cookie for the browser-facing host,
// so the browser is authenticated before it navigates.
func setSessionCookie(c *http.Cookie) action {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		// The session token is store-global; inject it host-only on each surface
		// (a __Host- cookie can't carry a Domain, and cookies ignore port, so the
		// scheme+host is enough) so whichever surface a test drives is authenticated.
		for _, h := range []string{appHost(), authHost(), rootHost()} {
			if _, err := cdp.Call(ctx, t, network.SetCookie, network.SetCookieParams{
				Name: c.Name, Value: c.Value,
				URL: "https://" + h, Path: "/",
				HTTPOnly: new(true), Secure: new(true),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- chromedp adapters --------------------------------------------------
//
// chromedp's actions return their values (Text is an Action[string]), and
// chromedp.Do runs a sequence of actions that return nothing. The tests read
// values partway through a sequence, inside a named step, so these adapters run
// a value-returning action as a step and store what it returns.

// action is a step: an action that returns no value.
type action = chromedp.Action[chromedp.Void]

// into runs a and stores its value in dst.
func into[T any](a chromedp.Action[T], dst *T) action {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		v, err := a(ctx, t)
		if err == nil {
			*dst = v
		}
		return chromedp.Void{}, err
	}
}

// evalInto evaluates expr in the page and stores its value in dst.
func evalInto[T any](expr string, dst *T, opts ...chromedp.EvaluateOption) action {
	return into(chromedp.Evaluate[T](expr, opts...), dst)
}

// pollInto waits until expr is truthy and stores its value in dst.
func pollInto[T any](expr string, dst *T, opts ...chromedp.PollOption) action {
	return into(chromedp.Poll[T](expr, opts...), dst)
}

// attributeInto stores the value of the named attribute of the element sel
// selects in dst, or "" when it has none.
func attributeInto[S chromedp.Selectable](sel S, name string, dst *string, opts ...chromedp.QueryOption) action {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		r, err := chromedp.AttributeValue(sel, name, opts...)(ctx, t)
		if err == nil {
			*dst = r.Value
		}
		return chromedp.Void{}, err
	}
}

// call sends one DevTools command as a step, discarding its result. Commands
// are values in cdproto (page.Enable, network.SetCookie), not actions.
func call[P, R any](cmd cdp.Command[P, R], params P) action {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, cmd, params)
		return err
	})
}

// The DevTools domains and commands tests turn on, as steps.
func networkEnable() action       { return call(network.Enable, network.EnableParams{}) }
func logEnable() action           { return call(cdplog.Enable, cdp.Empty{}) }
func pageEnable() action          { return call(page.Enable, page.EnableParams{}) }
func clearBrowserCookies() action { return call(network.ClearBrowserCookies, cdp.Empty{}) }
