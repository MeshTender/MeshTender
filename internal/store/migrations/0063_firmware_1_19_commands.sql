-- +goose Up
-- Catch the catalog up with MeshCore repeater firmware v1.18.0 → v1.19.0. The GPS
-- commands moved out of CommonCLI into CommonGpsPrefs::handleCommand (no longer
-- behind ENV_INCLUDE_GPS; without a GPS they reply "Error, gps provider not
-- found"). `gps on/off/sync/diag` keep their syntax. New commands reachable over
-- the mesh:
--   gps                         CommonGpsPrefs.cpp — status: on/off, activity, last
--                               fix age, continuous/periodic mode. Also answered
--                               in v1.18 (CommonCLI's `gps` fallback) but never
--                               cataloged.
--   gps fix                     last fix position, age, and acquisition time
--   gps fix_stats               time-to-first-fix stats
--   gps once / gps once -s      one-shot acquisition; -s also syncs the clock. The
--                               firmware only checks strstr(" -s"), so the exact
--                               `gps once -s` form is cataloged as its own row.
--   gps period [<v>]            acquisition period (0 = continuous; s/m/h/d
--                               suffix). Setting it also turns the GPS on.
--   gps firstfix [<v>]          first-fix timeout (0 = no limit, at most 1d)
--   get/set advert.loc          CommonCLI.cpp — the advert location policy,
--                               the same pref as `gps advert` but not GPS-gated
--   get/set ro.password         CommonCLI.cpp — read-only login password (must
--                               differ from admin/guest); `set ro.password` with
--                               no value clears it, hence variadic
--
-- Omitted, matching 0046:
--   gps guard [on|off|accept], gps fence [<m>], gps ref
--                               #ifdef GPS_GUARD — no shipped variant defines it
--   room.post <message>         room server only (simple_room_server)
--
-- Defaults follow the 0017 policy: non-risky reads/writes go to one-off shares
-- and org admins. The read-only password is a secret like the guest password, so
-- it's kept out of the org-admin ceiling (shares stay a strict superset).
INSERT INTO command_catalog (key, template, category, args, arity, description, feature, operation, risky, in_share_default, org_member_allowed, org_admin_allowed) VALUES
  ('gps.status',       'gps',                     'diag',   '',                             0, 'Shows GPS state, last fix age and acquisition mode',          'GPS',          'read',   FALSE, TRUE, FALSE, TRUE),
  ('gps.fix',          'gps fix',                 'diag',   '',                             0, 'Shows the last GPS fix position and its age',                 'GPS',          'read',   FALSE, TRUE, FALSE, TRUE),
  ('gps.fix_stats',    'gps fix_stats',           'diag',   '',                             0, 'Shows GPS time-to-first-fix statistics',                      'GPS',          'read',   FALSE, TRUE, FALSE, TRUE),
  ('gps.once',         'gps once',                'config', '',                             0, 'Starts a one-off GPS acquisition',                            'GPS',          'action', FALSE, TRUE, FALSE, TRUE),
  ('gps.once_sync',    'gps once -s',             'config', '',                             0, 'Starts a one-off GPS acquisition and syncs the clock from it', 'GPS',          'action', FALSE, TRUE, FALSE, TRUE),
  ('gps.period_get',   'gps period',              'get',    '',                             0, 'Reads the GPS acquisition period',                            'GPS',          'read',   FALSE, TRUE, FALSE, TRUE),
  ('gps.period_set',   'gps period <period>',     'config', '0 = continuous, e.g. 30m',     1, 'Sets the GPS acquisition period and turns the GPS on',        'GPS',          'write',  FALSE, TRUE, FALSE, TRUE),
  ('gps.firstfix_get', 'gps firstfix',            'get',    '',                             0, 'Reads the GPS first-fix timeout',                             'GPS',          'read',   FALSE, TRUE, FALSE, TRUE),
  ('gps.firstfix_set', 'gps firstfix <timeout>',  'config', '0 = no limit, up to 1d',       1, 'Sets the GPS first-fix timeout',                              'GPS',          'write',  FALSE, TRUE, FALSE, TRUE),
  ('get.advert_loc',   'get advert.loc',          'get',    '',                             0, 'Reads the advert location policy',                            'Location',     'read',   FALSE, TRUE, FALSE, TRUE),
  ('set.advert_loc',   'set advert.loc <policy>', 'config', 'none|share|prefs',             1, 'Sets the advert location policy',                             'Location',     'write',  FALSE, TRUE, FALSE, TRUE),
  ('get.ro_password',  'get ro.password',         'get',    'reveals the read-only password', 0, 'Reads the read-only password',                              'Access',       'read',   FALSE, TRUE, FALSE, FALSE),
  ('set.ro_password',  'set ro.password <pw>',    'danger', 'blank disables read-only logins', -1, 'Sets the read-only password',                             'Access',       'write',  FALSE, TRUE, FALSE, FALSE);

-- `gps advert` with no argument only reports the policy (CommonCLI.cpp); 0019
-- filed it as a write.
UPDATE command_catalog SET operation = 'read' WHERE key = 'gps.advert';

-- +goose Down
UPDATE command_catalog SET operation = 'write' WHERE key = 'gps.advert';
DELETE FROM command_catalog WHERE key IN (
  'gps.status', 'gps.fix', 'gps.fix_stats', 'gps.once', 'gps.once_sync',
  'gps.period_get', 'gps.period_set', 'gps.firstfix_get', 'gps.firstfix_set',
  'get.advert_loc', 'set.advert_loc', 'get.ro_password', 'set.ro_password'
);
