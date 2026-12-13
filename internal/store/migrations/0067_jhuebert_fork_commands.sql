-- +goose Up
-- Commands added by the jhuebert MeshCore fork (github.com/jhuebert/MeshCore,
-- branch repeater-filter, based on upstream v1.19.0), which repeater owners are
-- moving to for packet filtering. All are reached from MyMesh::handleCommand
-- over the remote admin CLI with no serial-only gate. Nodes on upstream firmware
-- answer them with an error, so offering them everywhere is harmless.
--
-- Tokenizer (0064): the fork's own command families parse with CliUtil.h
-- nextToken, where "quoted words" group and the quotes are stripped, so their
-- rows are 'quoted'. Exceptions, which stay 'plain':
--   clock mesh …    shares the first word `clock` with upstream's clock/clock
--                   sync (MyMesh.cpp matches the raw "clock mesh" before the
--                   common CLI). Every argument is a fixed word or a number, so
--                   a quote can only make the device reply with an error.
--   get/set radio.rxps, get/set cpu.freq
--                   upstream-style get/set paths (CommonRadioPrefs.cpp,
--                   PowerProfile.cpp) that split on bare spaces.
--
-- Rows are split by argument count wherever the count changes what runs, and
-- every literal subcommand has an exact row: a row like `radio2 <preset>` or
-- `battery <suspend-mV>` would otherwise also match `radio2 off` or `battery
-- off` (the longest token wins, so the exact rows take precedence).
--
-- Tiers:
--   risky (owner-only, extra confirmation to grant)
--     fleet chan set, fleet on   whoever holds the fleet PSK runs fleet scripts
--                                with serial privilege (CliScript.h; MyMesh.cpp
--                                execCliLine → handleCommand(0, …)), around the
--                                catalog — get prv.key, erase, set freq. `fleet
--                                on` re-arms a stored key.
--     ota apply, ota rollback    flash / reboot into another firmware image.
--   owner-only, not risky (not offered by default; grantable without warning)
--     the rest of fleet          kept to the owner until MeshTender has real
--                                fleet management.
--     ota abort                  discards an owner's staged update.
--     bot …                      a node's own chat bot is the owner's business.
--   shared with one-off shares and org admins (the 0017 baseline): everything
--     else. Filter rules only decide what the node relays — checkPacket runs only
--     from allowPacketForward, never for traffic addressed to the node — so even
--     a drop-everything rule leaves it reachable to fix, like `set repeat off`.
--     The channel PSK in `filter chan add <name> <psk>` lands in the command
--     log, which only the repeater's owner can read.
--   org members additionally get `battery`, a status read like `power`.
--
-- `firmware` records which firmware a command needs ('mainline' for upstream,
-- the default; 'jhuebert' here), so the console can show the fork's commands
-- apart for repeaters not known to run it. It never gates authorization.
--
-- Omitted:
--   ham …                      transmits under an operator's amateur license.
--   MQTT observer get/set mqtt*/wifi*, mqtt recover, ota fetch …, ota net
--                              observer builds only (WITH_MQTT_OBSERVER).
--   ota stage <size> <sha> <ver>
--                              only arms a stage that the binary REQ_TYPE_OTA
--                              frames then fill; MeshTender sends CLI text.
--   filter chan list/`fleet chan` usage-only forms and `ota fetch` (usage text).
ALTER TABLE command_catalog ADD COLUMN firmware TEXT NOT NULL DEFAULT 'mainline';
ALTER TABLE command_catalog ADD CONSTRAINT command_firmware_valid CHECK (firmware IN ('mainline', 'jhuebert'));

