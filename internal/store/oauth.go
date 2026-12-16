package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The OAuth side of integrations (migration 0069): the single-use authorization
// codes an org admin's approval produces, and the per-org grants (with their
// bearer tokens) that redeeming a code creates. The flow is the authorization
// code grant with PKCE (RFC 6749 §4.1, RFC 7636), S256 only.

// OAuthCodeTTL is how long an authorization code stays redeemable. The client
// redeems it straight from its callback, so this only covers a round trip.
const OAuthCodeTTL = 60 * time.Second

// grantTouchInterval is how stale last_used_at must be before a request updates
// it, so a busy integration doesn't write on every call.
const grantTouchInterval = time.Minute

var (
	// ErrOAuthNotAllowed is returned when a code can't be issued: the
	// integration isn't active, a scope isn't allowed for it, the redirect URI
	// isn't registered, the code challenge is malformed, or the user isn't an
	// admin of the org.
	ErrOAuthNotAllowed = errors.New("store: oauth request not allowed")
	// ErrInvalidGrant is returned when a code can't be redeemed: unknown,
	// expired, already used, issued to another client, a different redirect
	// URI, or a code verifier that doesn't match.
	ErrInvalidGrant = errors.New("store: invalid grant")
)

// OAuthCodeRequest is an org admin's approval, ready to become a code.
type OAuthCodeRequest struct {
	IntegrationID int64
	OrgID         int64
	UserID        int64
	RedirectURI   string
	CodeChallenge string
	Scopes        []string
}

