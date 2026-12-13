-- +goose Up
-- `setperm <pubkey> <level>` is owner-only from here on, like `password`.
-- 0017 left it open on the grounds that the owner can always log back in with
-- the password, which covers lock-out but not escalation: `setperm
-- <their-companion-key> 3` makes the caller a full admin who can log in
-- without MeshTender, outside the catalog and the audit log — and run
-- `password` (locking the owner out), or on the jhuebert fork `fleet chan set`
-- (serial privilege). `setperm <MeshTender's key> 0` also drops MeshTender's
-- own ACL entry, cutting off every share and org user at once. Granting
-- setperm is granting every risky command.
--
-- Out of the one-off share default and the org-admin ceiling (which is
-- authoritative, so org admins lose it now). Existing explicit share grants
-- (share_commands) are left alone: an owner chose each one.
UPDATE command_catalog
   SET risky = TRUE, in_share_default = FALSE, org_member_allowed = FALSE, org_admin_allowed = FALSE
 WHERE key = 'setperm.set';

-- +goose Down
UPDATE command_catalog
   SET risky = FALSE, in_share_default = TRUE, org_member_allowed = FALSE, org_admin_allowed = TRUE
 WHERE key = 'setperm.set';
