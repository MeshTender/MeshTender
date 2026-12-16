package store

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Integrations (migration 0069) are outside apps that read an organization's
// data once one of its admins approves them over OAuth. This file is the
// registry: each app's configuration, its client secret, and the scope catalog.
// The OAuth codes and the per-org grants are in oauth.go.

// Integration statuses. Only an active integration can be connected or used.
const (
	IntegrationPending  = "pending"
	IntegrationActive   = "active"
	IntegrationDisabled = "disabled"
)

// Scope names. Each one stands for code that enforces it, so the catalog lives
// here rather than in the database.
const (
	// ScopeOrgRepeatersRead reads the list of an organization's repeaters.
	ScopeOrgRepeatersRead = "org.repeaters:read"
)

// IntegrationScope is one entry in the scope catalog. Description is what the
// consent screen tells an org admin the integration will be able to do.
type IntegrationScope struct {
	Name        string
	Description string
}

// IntegrationScopes is the catalog of every scope an integration can be granted.
var IntegrationScopes = []IntegrationScope{
	{
		Name: ScopeOrgRepeatersRead,
		Description: "See the organization's repeaters: their names, public keys, and links to " +
			"their pages in MeshTender, including pages only members can open.",
	},
}

// MaxIntegrationsPerOwner caps how many integrations one member can register.
const MaxIntegrationsPerOwner = 10

// MaxRedirectURIs caps how many redirect URIs an integration can list.
const MaxRedirectURIs = 5

var (
	// ErrIntegrationLimit is returned when the owner already has
	// MaxIntegrationsPerOwner integrations.
	ErrIntegrationLimit = errors.New("store: integration limit reached")
	// ErrUnknownScope is returned for a scope that isn't in IntegrationScopes.
	ErrUnknownScope = errors.New("store: unknown scope")
	// ErrTooManyRedirectURIs is returned for more than MaxRedirectURIs.
	ErrTooManyRedirectURIs = errors.New("store: too many redirect URIs")
)