// IntegrationGrant is an organization's consent to one integration.
type IntegrationGrant struct {
	ID            int64
	IntegrationID int64
	OrgID         int64
	Scopes        []string
	// ApprovedBy is the admin who approved it; nil once they delete their account.
	ApprovedBy *int64
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// IssuedGrant is a new grant and the bearer token for it. The token exists in
// plain text only here; the store keeps its hash.
type IssuedGrant struct {
	Token string
	Grant IntegrationGrant
	// OrgPublicID is the ID this integration knows the org by: random, its own,
	// and unchanged by renames or reconnecting (migration 0071).
	OrgPublicID string
}

const grantColumns = `g.id, g.integration_id, g.org_id, g.scopes, g.approved_by, g.created_at, g.last_used_at`

func scanGrant(r pgx.Row) (IntegrationGrant, error) {
	var g IntegrationGrant
	err := r.Scan(&g.ID, &g.IntegrationID, &g.OrgID, &g.Scopes, &g.ApprovedBy, &g.CreatedAt, &g.LastUsedAt)
	return g, err
}

// ValidPKCEChallenge reports whether c could be an S256 code challenge: the
// unpadded base64url encoding of a SHA-256, which is always 43 characters.
func ValidPKCEChallenge(c string) bool {
	b, err := base64.RawURLEncoding.DecodeString(c)
	return err == nil && len(b) == sha256.Size && len(c) == 43
}

// validPKCEVerifier reports whether v is a well-formed code verifier: 43 to 128
// unreserved characters (RFC 7636 §4.1).
func validPKCEVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for _, c := range []byte(v) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// PKCEChallenge is the S256 code challenge for verifier.
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// CreateOAuthCode records an org admin's approval and returns the code to send
// back to the integration. The handler checks all of this first to show a
// helpful error; the store checks it again, in the INSERT, as the backstop.
func (s *Store) CreateOAuthCode(ctx context.Context, req OAuthCodeRequest) (string, error) {
	scopes, err := NormalizeScopes(req.Scopes)
	if err != nil {
		return "", err
	}
	if len(scopes) == 0 || !ValidPKCEChallenge(req.CodeChallenge) {
		return "", ErrOAuthNotAllowed
	}
	code, err := randomToken()
	if err != nil {
		return "", err
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO oauth_codes (code_hash, integration_id, org_id, user_id, redirect_uri,
			code_challenge, scopes, expires_at)
		SELECT $1, i.id, $3, $4, $5, $6, $7, now() + $8::interval
		FROM integrations i
		WHERE i.id = $2 AND i.status = 'active'
		  AND $7 <@ i.allowed_scopes
		  AND $5 = ANY (i.redirect_uris)
		  AND EXISTS (SELECT 1 FROM org_members m
		              WHERE m.org_id = $3 AND m.user_id = $4 AND m.role = 'admin')`,
		hashToken(code), req.IntegrationID, req.OrgID, req.UserID, req.RedirectURI,
		req.CodeChallenge, scopes, OAuthCodeTTL)
	if err != nil {
		return "", fmt.Errorf("create oauth code: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return "", ErrOAuthNotAllowed
	}
	return code, nil
}

// ExchangeOAuthCode redeems a code for a grant on behalf of integrationID (the
// client that authenticated). The code is spent whether or not the rest checks
// out, so a wrong verifier can't be retried. The new grant replaces any the org
// already had for this integration. It fails with ErrInvalidGrant if the
// integration has been disabled, or the approving user is no longer an admin of
// the org, since the code was issued.
func (s *Store) ExchangeOAuthCode(ctx context.Context, integrationID int64, code, redirectURI, verifier string) (IssuedGrant, error) {
	var (
		orgID, userID        int64
		storedURI, challenge string
		scopes               []string
	)
	err := s.pool.QueryRow(ctx, `
		DELETE FROM oauth_codes
		WHERE code_hash = $1 AND integration_id = $2 AND expires_at > now()
		RETURNING org_id, user_id, redirect_uri, code_challenge, scopes`,
		hashToken(code), integrationID).Scan(&orgID, &userID, &storedURI, &challenge, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return IssuedGrant{}, ErrInvalidGrant
	}
	if err != nil {
		return IssuedGrant{}, fmt.Errorf("redeem oauth code: %w", err)
	}
	if storedURI != redirectURI || !validPKCEVerifier(verifier) ||
		subtle.ConstantTimeCompare([]byte(PKCEChallenge(verifier)), []byte(challenge)) != 1 {
		return IssuedGrant{}, ErrInvalidGrant
	}

	token, err := randomToken()
	if err != nil {
		return IssuedGrant{}, err
	}
	var out IssuedGrant
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE integration_grants SET revoked_at = now()
			WHERE integration_id = $1 AND org_id = $2 AND revoked_at IS NULL`,
			integrationID, orgID); err != nil {
			return fmt.Errorf("revoke previous grant: %w", err)
		}
		g, err := scanGrant(tx.QueryRow(ctx, `
			INSERT INTO integration_grants AS g (integration_id, org_id, scopes, approved_by, token_hash)
			SELECT i.id, $2, $3, $4, $5
			FROM integrations i
			WHERE i.id = $1 AND i.status = 'active'
			  AND EXISTS (SELECT 1 FROM org_members m
			              WHERE m.org_id = $2 AND m.user_id = $4 AND m.role = 'admin')
			RETURNING `+grantColumns,
			integrationID, orgID, scopes, userID, hashToken(token)))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidGrant
		}
		if err != nil {
			return fmt.Errorf("create grant: %w", err)
		}
		publicID, err := randomPublicID()
		if err != nil {
			return err
		}
		// The no-op update makes RETURNING give back an ID that already exists.
		if err := tx.QueryRow(ctx, `
			INSERT INTO integration_org_ids (integration_id, org_id, public_id) VALUES ($1, $2, $3)
			ON CONFLICT (integration_id, org_id) DO UPDATE SET public_id = integration_org_ids.public_id
			RETURNING public_id`, integrationID, orgID, publicID).Scan(&publicID); err != nil {
			return fmt.Errorf("org public id: %w", err)
		}
		out = IssuedGrant{Token: token, Grant: g, OrgPublicID: publicID}
		return nil
	})
	return out, err
}

// GrantForToken returns the live grant a bearer token carries: not revoked, and
// its integration still active. Anything else is ErrNotFound. It records the
// use, at most once per grantTouchInterval.
func (s *Store) GrantForToken(ctx context.Context, token string) (IntegrationGrant, error) {
	g, err := scanGrant(s.pool.QueryRow(ctx, `SELECT `+grantColumns+`
		FROM integration_grants g JOIN integrations i ON i.id = g.integration_id
		WHERE g.token_hash = $1 AND g.revoked_at IS NULL AND i.status = 'active'`, hashToken(token)))
	if err != nil {
		return IntegrationGrant{}, notFoundOr(err, "grant for token")
	}
	if g.LastUsedAt == nil || time.Since(*g.LastUsedAt) > grantTouchInterval {
		if _, err := s.pool.Exec(ctx,
			`UPDATE integration_grants SET last_used_at = now() WHERE id = $1`, g.ID); err != nil {
			return IntegrationGrant{}, fmt.Errorf("touch grant: %w", err)
		}
	}
	return g, nil
}

