-- +goose Up
-- Which firmware a repeater has been seen running, learned from its own replies
-- in the console (see core.firmwareEvidence): NULL until a reply says, then
-- 'jhuebert' when it answers one of the fork's own commands, or 'mainline' when
-- it answers one with upstream's "Unknown command". The newest evidence wins,
-- so a reflashed repeater corrects itself the next time it answers.
-- firmware_family_at is when that evidence arrived.
--
-- It only decides how the console presents the fork's commands (listed or
-- tucked away, warned about or not). It never gates authorization: a stale
-- record must not stop anyone from running a command.
ALTER TABLE repeaters ADD COLUMN firmware_family TEXT;
ALTER TABLE repeaters ADD COLUMN firmware_family_at TIMESTAMPTZ;
ALTER TABLE repeaters ADD CONSTRAINT repeater_firmware_family_valid
    CHECK (firmware_family IN ('mainline', 'jhuebert'));

-- +goose Down
ALTER TABLE repeaters DROP CONSTRAINT repeater_firmware_family_valid;
ALTER TABLE repeaters DROP COLUMN firmware_family_at;
ALTER TABLE repeaters DROP COLUMN firmware_family;
