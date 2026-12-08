-- +goose Up
-- The MeshTender relay protocol an org's admin says the observer speaks, for
-- software that can relay but doesn't run MeshTender's firmware (which reports
-- "-meshtender-" in its version and needs no setting). NULL means detect it
-- from the firmware. Which versions are valid is checked in Go
-- (relay.Versions), so a new version needs no migration.
ALTER TABLE org_observers ADD COLUMN relay_protocol INTEGER CHECK (relay_protocol > 0);

-- +goose Down
ALTER TABLE org_observers DROP COLUMN relay_protocol;
