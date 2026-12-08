-- +goose Up
-- Relays (the UI's name; "forward" in code, since "relay" is the observer
-- relay): channel messages heard by an org's approved observers, posted to a
-- webhook. Only Discord webhooks so far; kind leaves room for others.
--
-- org_channel_id NULL is the Public channel, whose key is fixed and so never
-- stored; otherwise it's one of the org's own channels (the composite key
-- keeps it in the same org), and deleting the channel deletes its relays.
--
-- The webhook URL is a credential: it's sealed with the server's master key
-- (internal/secretbox) and never shown back. webhook_hash is its SHA-256 (the
-- URL carries a long random token, so an unsalted hash reveals nothing): it
-- lets several relays share a webhook — one send queue, one rate limit, and
-- one failure, recorded on every row with that hash — and stops the same
-- channel being relayed twice to the same webhook.
--
-- failed_at is set when the webhook refuses us for good (Discord deleted it or
-- revoked its token); a failed relay is skipped until it's given a new URL.
CREATE UNIQUE INDEX org_channels_org_id_id_idx ON org_channels (org_id, id);

CREATE TABLE channel_forwards (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id         BIGINT NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    org_channel_id BIGINT,
    kind           TEXT NOT NULL CHECK (kind IN ('discord')),
    webhook_sealed BYTEA NOT NULL,
    webhook_hash   BYTEA NOT NULL CHECK (octet_length(webhook_hash) = 32),
    show_channel   BOOLEAN NOT NULL DEFAULT false,
    show_path      BOOLEAN NOT NULL DEFAULT false,
    failed_at      TIMESTAMPTZ,
    last_error     TEXT NOT NULL DEFAULT '' CHECK (char_length(last_error) <= 200),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (org_id, org_channel_id) REFERENCES org_channels (org_id, id) ON DELETE CASCADE,
    UNIQUE NULLS NOT DISTINCT (org_id, org_channel_id, webhook_hash)
);
CREATE INDEX channel_forwards_webhook_hash_idx ON channel_forwards (webhook_hash);

-- +goose Down
DROP TABLE channel_forwards;
DROP INDEX org_channels_org_id_id_idx;
