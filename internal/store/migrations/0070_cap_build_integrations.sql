-- +goose Up
-- cap_build_integrations lets a member register third-party integrations
-- (migration 0069) from their account settings. Unlike the other two
-- capabilities it opens nothing in the admin area: it's handed to an outside
-- developer, who should see their own integrations and nothing else.
ALTER TABLE users ADD COLUMN cap_build_integrations BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE users DROP COLUMN cap_build_integrations;