// RevokeGrantToken revokes the grant a token carries, on behalf of the
// integration it was issued to (RFC 7009). revoked is false when there was
// nothing to revoke, which the endpoint doesn't distinguish.
func (s *Store) RevokeGrantToken(ctx context.Context, integrationID int64, token string) (revoked bool, err error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE integration_grants SET revoked_at = now()
		WHERE token_hash = $1 AND integration_id = $2 AND revoked_at IS NULL`,
		hashToken(token), integrationID)
	if err != nil {
		return false, fmt.Errorf("revoke grant token: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// PruneOAuthCodes deletes expired authorization codes. Redeeming deletes a code,
// so only abandoned ones are left for this. Index-assisted by oauth_codes_expires_idx.
func (s *Store) PruneOAuthCodes(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM oauth_codes WHERE expires_at < now()`)
	if err != nil {
		return 0, fmt.Errorf("prune oauth codes: %w", err)
	}
	return tag.RowsAffected(), nil
}

// MaxConnectableIntegrations bounds the integrations an org settings page
// offers. Each needs a site admin's approval, so there are only ever a few.
const MaxConnectableIntegrations = 100

// OrgConnection is an integration an organization has connected: the grant
// and what the org's admins need to recognize it.
type OrgConnection struct {
	Integration Integration
	Grant       IntegrationGrant
	// ApprovedByUsername is who connected it; "" once their account is gone.
	ApprovedByUsername string
}

// ListOrgConnections returns the integrations an org has connected (its
// unrevoked grants), by name. At most one grant per integration, so this is
// bounded by how many integrations exist.
func (s *Store) ListOrgConnections(ctx context.Context, orgID int64) ([]OrgConnection, error) {
	rows, err := s.pool.Query(ctx, `
		WITH g AS (
			SELECT id AS g_id, integration_id AS g_integration, org_id AS g_org, scopes AS g_scopes,
			       approved_by AS g_approved_by, created_at AS g_created, last_used_at AS g_last_used
			FROM integration_grants WHERE org_id = $1 AND revoked_at IS NULL)
		SELECT `+integrationColumns+`, g_id, g_integration, g_org, g_scopes, g_approved_by, g_created, g_last_used,
		       COALESCE((SELECT username FROM users WHERE users.id = g_approved_by), '')
		FROM integrations JOIN g ON g_integration = integrations.id
		ORDER BY lower(name), integrations.id`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list org connections: %w", err)
	}
	return collectRows(rows, func(r pgx.Row) (OrgConnection, error) {
		var c OrgConnection
		g := &c.Grant
		i, err := scanIntegration(r, &g.ID, &g.IntegrationID, &g.OrgID, &g.Scopes, &g.ApprovedBy,
			&g.CreatedAt, &g.LastUsedAt, &c.ApprovedByUsername)
		c.Integration = i
		return c, err
	})
}

// ListConnectableIntegrations returns the active integrations an org hasn't
// connected, by name, up to MaxConnectableIntegrations.
func (s *Store) ListConnectableIntegrations(ctx context.Context, orgID int64) ([]Integration, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+integrationColumns+` FROM integrations
		WHERE status = 'active'
		  AND NOT EXISTS (SELECT 1 FROM integration_grants g
		                  WHERE g.integration_id = integrations.id AND g.org_id = $1 AND g.revoked_at IS NULL)
		ORDER BY lower(name), id
		LIMIT $2`, orgID, MaxConnectableIntegrations)
	if err != nil {
		return nil, fmt.Errorf("list connectable integrations: %w", err)
	}
	return collectRows(rows, scanIntegrationRow)
}

// RevokeOrgGrant ends an org's grant: its token stops working at once.
// revoked is false when the org has no such live grant.
func (s *Store) RevokeOrgGrant(ctx context.Context, orgID, grantID int64) (revoked bool, err error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE integration_grants SET revoked_at = now()
		WHERE id = $1 AND org_id = $2 AND revoked_at IS NULL`, grantID, orgID)
	if err != nil {
		return false, fmt.Errorf("revoke org grant: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
