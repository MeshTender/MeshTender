package store

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func mustIntegration(t *testing.T, st *Store, owner int64, name string, redirects ...string) Integration {
	t.Helper()
	i, err := st.CreateIntegration(t.Context(), owner, IntegrationDetails{Name: name, RedirectURIs: redirects})
	if err != nil {
		t.Fatal(err)
	}
	return i
}

// TestCreateIntegration: a new integration is pending, has an opaque client_id
// and no secret, and one owner can't register more than MaxIntegrationsPerOwner
// or list more than MaxRedirectURIs.
func TestCreateIntegration(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	dev := mustUser(t, st, ctx, "intdev")

	i := mustIntegration(t, st, dev, "MeshCoord", "https://meshcoord.example/callback")
	if i.Status != IntegrationPending || i.HasSecret || len(i.ClientID) != publicIDLen ||
		i.OwnerID == nil || *i.OwnerID != dev || len(i.AllowedScopes) != 0 {
		t.Fatalf("new integration = %+v", i)
	}
	got, err := st.GetIntegrationByClientID(ctx, i.ClientID)
	if err != nil || got.ID != i.ID || !slices.Equal(got.RedirectURIs, []string{"https://meshcoord.example/callback"}) {
		t.Fatalf("by client id = %+v, %v", got, err)
	}
	if _, err := st.GetIntegrationByClientID(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown client id: %v", err)
	}

	tooMany := IntegrationDetails{Name: "x", RedirectURIs: make([]string, MaxRedirectURIs+1)}
	if _, err := st.CreateIntegration(ctx, dev, tooMany); !errors.Is(err, ErrTooManyRedirectURIs) {
		t.Fatalf("too many redirects: %v", err)
	}
	for n := 1; n < MaxIntegrationsPerOwner; n++ {
		mustIntegration(t, st, dev, fmt.Sprintf("App %d", n))
	}
	if _, err := st.CreateIntegration(ctx, dev, IntegrationDetails{Name: "One more"}); !errors.Is(err, ErrIntegrationLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	owned, err := st.ListOwnedIntegrations(ctx, dev)
	if err != nil || len(owned) != MaxIntegrationsPerOwner {
		t.Fatalf("owned = %d, %v", len(owned), err)
	}
}

// TestUpdateIntegrationOnlyByOwner: only the owner can edit details or rotate
// the secret; anyone else gets ErrNotFound.
func TestUpdateIntegrationOnlyByOwner(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	dev := mustUser(t, st, ctx, "updev")
	other := mustUser(t, st, ctx, "upother")
	i := mustIntegration(t, st, dev, "Before")

	d := IntegrationDetails{Name: "After", Description: "d", HomepageURL: "https://h.example",
		RedirectURIs: []string{"https://h.example/cb"}, InitiateURL: "https://h.example/start"}
	if _, err := st.UpdateIntegrationDetails(ctx, i.ID, other, d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update by someone else: %v", err)
	}
	got, err := st.UpdateIntegrationDetails(ctx, i.ID, dev, d)
	if err != nil || got.Name != "After" || got.InitiateURL != d.InitiateURL ||
		!slices.Equal(got.RedirectURIs, d.RedirectURIs) {
		t.Fatalf("update = %+v, %v", got, err)
	}
	if _, err := st.RotateIntegrationSecret(ctx, i.ID, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rotate by someone else: %v", err)
	}
}

// TestIntegrationSecret: only the hash is kept, the newest secret is the only
// one that works, and an integration without a secret can't authenticate.
func TestIntegrationSecret(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	dev := mustUser(t, st, ctx, "secdev")
	i := mustIntegration(t, st, dev, "Secret")

	if _, ok, err := st.AuthenticateIntegration(ctx, i.ClientID, ""); ok || err != nil {
		t.Fatalf("no secret yet: ok=%v err=%v", ok, err)
	}
	first, err := st.RotateIntegrationSecret(ctx, i.ID, dev)
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := st.pool.QueryRow(ctx, `SELECT secret_hash FROM integrations WHERE id = $1`, i.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == first || stored != hashToken(first) {
		t.Fatal("secret must be stored only as its hash")
	}
	if got, ok, err := st.AuthenticateIntegration(ctx, i.ClientID, first); !ok || err != nil || got.ID != i.ID || !got.HasSecret {
		t.Fatalf("first secret: %+v ok=%v err=%v", got, ok, err)
	}
	second, err := st.RotateIntegrationSecret(ctx, i.ID, dev)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.AuthenticateIntegration(ctx, i.ClientID, first); ok {
		t.Fatal("old secret still works after rotation")
	}
	if _, ok, _ := st.AuthenticateIntegration(ctx, i.ClientID, second); !ok {
		t.Fatal("new secret doesn't work")
	}
	if _, ok, err := st.AuthenticateIntegration(ctx, "unknown", second); ok || err != nil {
		t.Fatalf("unknown client: ok=%v err=%v", ok, err)
	}
}

// TestApproveAndDisableIntegration: approval checks scopes against the catalog
// and records who approved; disabling flips the status.
func TestApproveAndDisableIntegration(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	dev := mustUser(t, st, ctx, "apdev")
	admin := mustUser(t, st, ctx, "apadmin")
	i := mustIntegration(t, st, dev, "Approve me")

	if err := st.ApproveIntegration(ctx, i.ID, admin, []string{"org.everything:write"}); !errors.Is(err, ErrUnknownScope) {
		t.Fatalf("unknown scope: %v", err)
	}
	if err := st.ApproveIntegration(ctx, i.ID, admin, []string{ScopeOrgRepeatersRead, ScopeOrgRepeatersRead}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetIntegration(ctx, i.ID)
	if got.Status != IntegrationActive || !slices.Equal(got.AllowedScopes, []string{ScopeOrgRepeatersRead}) ||
		got.ApprovedBy == nil || *got.ApprovedBy != admin || got.ApprovedAt == nil {
		t.Fatalf("approved = %+v", got)
	}
	if err := st.DisableIntegration(ctx, i.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetIntegration(ctx, i.ID); got.Status != IntegrationDisabled {
		t.Fatalf("status = %q", got.Status)
	}
	if err := st.ApproveIntegration(ctx, 0, admin, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve missing: %v", err)
	}
	if err := st.DisableIntegration(ctx, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disable missing: %v", err)
	}
}

// TestIntegrationOutlivesOwner: deleting the owner's account leaves the
// integration in place with no owner, for a site admin to reassign.
func TestIntegrationOutlivesOwner(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	mustUser(t, st, ctx, "keepadmin") // so the owner isn't the last site admin
	dev := mustUser(t, st, ctx, "leavingdev")
	i := mustIntegration(t, st, dev, "Orphan")
	if err := st.DeleteUser(ctx, dev); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetIntegration(ctx, i.ID)
	if err != nil || got.OwnerID != nil {
		t.Fatalf("after owner deleted: %+v, %v", got, err)
	}
}

// TestListIntegrationsPage: newest first, filtered by status, paged by id, and
// each row carries its owner's username and how many orgs have it connected.
func TestListIntegrationsPage(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t) // f.app is approved, owned by "odev"
	f.connect(t)
	var made []Integration
	for n := range IntegrationsPageSize {
		// A new owner each time: one owner can only have MaxIntegrationsPerOwner.
		owner := mustUser(t, f.st, f.ctx, fmt.Sprintf("listdev%d", n))
		made = append(made, mustIntegration(t, f.st, owner, fmt.Sprintf("Bulk %d", n)))
	}

	page, more, err := f.st.ListIntegrationsPage(f.ctx, "", 0)
	if err != nil || len(page) != IntegrationsPageSize || !more || page[0].ID != made[len(made)-1].ID {
		t.Fatalf("first page: %d rows, more=%v, err=%v", len(page), more, err)
	}
	if want := fmt.Sprintf("listdev%d", IntegrationsPageSize-1); page[0].OwnerUsername != want {
		t.Fatalf("owner username = %q", page[0].OwnerUsername)
	}
	rest, more, err := f.st.ListIntegrationsPage(f.ctx, "", page[len(page)-1].ID)
	if err != nil || len(rest) != 1 || more || rest[0].ID != f.app.ID || rest[0].ConnectedOrgs != 1 {
		t.Fatalf("second page = %+v, more=%v, err=%v", rest, more, err)
	}
	active, _, err := f.st.ListIntegrationsPage(f.ctx, IntegrationActive, 0)
	if err != nil || len(active) != 1 || active[0].ID != f.app.ID {
		t.Fatalf("active filter = %+v, %v", active, err)
	}

	l, err := f.st.GetIntegrationListing(f.ctx, f.app.ClientID)
	if err != nil || l.ConnectedOrgs != 1 || l.OwnerUsername != "odev" {
		t.Fatalf("listing = %+v, %v", l, err)
	}
	if _, err := f.st.GetIntegrationListing(f.ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

// TestSetIntegrationOwner hands an integration to someone else.
func TestSetIntegrationOwner(t *testing.T) {
	t.Parallel()
	st, ctx := orgTestStore(t)
	a := mustUser(t, st, ctx, "ownera")
	b := mustUser(t, st, ctx, "ownerb")
	i := mustIntegration(t, st, a, "Handed over")
	if err := st.SetIntegrationOwner(ctx, i.ID, b); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetIntegration(ctx, i.ID); got.OwnerID == nil || *got.OwnerID != b {
		t.Fatalf("owner = %v", got.OwnerID)
	}
	if err := st.SetIntegrationOwner(ctx, 0, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
