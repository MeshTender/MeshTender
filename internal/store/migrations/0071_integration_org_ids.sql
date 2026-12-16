-- +goose Up
-- integration_org_ids: the ID an integration knows an organization by. Slugs
-- can be renamed, so an integration needs something stable to key its records
-- on. Each integration gets its own random ID for an organization, so the IDs
-- can't be compared across integrations or used to enumerate organizations.
-- Created the first time the org connects the integration, and kept through
-- disconnecting and reconnecting so the integration recognizes it.
CREATE TABLE integration_org_ids (
    integration_id BIGINT NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
    org_id         BIGINT NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    public_id      TEXT NOT NULL UNIQUE,
    PRIMARY KEY (integration_id, org_id)
);
CREATE INDEX integration_org_ids_org_idx ON integration_org_ids (org_id);

-- +goose Down
DROP TABLE integration_org_ids;