// NormalizeScopes checks every scope is in the catalog and returns them sorted
// with duplicates removed, so stored scope lists compare cleanly.
func NormalizeScopes(scopes []string) ([]string, error) {
	out := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		if !slices.ContainsFunc(IntegrationScopes, func(s IntegrationScope) bool { return s.Name == sc }) {
			return nil, fmt.Errorf("%w: %q", ErrUnknownScope, sc)
		}
		out = append(out, sc)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// ScopesNamed looks up the catalog entries for scopes, in catalog order,
// skipping any the catalog no longer has.
func ScopesNamed(scopes []string) []IntegrationScope {
	var out []IntegrationScope
	for _, sc := range IntegrationScopes {
		if slices.Contains(scopes, sc.Name) {
			out = append(out, sc)
		}
	}
	return out
}

// IntegrationDetails are the fields an integration's owner edits. URLs are
// validated by the caller; the store only enforces lengths and counts.
type IntegrationDetails struct {
	Name         string
	Description  string
	HomepageURL  string
	RedirectURIs []string
	InitiateURL  string
}

// Integration is a registered app.
type Integration struct {
	ID       int64
	ClientID string
	IntegrationDetails
	// OwnerID is the member who registered it; nil once they delete their account.
	OwnerID       *int64
	AllowedScopes []string
	// HasSecret is false until the owner first generates a client secret.
	HasSecret       bool
	SecretRotatedAt *time.Time
	Status          string
	ApprovedBy      *int64
	ApprovedAt      *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const integrationColumns = `id, client_id, name, description, homepage_url, redirect_uris, initiate_url,
	owner_id, allowed_scopes, secret_hash IS NOT NULL, secret_rotated_at, status, approved_by,
	approved_at, created_at, updated_at`

// scanIntegration scans integrationColumns, then any extra columns after them.
func scanIntegration(r pgx.Row, extra ...any) (Integration, error) {
	var i Integration
	err := r.Scan(append([]any{&i.ID, &i.ClientID, &i.Name, &i.Description, &i.HomepageURL,
		&i.RedirectURIs, &i.InitiateURL, &i.OwnerID, &i.AllowedScopes, &i.HasSecret,
		&i.SecretRotatedAt, &i.Status, &i.ApprovedBy, &i.ApprovedAt, &i.CreatedAt, &i.UpdatedAt},
		extra...)...)
	return i, err
}

// scanIntegrationRow adapts scanIntegration to collectRows.
func scanIntegrationRow(r pgx.Row) (Integration, error) { return scanIntegration(r) }

func checkIntegrationDetails(d IntegrationDetails) error {
	if len(d.RedirectURIs) > MaxRedirectURIs {
		return ErrTooManyRedirectURIs
	}
	return nil
}

// CreateIntegration registers a new, pending integration owned by ownerID, with
// a fresh client_id and no secret yet.
func (s *Store) CreateIntegration(ctx context.Context, ownerID int64, d IntegrationDetails) (Integration, error) {
	if err := checkIntegrationDetails(d); err != nil {
		return Integration{}, err
	}
	clientID, err := randomPublicID()
	if err != nil {
		return Integration{}, err
	}
	var out Integration
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		// Lock the owner's row so two concurrent creates can't both pass the cap.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, ownerID); err != nil {
			return fmt.Errorf("lock owner: %w", err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM integrations WHERE owner_id = $1`, ownerID).Scan(&n); err != nil {
			return fmt.Errorf("count integrations: %w", err)
		}
		if n >= MaxIntegrationsPerOwner {
			return ErrIntegrationLimit
		}
		out, err = scanIntegration(tx.QueryRow(ctx, `
			INSERT INTO integrations (client_id, name, description, homepage_url, redirect_uris, initiate_url, owner_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING `+integrationColumns,
			clientID, d.Name, d.Description, d.HomepageURL, nonNilStrings(d.RedirectURIs), d.InitiateURL, ownerID))
		if err != nil {
			return fmt.Errorf("create integration: %w", err)
		}
		return nil
	})
	return out, err
}

// GetIntegration returns one integration by id.
func (s *Store) GetIntegration(ctx context.Context, id int64) (Integration, error) {
	i, err := scanIntegration(s.pool.QueryRow(ctx,
		`SELECT `+integrationColumns+` FROM integrations WHERE id = $1`, id))
	return i, notFoundOr(err, "get integration")
}

// GetIntegrationByClientID returns the integration with this OAuth client_id.
func (s *Store) GetIntegrationByClientID(ctx context.Context, clientID string) (Integration, error) {
	i, err := scanIntegration(s.pool.QueryRow(ctx,
		`SELECT `+integrationColumns+` FROM integrations WHERE client_id = $1`, clientID))
	return i, notFoundOr(err, "get integration")
}

// ListOwnedIntegrations returns the integrations ownerID registered, by name.
// Bounded by MaxIntegrationsPerOwner.
func (s *Store) ListOwnedIntegrations(ctx context.Context, ownerID int64) ([]Integration, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+integrationColumns+` FROM integrations
		WHERE owner_id = $1 ORDER BY lower(name), id`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list owned integrations: %w", err)
	}
	return collectRows(rows, scanIntegrationRow)
}

// UpdateIntegrationDetails saves the owner-editable fields. It only touches an
// integration ownerID owns; anyone else's is ErrNotFound.
func (s *Store) UpdateIntegrationDetails(ctx context.Context, id, ownerID int64, d IntegrationDetails) (Integration, error) {
	if err := checkIntegrationDetails(d); err != nil {
		return Integration{}, err
	}
	i, err := scanIntegration(s.pool.QueryRow(ctx, `
		UPDATE integrations SET name = $3, description = $4, homepage_url = $5, redirect_uris = $6,
			initiate_url = $7, updated_at = now()
		WHERE id = $1 AND owner_id = $2
		RETURNING `+integrationColumns,
		id, ownerID, d.Name, d.Description, d.HomepageURL, nonNilStrings(d.RedirectURIs), d.InitiateURL))
	return i, notFoundOr(err, "update integration")
}

// RotateIntegrationSecret gives an integration ownerID owns a new client secret
// and returns it. It's the only time the secret exists outside the client: only
// its hash is stored, and the old one stops working immediately.
func (s *Store) RotateIntegrationSecret(ctx context.Context, id, ownerID int64) (string, error) {
	secret, err := randomToken()
	if err != nil {
		return "", err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE integrations SET secret_hash = $3, secret_rotated_at = now(), updated_at = now()
		WHERE id = $1 AND owner_id = $2`, id, ownerID, hashToken(secret))
	if err != nil {
		return "", fmt.Errorf("rotate integration secret: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return "", ErrNotFound
	}
	return secret, nil
}

// AuthenticateIntegration checks an OAuth client's credentials. ok is false for
// an unknown client, a wrong secret, or one that never had a secret; the
// integration's status is the caller's to check.
func (s *Store) AuthenticateIntegration(ctx context.Context, clientID, secret string) (Integration, bool, error) {
	var stored *string
	i, err := scanIntegration(s.pool.QueryRow(ctx,
		`SELECT `+integrationColumns+`, secret_hash FROM integrations WHERE client_id = $1`, clientID), &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return Integration{}, false, nil
	}
	if err != nil {
		return Integration{}, false, fmt.Errorf("authenticate integration: %w", err)
	}
	if stored == nil || subtle.ConstantTimeCompare([]byte(*stored), []byte(hashToken(secret))) != 1 {
		return Integration{}, false, nil
	}
	return i, true, nil
}

// ApproveIntegration makes an integration active, allowed to ask for scopes, and
// records which site admin approved it. Re-approving replaces the scopes.
func (s *Store) ApproveIntegration(ctx context.Context, id, adminID int64, scopes []string) error {
	scopes, err := NormalizeScopes(scopes)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE integrations SET status = 'active', allowed_scopes = $3, approved_by = $2,
			approved_at = now(), updated_at = now()
		WHERE id = $1`, id, adminID, scopes)
	if err != nil {
		return fmt.Errorf("approve integration: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DisableIntegration turns an integration off. Its grants stay on record but
// stop working (GrantForToken only matches active integrations), and no org can
// connect it until it's approved again.
func (s *Store) DisableIntegration(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE integrations SET status = 'disabled', updated_at = now() WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("disable integration: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// nonNilStrings turns a nil slice into an empty one, since the TEXT[] columns
// are NOT NULL.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// IntegrationsPageSize is how many integrations one admin list page shows.
const IntegrationsPageSize = 50

// IntegrationListing is an integration as the site admin sees it: with its
// owner's username ("" once they've deleted their account) and how many
// organizations have it connected right now.
type IntegrationListing struct {
	Integration
	OwnerUsername string
	ConnectedOrgs int
}

const integrationListingSelect = `SELECT ` + integrationColumns + `,
	coalesce((SELECT u.username FROM users u WHERE u.id = integrations.owner_id), ''),
	(SELECT count(*) FROM integration_grants g
	 WHERE g.integration_id = integrations.id AND g.revoked_at IS NULL)
	FROM integrations`

func scanIntegrationListing(r pgx.Row) (IntegrationListing, error) {
	var l IntegrationListing
	i, err := scanIntegration(r, &l.OwnerUsername, &l.ConnectedOrgs)
	l.Integration = i
	return l, err
}

// ListIntegrationsPage returns one page of every integration, newest first,
// optionally only those with status, keyset-paginated on id: pass the last
// id of the previous page as beforeID (0 for the first page). more is true
// when another page follows.
func (s *Store) ListIntegrationsPage(ctx context.Context, status string, beforeID int64) (page []IntegrationListing, more bool, err error) {
	rows, err := s.pool.Query(ctx, integrationListingSelect+`
		WHERE ($1 = '' OR status = $1) AND ($2 = 0 OR id < $2)
		ORDER BY id DESC
		LIMIT $3`, status, beforeID, IntegrationsPageSize+1)
	if err != nil {
		return nil, false, fmt.Errorf("list integrations: %w", err)
	}
	page, err = collectRows(rows, scanIntegrationListing)
	if err != nil {
		return nil, false, fmt.Errorf("list integrations: %w", err)
	}
	if len(page) > IntegrationsPageSize {
		return page[:IntegrationsPageSize], true, nil
	}
	return page, false, nil
}

// GetIntegrationListing returns one integration, by client_id, as the admin
// sees it.
func (s *Store) GetIntegrationListing(ctx context.Context, clientID string) (IntegrationListing, error) {
	l, err := scanIntegrationListing(s.pool.QueryRow(ctx,
		integrationListingSelect+` WHERE client_id = $1`, clientID))
	return l, notFoundOr(err, "get integration")
}

// SetIntegrationOwner hands an integration to another member: for when its
// owner deleted their account, or someone else takes it over. It doesn't
// check the new owner's MaxIntegrationsPerOwner; a site admin decides.
func (s *Store) SetIntegrationOwner(ctx context.Context, id, ownerID int64) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE integrations SET owner_id = $2, updated_at = now() WHERE id = $1`, id, ownerID)
	if err != nil {
		return fmt.Errorf("set integration owner: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
