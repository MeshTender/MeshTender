-- +goose Up
-- `setperm <pubkey>` (0017's setperm.remove) never worked: MyMesh::handleCommand
-- looks for the space before a level and replies "Err - bad params" without one
-- (simple_repeater/MyMesh.cpp, upstream and the jhuebert fork alike). Removal
-- is `setperm <pubkey> 0`: the guest role isn't persisted, so
-- ClientACL::applyPermissions deletes the entry instead of storing it. That
-- form is two words, so it is setperm.set, which carries the same tiers — no
-- grant loses anything that ever worked. Grants of the dead row cascade away;
-- logged commands and profile steps keep their text (ON DELETE SET NULL).
DELETE FROM command_catalog WHERE key = 'setperm.remove';

UPDATE command_catalog
   SET args = '0 removes the entry, 3 admin (1, 2 room servers only)',
       description = 'Adds, updates or removes (level 0) an ACL entry for a public key'
 WHERE key = 'setperm.set';

-- +goose Down
UPDATE command_catalog
   SET args = '0 guest, 3 admin (1,2 room servers only)',
       description = 'Adds or updates an ACL entry for a public key'
 WHERE key = 'setperm.set';

INSERT INTO command_catalog (key, template, category, args, arity, description, feature, operation, risky, in_share_default, org_member_allowed, org_admin_allowed) VALUES
  ('setperm.remove', 'setperm <pubkey>', 'config', 'pubkey', 1, 'Removes the ACL entry for a public key', 'Access', 'delete', FALSE, TRUE, FALSE, TRUE);
