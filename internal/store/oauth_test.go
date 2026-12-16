package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	testRedirect = "https://meshcoord.example/callback"
	testVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk" // RFC 7636 appendix B
)

// oauthFixture is an org with an admin and a plain member, and an approved
// integration allowed to read the org's repeaters.
type oauthFixture struct {
	st     *Store
	ctx    context.Context
	org    int64
	admin  int64
	member int64
	app    Integration
}

func newOAuthFixture(t *testing.T) oauthFixture {
	t.Helper()
	st, ctx := orgTestStore(t)
	f := oauthFixture{st: st, ctx: ctx}
	f.admin = mustUser(t, st, ctx, "oadmin")
	f.member = mustUser(t, st, ctx, "omember")
	f.org = mustOrg(t, st, ctx, "OAuthOrg", f.admin)
	if err := st.AddOrgMember(ctx, f.org, f.member, "member"); err != nil {
		t.Fatal(err)
	}
	dev := mustUser(t, st, ctx, "odev")
	f.app = mustIntegration(t, st, dev, "MeshCoord", testRedirect)
	if err := st.ApproveIntegration(ctx, f.app.ID, f.admin, []string{ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f oauthFixture) request() OAuthCodeRequest {
	return OAuthCodeRequest{
		IntegrationID: f.app.ID, OrgID: f.org, UserID: f.admin, RedirectURI: testRedirect,
		CodeChallenge: PKCEChallenge(testVerifier), Scopes: []string{ScopeOrgRepeatersRead},
	}
}

func (f oauthFixture) code(t *testing.T) string {
	t.Helper()
	code, err := f.st.CreateOAuthCode(f.ctx, f.request())
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (f oauthFixture) connect(t *testing.T) IssuedGrant {
	t.Helper()
	g, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, f.code(t), testRedirect, testVerifier)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// TestPKCEChallenge matches RFC 7636's worked example.
func TestPKCEChallenge(t *testing.T) {
	t.Parallel()
	if got := PKCEChallenge(testVerifier); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Fatalf("challenge = %q", got)
	}
	if !ValidPKCEChallenge(PKCEChallenge(testVerifier)) || ValidPKCEChallenge("plain-text-challenge") {
		t.Fatal("ValidPKCEChallenge")
	}
	if validPKCEVerifier("short") || validPKCEVerifier(strings.Repeat("a", 129)) ||
		validPKCEVerifier(strings.Repeat("a", 42)+"!") || !validPKCEVerifier(testVerifier) {
		t.Fatal("validPKCEVerifier")
	}
}

// TestCreateOAuthCodeRefusals: the store refuses a code for anything the
// consent screen should never have offered.
func TestCreateOAuthCodeRefusals(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	pending := mustIntegration(t, f.st, f.admin, "Pending", testRedirect)
	noScopes := mustIntegration(t, f.st, f.admin, "No scopes", testRedirect)
	if err := f.st.ApproveIntegration(f.ctx, noScopes.ID, f.admin, nil); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*OAuthCodeRequest){
		"pending integration":   func(r *OAuthCodeRequest) { r.IntegrationID = pending.ID },
		"scope not allowed":     func(r *OAuthCodeRequest) { r.IntegrationID = noScopes.ID },
		"no scopes":             func(r *OAuthCodeRequest) { r.Scopes = nil },
		"unregistered redirect": func(r *OAuthCodeRequest) { r.RedirectURI = testRedirect + "/x" },
		"not an org admin":      func(r *OAuthCodeRequest) { r.UserID = f.member },
		"malformed challenge":   func(r *OAuthCodeRequest) { r.CodeChallenge = "not-a-sha256" },
	}
	for name, mutate := range cases {
		req := f.request()
		mutate(&req)
		if _, err := f.st.CreateOAuthCode(f.ctx, req); !errors.Is(err, ErrOAuthNotAllowed) {
			t.Errorf("%s: err = %v, want ErrOAuthNotAllowed", name, err)
		}
	}
	req := f.request()
	req.Scopes = []string{"org.everything:write"}
	if _, err := f.st.CreateOAuthCode(f.ctx, req); !errors.Is(err, ErrUnknownScope) {
		t.Errorf("unknown scope: %v", err)
	}
}

// TestExchangeOAuthCode: a code becomes a grant scoped to the org, with only
// the token's hash stored, and the token reads back the grant.
func TestExchangeOAuthCode(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	issued := f.connect(t)
	g := issued.Grant
	if g.OrgID != f.org || g.IntegrationID != f.app.ID || g.ApprovedBy == nil || *g.ApprovedBy != f.admin ||
		!slices.Equal(g.Scopes, []string{ScopeOrgRepeatersRead}) || issued.Token == "" {
		t.Fatalf("issued = %+v", issued)
	}
	var n int
	if err := f.st.pool.QueryRow(f.ctx, `SELECT count(*) FROM integration_grants WHERE token_hash = $1`, issued.Token).Scan(&n); err != nil || n != 0 {
		t.Fatalf("token stored in plain text (n=%d, err=%v)", n, err)
	}
	got, err := f.st.GrantForToken(f.ctx, issued.Token)
	if err != nil || got.ID != g.ID {
		t.Fatalf("grant for token = %+v, %v", got, err)
	}
	if got, _ := f.st.GrantForToken(f.ctx, issued.Token); got.LastUsedAt == nil {
		t.Fatal("last_used_at not recorded")
	}
	if _, err := f.st.GrantForToken(f.ctx, "not-a-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}
}

// TestExchangeOAuthCodeRefusals: every way a redemption can be wrong is
// ErrInvalidGrant, and a failed attempt spends the code.
func TestExchangeOAuthCodeRefusals(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	other := mustIntegration(t, f.st, f.admin, "Other", testRedirect)

	cases := map[string]func(code string) (IssuedGrant, error){
		"wrong verifier": func(c string) (IssuedGrant, error) {
			return f.st.ExchangeOAuthCode(f.ctx, f.app.ID, c, testRedirect, strings.Repeat("a", 43))
		},
		"wrong redirect": func(c string) (IssuedGrant, error) {
			return f.st.ExchangeOAuthCode(f.ctx, f.app.ID, c, testRedirect+"/x", testVerifier)
		},
		"malformed verifier": func(c string) (IssuedGrant, error) {
			return f.st.ExchangeOAuthCode(f.ctx, f.app.ID, c, testRedirect, "short")
		},
	}
	for name, exchange := range cases {
		code := f.code(t)
		if _, err := exchange(code); !errors.Is(err, ErrInvalidGrant) {
			t.Errorf("%s: err = %v, want ErrInvalidGrant", name, err)
		}
		if _, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, code, testRedirect, testVerifier); !errors.Is(err, ErrInvalidGrant) {
			t.Errorf("%s: code still redeemable after a failed attempt: %v", name, err)
		}
	}

	// Another client can't redeem it, and doing so doesn't spend it.
	code := f.code(t)
	if _, err := f.st.ExchangeOAuthCode(f.ctx, other.ID, code, testRedirect, testVerifier); !errors.Is(err, ErrInvalidGrant) {
		t.Errorf("other client: %v", err)
	}
	if _, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, code, testRedirect, testVerifier); err != nil {
		t.Errorf("rightful client after a foreign attempt: %v", err)
	}
	// A replay of a redeemed code fails.
	if _, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, code, testRedirect, testVerifier); !errors.Is(err, ErrInvalidGrant) {
		t.Errorf("replay: %v", err)
	}

	// An expired code fails, and the janitor clears it.
	code = f.code(t)
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE oauth_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, code, testRedirect, testVerifier); !errors.Is(err, ErrInvalidGrant) {
		t.Errorf("expired: %v", err)
	}
	if n, err := f.st.PruneOAuthCodes(f.ctx); err != nil || n != 1 {
		t.Errorf("prune = %d, %v", n, err)
	}
}

