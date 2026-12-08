package store

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Channel forwards (channel_forwards, migration 0062) are what the UI calls
// Relays: an org's channel — Public, or one of its org_channels — posted to a
// webhook as its approved observers hear it. "Relay" in code is the observer
// relay, hence the different name.

// ForwardKindDiscord is a Discord webhook, the only kind so far.
const ForwardKindDiscord = "discord"

// MaxChannelForwards caps an org's relays: MaxOrgChannels plus Public, each to
// one webhook, is more than any org has asked for.
const MaxChannelForwards = MaxOrgChannels + 1

// MaxForwardError bounds the stored failure reason (characters).
const MaxForwardError = 200

// ErrForwardLimit is returned when the org already has MaxChannelForwards.
var ErrForwardLimit = errors.New("store: organization relay limit reached")

// ChannelForward is one of an org's relays.
type ChannelForward struct {
	ID int64
	// OrgChannelID is the channel relayed; nil is the Public channel.
	OrgChannelID *int64
	// ChannelName is the org channel's name ("" for Public). Read only.
	ChannelName string
	Kind        string
	// WebhookSealed is the webhook URL sealed with the master key
	// (internal/secretbox); WebhookHash is the URL's SHA-256. On update, a nil
	// WebhookSealed keeps the stored webhook.
	WebhookSealed []byte
	WebhookHash   []byte
	ShowChannel   bool
	ShowPath      bool
	// FailedAt is when the webhook refused us for good (nil while working),
	// and LastError why. Read only; see MarkForwardWebhookFailed.
	FailedAt  *time.Time
	LastError string
}

// ActiveForward is a working relay as the forwarder needs it: the org, and the
// channel's name and sealed key (both empty for Public; a hashtag channel has
// a name and no key).
type ActiveForward struct {
	ChannelForward
	OrgID         int64
	ChannelSecret []byte
}

const channelForwardColumns = `f.id, f.org_channel_id, coalesce(c.name, ''), f.kind, f.webhook_sealed,
	f.webhook_hash, f.show_channel, f.show_path, f.failed_at, f.last_error`

const channelForwardFrom = ` FROM channel_forwards f LEFT JOIN org_channels c ON c.id = f.org_channel_id`

func scanChannelForward(r pgx.Row, extra ...any) (ChannelForward, error) {
	var f ChannelForward
	err := r.Scan(append([]any{&f.ID, &f.OrgChannelID, &f.ChannelName, &f.Kind, &f.WebhookSealed,
		&f.WebhookHash, &f.ShowChannel, &f.ShowPath, &f.FailedAt, &f.LastError}, extra...)...)
	return f, err
}

// ListChannelForwards returns an org's relays in ListOrgChannels order, after
// Public. Bounded by MaxChannelForwards.
func (s *Store) ListChannelForwards(ctx context.Context, orgID int64) ([]ChannelForward, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+channelForwardColumns+channelForwardFrom+`
		WHERE f.org_id = $1
		ORDER BY f.org_channel_id IS NOT NULL, left(c.name, 1) <> '#', lower(c.name), f.id`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list channel forwards: %w", err)
	}
	return collectRows(rows, func(r pgx.Row) (ChannelForward, error) { return scanChannelForward(r) })
}

// GetChannelForward returns one of an org's relays, or ErrNotFound.
func (s *Store) GetChannelForward(ctx context.Context, orgID, forwardID int64) (*ChannelForward, error) {
	f, err := scanChannelForward(s.pool.QueryRow(ctx, `SELECT `+channelForwardColumns+channelForwardFrom+`
		WHERE f.id = $1 AND f.org_id = $2`, forwardID, orgID))
	if err != nil {
		return nil, notFoundOr(err, "get channel forward")
	}
	return &f, nil
}