INSERT INTO command_catalog (key, template, category, args, arity, description, feature, operation, risky, in_share_default, org_member_allowed, org_admin_allowed, tokenizer, firmware) VALUES
  -- Packet filter (PacketFilter.cpp filterCLI)
  ('filter.status',          'filter',                              'diag',   '',                               0, 'Shows whether the filter is on, rule and channel counts, and the advert rate limit', 'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.on',              'filter on',                           'config', '',                               0, 'Turns the packet filter on',                                         'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.off',             'filter off',                          'config', '',                               0, 'Turns the packet filter off so the repeater relays everything',     'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.add',             'filter add <conditions>',             'config', 'key=value … (no conditions drops everything)', -1, 'Adds a filter rule at the end of the list',    'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.list',            'filter list',                         'get',    '',                               0, 'Lists the filter rules',                                             'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.list_from',       'filter list <start>',                 'get',    'rule index to start from',       1, 'Lists the filter rules starting at an index',                        'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.get',             'filter get <idx>',                    'get',    'rule index',                     1, 'Shows one filter rule and its hit counters',                         'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.enable',          'filter enable <idx>',                 'config', 'rule index',                     1, 'Enables a filter rule',                                              'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.disable',         'filter disable <idx>',                'config', 'rule index',                     1, 'Disables a filter rule without deleting it',                         'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.move',            'filter move <from> <to>',             'config', 'rule indexes; first match wins', 2, 'Moves a filter rule to another position',                            'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.del',             'filter del <idx>',                    'config', 'later rules shift down',         1, 'Deletes a filter rule',                                              'Filter', 'delete', FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.clear',           'filter clear',                        'config', 'keeps channels',                 0, 'Deletes every filter rule',                                          'Filter', 'delete', FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.chan',            'filter chan',                         'get',    '',                               0, 'Lists the channels the filter can decrypt',                          'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.chan_list',       'filter chan list',                    'get',    '',                               0, 'Lists the channels the filter can decrypt',                          'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.chan_list_from',  'filter chan list <start>',            'get',    'channel index to start from',    1, 'Lists the filter channels starting at an index',                     'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.chan_add',        'filter chan add <#name>',             'config', 'hashtag channel; key derived',   1, 'Adds a hashtag channel to the filter',                               'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.chan_add_psk',    'filter chan add <name> <psk>',        'config', '32 or 64 hex digits',            2, 'Adds a private channel to the filter with its key',                  'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.chan_del',        'filter chan del <name>',              'config', 'quote names with spaces',        1, 'Removes a channel from the filter',                                  'Filter', 'delete', FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.ratelimit',       'filter ratelimit',                    'get',    '',                               0, 'Shows the advert rate-limit window',                                 'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.ratelimit_advert','filter ratelimit advert <hours>',     'config', '0-720, 0 = off',                 1, 'Sets how often each node''s flood advert may be relayed',            'Filter', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.ratelimit_clear', 'filter ratelimit clear',              'config', '',                               0, 'Clears the advert rate-limit history',                               'Filter', 'action', FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.stats',           'filter stats',                        'diag',   '',                               0, 'Shows filter drop counters and per-rule hits',                       'Filter', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('filter.stats_reset',     'filter stats reset',                  'diag',   '',                               0, 'Resets the filter counters',                                         'Filter', 'action', FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),

  -- Fleet (FleetManager.cpp fleetCLI)
  ('fleet.status',           'fleet',                               'diag',   '',                               0, 'Shows fleet status, channel hash, tags and script counters',         'Fleet',  'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.on',               'fleet on',                            'danger', 'runs scripts from PSK holders',  0, 'Turns on fleet scripts, which run with serial privilege',            'Fleet',  'write',  TRUE,  FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.off',              'fleet off',                           'config', 'keeps the key and tags',         0, 'Turns fleet scripts off and cancels queued ones',                    'Fleet',  'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.chan_set',         'fleet chan set <psk>',                'danger', 'key holders get serial privilege', 1, 'Sets the fleet channel key',                                       'Fleet',  'write',  TRUE,  FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.chan_clear',       'fleet chan clear',                    'config', '',                               0, 'Removes the fleet channel key and cancels queued scripts',           'Fleet',  'delete', FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.tag',              'fleet tag',                           'get',    '',                               0, 'Lists this node''s fleet tags',                                      'Fleet',  'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.tag_list',         'fleet tag list',                      'get',    '',                               0, 'Lists this node''s fleet tags',                                      'Fleet',  'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.tag_add',          'fleet tag add <tag>',                 'config', '1-16 chars, max 8 tags',         1, 'Adds a fleet targeting tag',                                         'Fleet',  'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.tag_del',          'fleet tag del <tag>',                 'config', '',                               1, 'Removes a fleet targeting tag',                                      'Fleet',  'delete', FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.tag_clear',        'fleet tag clear',                     'config', '',                               0, 'Removes all fleet targeting tags',                                   'Fleet',  'delete', FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.reply_get',        'fleet reply',                         'get',    '',                               0, 'Reads the fleet acknowledgement delay window',                       'Fleet',  'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.reply_set',        'fleet reply <secs>',                  'config', '1-600 seconds',                  1, 'Sets the fleet acknowledgement delay window',                        'Fleet',  'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.seen',             'fleet seen',                          'get',    '',                               0, 'Shows how many fleet job keys are remembered',                       'Fleet',  'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.seen_key',         'fleet seen <key>',                    'get',    'job key',                        1, 'Reports whether a fleet job has run since boot',                     'Fleet',  'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.forget',           'fleet forget <key>',                  'config', 'job key; allows a replay',       1, 'Forgets a fleet job so it can run again',                            'Fleet',  'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('fleet.forget_all',       'fleet forget all',                    'config', 'allows replays',                 0, 'Forgets every fleet job so any can run again',                       'Fleet',  'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),

  -- Radio2: a second LoRa preset (Radio2.cpp radio2CLI)
  ('radio2',                 'radio2',                              'diag',   '',                               0, 'Shows radio2 state, the active preset and counters',                 'Radio',  'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.status',          'radio2 status',                       'diag',   '',                               0, 'Shows radio2 state, the active preset and counters',                 'Radio',  'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.timing',          'radio2 timing',                       'diag',   '',                               0, 'Shows how radio2 splits listening time between presets',             'Radio',  'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.off',             'radio2 off',                          'radio',  'keeps the preset',               0, 'Turns radio2 off',                                                   'Radio',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.preset',          'radio2 <f,bw,sf,cr>',                 'radio',  'comma-separated, no spaces',     1, 'Sets the second LoRa preset and turns radio2 on',                    'Radio',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.policy_get',      'radio2 policy',                       'get',    '',                               0, 'Reads how packets heard on each preset are forwarded',               'Radio',  'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.policy_set',      'radio2 policy <action>',              'radio',  'same|other|both|drop',           1, 'Sets how packets heard on either preset are forwarded',              'Radio',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.policy_split',    'radio2 policy <primary> <secondary>', 'radio',  'same|other|both|drop each',      2, 'Sets forwarding separately for packets heard on each preset',        'Radio',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.advert_get',      'radio2 advert',                       'get',    '',                               0, 'Reads which presets carry this node''s adverts',                     'Radio',  'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('radio2.advert_set',      'radio2 advert <mode>',                'radio',  'primary|both',                   1, 'Sets which presets carry this node''s adverts',                      'Radio',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),

  -- LoRa OTA (OtaUpdate.cpp otaCLI)
  ('ota',                    'ota',                                 'diag',   '',                               0, 'Shows the firmware update status',                                   'Firmware', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('ota.status',             'ota status',                          'diag',   '',                               0, 'Shows the firmware update status',                                   'Firmware', 'read',   FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('ota.abort',              'ota abort',                           'config', 'discards a staged image',        0, 'Cancels a firmware update in progress',                              'Firmware', 'action', FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('ota.apply',              'ota apply',                           'danger', 'reboots into the new image',     0, 'Installs the staged firmware and reboots',                           'Firmware', 'action', TRUE,  FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('ota.rollback',           'ota rollback',                        'danger', 'reboots into the other image',   0, 'Switches back to the previous firmware and reboots',                 'Firmware', 'action', TRUE,  FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),

  -- Battery gate (BatteryGate.cpp batteryCLI)
  ('battery',                'battery',                             'diag',   '',                               0, 'Shows the low-battery cut-off and battery voltage',                  'Power',  'read',   FALSE, TRUE,  TRUE,  TRUE,  'quoted', 'jhuebert'),
  ('battery.off',            'battery off',                         'config', '',                               0, 'Turns the low-battery cut-off off',                                  'Power',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('battery.set',            'battery <suspend-mV>',                'config', 'resume defaults to +200 mV',     1, 'Stops repeating below a battery voltage',                            'Power',  'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),
  ('battery.set_resume',     'battery <suspend-mV> <resume-mV>',    'config', 'resume must be higher',          2, 'Stops repeating below one battery voltage and resumes above another', 'Power', 'write',  FALSE, TRUE,  FALSE, TRUE,  'quoted', 'jhuebert'),

  -- Chat bot (ChatBot.cpp botCLI)
  ('bot',                    'bot',                                 'diag',   '',                               0, 'Shows whether the chat bot is on, its name and channel',             'Bot',    'read',   FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('bot.on',                 'bot on',                              'config', '',                               0, 'Turns the chat bot on',                                              'Bot',    'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('bot.off',                'bot off',                             'config', '',                               0, 'Turns the chat bot off',                                             'Bot',    'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('bot.name',               'bot name <text>',                     'config', '1-16 chars; none clears it',    -1, 'Sets the name the chat bot replies as',                              'Bot',    'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),
  ('bot.chan',               'bot chan <channel>',                  'config', '#name, a hex key, or off',      -1, 'Sets the channel the chat bot answers on',                           'Bot',    'write',  FALSE, FALSE, FALSE, FALSE, 'quoted', 'jhuebert'),

  -- Mesh clock sync (MeshClockSync.cpp meshClockCLI)
  ('clock.mesh',             'clock mesh',                          'diag',   '',                               0, 'Shows mesh clock sync state and settings',                           'Clock',  'read',   FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('clock.mesh_on',          'clock mesh on',                       'time',   '',                               0, 'Turns on setting the clock from adverts it hears',                   'Clock',  'write',  FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('clock.mesh_off',         'clock mesh off',                      'time',   '',                               0, 'Turns off setting the clock from adverts',                           'Clock',  'write',  FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('clock.mesh_slots',       'clock mesh slots <slots> <min-agree>','time',   'batch size, sources that must agree', 2, 'Sets how many adverts mesh clock sync compares',              'Clock',  'write',  FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('clock.mesh_tolerance',   'clock mesh tolerance <secs> <min-diff>','time', 'agreement window, smallest correction', 2, 'Sets how closely adverts must agree and the smallest correction', 'Clock', 'write', FALSE, TRUE, FALSE, TRUE, 'plain', 'jhuebert'),

  -- Power (CommonRadioPrefs.cpp, PowerProfile.cpp)
  ('get.radio_rxps',         'get radio.rxps',                      'get',    '',                               0, 'Reads the receive power-saving duty cycle',                          'Power',  'read',   FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('set.radio_rxps',         'set radio.rxps <mode>',               'config', 'off|on|balanced|max|level <1-10>|…', -1, 'Sets the receive power-saving duty cycle',                    'Power',  'write',  FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('get.cpu_freq',           'get cpu.freq',                        'get',    '',                               0, 'Reads the CPU clock limit',                                          'Power',  'read',   FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert'),
  ('set.cpu_freq',           'set cpu.freq <mhz>',                  'config', '0 (default), 40, 80, 160, 240; ESP32 only', 1, 'Sets the CPU clock limit',                         'Power',  'write',  FALSE, TRUE,  FALSE, TRUE,  'plain', 'jhuebert');

-- +goose Down
DELETE FROM command_catalog WHERE key IN (
  'filter.status', 'filter.on', 'filter.off', 'filter.add', 'filter.list', 'filter.list_from',
  'filter.get', 'filter.enable', 'filter.disable', 'filter.move', 'filter.del', 'filter.clear',
  'filter.chan', 'filter.chan_list', 'filter.chan_list_from', 'filter.chan_add',
  'filter.chan_add_psk', 'filter.chan_del', 'filter.ratelimit', 'filter.ratelimit_advert',
  'filter.ratelimit_clear', 'filter.stats', 'filter.stats_reset',
  'fleet.status', 'fleet.on', 'fleet.off', 'fleet.chan_set', 'fleet.chan_clear', 'fleet.tag',
  'fleet.tag_list', 'fleet.tag_add', 'fleet.tag_del', 'fleet.tag_clear', 'fleet.reply_get',
  'fleet.reply_set', 'fleet.seen', 'fleet.seen_key', 'fleet.forget', 'fleet.forget_all',
  'radio2', 'radio2.status', 'radio2.timing', 'radio2.off', 'radio2.preset', 'radio2.policy_get',
  'radio2.policy_set', 'radio2.policy_split', 'radio2.advert_get', 'radio2.advert_set',
  'ota', 'ota.status', 'ota.abort', 'ota.apply', 'ota.rollback',
  'battery', 'battery.off', 'battery.set', 'battery.set_resume',
  'bot', 'bot.on', 'bot.off', 'bot.name', 'bot.chan',
  'clock.mesh', 'clock.mesh_on', 'clock.mesh_off', 'clock.mesh_slots', 'clock.mesh_tolerance',
  'get.radio_rxps', 'set.radio_rxps', 'get.cpu_freq', 'set.cpu_freq'
);
ALTER TABLE command_catalog DROP CONSTRAINT command_firmware_valid;
ALTER TABLE command_catalog DROP COLUMN firmware;