// TestExchangeRechecksAtRedemption: if the integration is disabled, or the
// approving admin is demoted, between approval and redemption, no grant.
func TestExchangeRechecksAtRedemption(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)

	code := f.code(t)
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE org_members SET role = 'member' WHERE user_id = $1`, f.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, code, testRedirect, testVerifier); !errors.Is(err, ErrInvalidGrant) {
		t.Errorf("demoted admin: %v", err)
	}
	if _, err := f.st.pool.Exec(f.ctx, `UPDATE org_members SET role = 'admin' WHERE user_id = $1`, f.admin); err != nil {
		t.Fatal(err)
	}

	code = f.code(t)
	if err := f.st.DisableIntegration(f.ctx, f.app.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ExchangeOAuthCode(f.ctx, f.app.ID, code, testRedirect, testVerifier); !errors.Is(err, ErrInvalidGrant) {
		t.Errorf("disabled integration: %v", err)
	}
}

// TestReconnectAndRevoke: connecting again replaces the org's grant; disabling
// the integration stops its tokens; the client can revoke its own token but
// not another client's.
func TestReconnectAndRevoke(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	first := f.connect(t)
	second := f.connect(t)
	if _, err := f.st.GrantForToken(f.ctx, first.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replaced token still works: %v", err)
	}
	if _, err := f.st.GrantForToken(f.ctx, second.Token); err != nil {
		t.Fatalf("new token: %v", err)
	}

	if err := f.st.DisableIntegration(f.ctx, f.app.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.GrantForToken(f.ctx, second.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token works while integration disabled: %v", err)
	}
	if err := f.st.ApproveIntegration(f.ctx, f.app.ID, f.admin, []string{ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.GrantForToken(f.ctx, second.Token); err != nil {
		t.Fatalf("token after re-approval: %v", err)
	}

	if ok, err := f.st.RevokeGrantToken(f.ctx, f.app.ID+1000, second.Token); ok || err != nil {
		t.Fatalf("revoke by another client: ok=%v err=%v", ok, err)
	}
	if ok, err := f.st.RevokeGrantToken(f.ctx, f.app.ID, second.Token); !ok || err != nil {
		t.Fatalf("revoke: ok=%v err=%v", ok, err)
	}
	if _, err := f.st.GrantForToken(f.ctx, second.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked token still works: %v", err)
	}
	if ok, _ := f.st.RevokeGrantToken(f.ctx, f.app.ID, second.Token); ok {
		t.Fatal("revoking twice reported a revocation")
	}
}

// TestOrgPublicID: an integration keeps knowing an org by the same ID across
// reconnecting and revoking, and another integration knows it by another.
func TestOrgPublicID(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	first := f.connect(t)
	if len(first.OrgPublicID) != publicIDLen {
		t.Fatalf("org public id = %q", first.OrgPublicID)
	}
	if again := f.connect(t); again.OrgPublicID != first.OrgPublicID {
		t.Errorf("reconnecting changed the id: %q, then %q", first.OrgPublicID, again.OrgPublicID)
	}
	if _, err := f.st.RevokeGrantToken(f.ctx, f.app.ID, f.connect(t).Token); err != nil {
		t.Fatal(err)
	}
	if after := f.connect(t); after.OrgPublicID != first.OrgPublicID {
		t.Errorf("connecting after a revoke changed the id: %q, then %q", first.OrgPublicID, after.OrgPublicID)
	}

	other := mustIntegration(t, f.st, mustUser(t, f.st, f.ctx, "odev2"), "Other", testRedirect)
	if err := f.st.ApproveIntegration(f.ctx, other.ID, f.admin, []string{ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	req := f.request()
	req.IntegrationID = other.ID
	code, err := f.st.CreateOAuthCode(f.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	g, err := f.st.ExchangeOAuthCode(f.ctx, other.ID, code, testRedirect, testVerifier)
	if err != nil {
		t.Fatal(err)
	}
	if g.OrgPublicID == first.OrgPublicID || g.OrgPublicID == "" {
		t.Errorf("another integration got id %q, the first got %q", g.OrgPublicID, first.OrgPublicID)
	}
}

// TestOrgConnections: an org's settings list what it has connected and what it
// could connect, and an admin there can end a grant.
func TestOrgConnections(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t)
	other := mustIntegration(t, f.st, mustUser(t, f.st, f.ctx, "odev3"), "Another App", testRedirect)
	if err := f.st.ApproveIntegration(f.ctx, other.ID, f.admin, []string{ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	mustIntegration(t, f.st, mustUser(t, f.st, f.ctx, "odev4"), "Still Pending", testRedirect)

	names := func(is []Integration) []string {
		var out []string
		for _, i := range is {
			out = append(out, i.Name)
		}
		return out
	}
	can, err := f.st.ListConnectableIntegrations(f.ctx, f.org)
	if err != nil || strings.Join(names(can), ",") != "Another App,MeshCoord" {
		t.Fatalf("connectable before = %v, %v", names(can), err)
	}

	issued := f.connect(t)
	conns, err := f.st.ListOrgConnections(f.ctx, f.org)
	if err != nil || len(conns) != 1 {
		t.Fatalf("connections = %+v, %v", conns, err)
	}
	c := conns[0]
	if c.Integration.Name != "MeshCoord" || c.Grant.ID != issued.Grant.ID || c.ApprovedByUsername != "oadmin" {
		t.Errorf("connection = %+v", c)
	}
	if can, _ := f.st.ListConnectableIntegrations(f.ctx, f.org); strings.Join(names(can), ",") != "Another App" {
		t.Errorf("connectable after = %v", names(can))
	}

	// Another org can't end this one's grant.
	elsewhere := mustOrg(t, f.st, f.ctx, "Elsewhere", f.admin)
	if ok, err := f.st.RevokeOrgGrant(f.ctx, elsewhere, issued.Grant.ID); ok || err != nil {
		t.Fatalf("revoke from another org: %v, %v", ok, err)
	}
	if ok, err := f.st.RevokeOrgGrant(f.ctx, f.org, issued.Grant.ID); !ok || err != nil {
		t.Fatalf("revoke: %v, %v", ok, err)
	}
	if _, err := f.st.GrantForToken(f.ctx, issued.Token); !errors.Is(err, ErrNotFound) {
		t.Errorf("token works after disconnecting: %v", err)
	}
	if conns, _ := f.st.ListOrgConnections(f.ctx, f.org); len(conns) != 0 {
		t.Errorf("still listed as connected: %+v", conns)
	}
}
