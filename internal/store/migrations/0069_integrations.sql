-- +goose Up
-- Third-party integrations: outside apps that read an organization's data after
-- one of its admins approves them over OAuth 2.0 (authorization code + PKCE),
-- with MeshTender as the authorization server.
--
-- integrations holds every registered app's configuration. A member with the
-- build-integrations capability registers one; it stays 'pending' (unusable)
-- until a site admin approves it and chooses which scopes it may ask for. The
-- scope names are a catalog in Go (store.IntegrationScopes), because each one
-- stands for code that enforces it. The client secret is kept only as a hash:
-- we verify it, never read it back.
CREATE TABLE integrations (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    client_id         TEXT NOT NULL UNIQUE,
    name              TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    description       TEXT NOT NULL DEFAULT '' CHECK (char_length(description) <= 500),
    homepage_url      TEXT NOT NULL DEFAULT '',
    owner_id          BIGINT REFERENCES users(id) ON DELETE SET NULL,
    redirect_uris     TEXT[] NOT NULL DEFAULT '{}',
    initiate_url      TEXT NOT NULL DEFAULT '',
    allowed_scopes    TEXT[] NOT NULL DEFAULT '{}',
    secret_hash       TEXT,
    secret_rotated_at TIMESTAMPTZ,
    status            TEXT NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending', 'active', 'disabled')),
    approved_by       BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_at       TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX integrations_owner_idx ON integrations (owner_id);

-- integration_grants: an organization's consent to one integration, and the
-- bearer token that carries it. A grant belongs to the org, not to the admin
-- who approved it (approved_by is the record of who did). Revoking keeps the
-- row as that record; only one unrevoked grant per (integration, org).
CREATE TABLE integration_grants (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    integration_id BIGINT NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
    org_id         BIGINT NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    scopes         TEXT[] NOT NULL,
    approved_by    BIGINT REFERENCES users(id) ON DELETE SET NULL,
    token_hash     TEXT NOT NULL UNIQUE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at   TIMESTAMPTZ,
    revoked_at     TIMESTAMPTZ
);
CREATE UNIQUE INDEX integration_grants_active_idx
    ON integration_grants (integration_id, org_id) WHERE revoked_at IS NULL;
CREATE INDEX integration_grants_org_idx
    ON integration_grants (org_id) WHERE revoked_at IS NULL;

-- oauth_codes: the single-use authorization codes from the consent screen,
-- valid for about a minute. Redeeming one deletes it (DELETE … RETURNING), so
-- a replay finds nothing. Only the code's hash is stored.
CREATE TABLE oauth_codes (
    code_hash      TEXT PRIMARY KEY,
    integration_id BIGINT NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
    org_id         BIGINT NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    user_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    redirect_uri   TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    scopes         TEXT[] NOT NULL,
    expires_at     TIMESTAMPTZ NOT NULL
);
CREATE INDEX oauth_codes_expires_idx ON oauth_codes (expires_at);

-- +goose Down
DROP TABLE oauth_codes;
DROP TABLE integration_grants;
DROP TABLE integrations;