// CreateChannelForward adds a relay to an org. Returns ErrForwardLimit at the
// cap, ErrDuplicate when the org already relays that channel to that webhook,
// or ErrNotFound when the channel isn't the org's.
func (s *Store) CreateChannelForward(ctx context.Context, orgID int64, f ChannelForward) (int64, error) {
	var id int64
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM organizations WHERE id = $1 FOR UPDATE`, orgID); err != nil {
			return fmt.Errorf("lock org: %w", err)
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM channel_forwards WHERE org_id = $1`, orgID).Scan(&count); err != nil {
			return fmt.Errorf("count forwards: %w", err)
		}
		if count >= MaxChannelForwards {
			return ErrForwardLimit
		}
		return tx.QueryRow(ctx, `
			INSERT INTO channel_forwards (org_id, org_channel_id, kind, webhook_sealed, webhook_hash,
				show_channel, show_path)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			orgID, f.OrgChannelID, f.Kind, f.WebhookSealed, f.WebhookHash, f.ShowChannel, f.ShowPath).Scan(&id)
	})
	switch {
	case isUniqueViolation(err):
		return 0, ErrDuplicate
	case isForeignKeyViolation(err):
		return 0, ErrNotFound
	case errors.Is(err, ErrForwardLimit):
		return 0, err
	case err != nil:
		return 0, fmt.Errorf("create channel forward: %w", err)
	}
	return id, nil
}

// UpdateChannelForward replaces one of an org's relays. A nil f.WebhookSealed
// keeps the stored webhook (the form never shows it back); a new one clears a
// recorded failure. Returns ErrNotFound (the relay, or a channel not the
// org's) or ErrDuplicate.
func (s *Store) UpdateChannelForward(ctx context.Context, orgID, forwardID int64, f ChannelForward) error {
	newHook := f.WebhookSealed != nil
	tag, err := s.pool.Exec(ctx, `
		UPDATE channel_forwards SET org_channel_id = $3, show_channel = $4, show_path = $5,
			kind = CASE WHEN $6 THEN $7 ELSE kind END,
			webhook_sealed = CASE WHEN $6 THEN $8 ELSE webhook_sealed END,
			webhook_hash = CASE WHEN $6 THEN $9 ELSE webhook_hash END,
			failed_at = CASE WHEN $6 THEN NULL ELSE failed_at END,
			last_error = CASE WHEN $6 THEN '' ELSE last_error END
		WHERE id = $1 AND org_id = $2`,
		forwardID, orgID, f.OrgChannelID, f.ShowChannel, f.ShowPath,
		newHook, f.Kind, f.WebhookSealed, f.WebhookHash)
	switch {
	case isUniqueViolation(err):
		return ErrDuplicate
	case isForeignKeyViolation(err):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("update channel forward: %w", err)
	case tag.RowsAffected() == 0:
		return ErrNotFound
	}
	return nil
}

// DeleteChannelForward removes one of an org's relays, or returns ErrNotFound.
func (s *Store) DeleteChannelForward(ctx context.Context, orgID, forwardID int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM channel_forwards WHERE id = $1 AND org_id = $2`, forwardID, orgID)
	if err != nil {
		return fmt.Errorf("delete channel forward: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListActiveForwards returns every working relay across all orgs, for the
// forwarder to cache. Bounded by MaxChannelForwards per org.
func (s *Store) ListActiveForwards(ctx context.Context) ([]ActiveForward, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+channelForwardColumns+`, f.org_id, c.secret_sealed`+
		channelForwardFrom+` WHERE f.failed_at IS NULL ORDER BY f.org_id, f.id`)
	if err != nil {
		return nil, fmt.Errorf("list active forwards: %w", err)
	}
	return collectRows(rows, func(r pgx.Row) (ActiveForward, error) {
		var a ActiveForward
		var err error
		a.ChannelForward, err = scanChannelForward(r, &a.OrgID, &a.ChannelSecret)
		return a, err
	})
}

// MarkForwardWebhookFailed records that a webhook refused us for good, on
// every relay that uses it (in any org: it's the same webhook), so they stop
// until given a new URL. reason is cut to MaxForwardError characters.
func (s *Store) MarkForwardWebhookFailed(ctx context.Context, webhookHash []byte, reason string, at time.Time) error {
	if utf8.RuneCountInString(reason) > MaxForwardError {
		reason = string([]rune(reason)[:MaxForwardError])
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE channel_forwards SET failed_at = $2, last_error = $3
		WHERE webhook_hash = $1 AND failed_at IS NULL`, webhookHash, at, reason); err != nil {
		return fmt.Errorf("mark forward webhook failed: %w", err)
	}
	return nil
}
