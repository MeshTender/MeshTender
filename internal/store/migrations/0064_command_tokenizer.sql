-- +goose Up
-- How the firmware splits a command into words, so the console can count
-- arguments the same way the device does (the authorization boundary is the
-- exact command-words + argument-count tuple; see resolveCommand).
--
--   plain   Upstream MeshCore: every command splits on bare spaces and a double
--           quote is an ordinary character in the word it touches
--           (CommonCLI.cpp takeToken / Utils::parseTextParts(…, ' ')).
--           `region def "na ny wny"` is [region, def, "na, ny, wny"].
--   quoted  The jhuebert fork's own command families (CliUtil.h nextToken):
--           spaces inside double quotes stay in the word, the quote characters
--           are stripped wherever they appear, and an odd number of quotes is
--           refused. `filter chan del "My Chan"` is [filter, chan, del, My Chan].
--
-- Every existing row is upstream syntax, hence the default. The firmware
-- dispatches on the first word, so all rows sharing a first word must share a
-- tokenizer (enforced by TestCommandTokenizerConsistent).
ALTER TABLE command_catalog ADD COLUMN tokenizer TEXT NOT NULL DEFAULT 'plain';
ALTER TABLE command_catalog ADD CONSTRAINT command_tokenizer_valid CHECK (tokenizer IN ('plain', 'quoted'));

-- +goose Down
ALTER TABLE command_catalog DROP CONSTRAINT command_tokenizer_valid;
ALTER TABLE command_catalog DROP COLUMN tokenizer;
