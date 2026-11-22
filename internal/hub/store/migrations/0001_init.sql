CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) WITHOUT ROWID;
INSERT INTO meta VALUES ('send_version', '0');   -- sync counter for the sends stream

CREATE TABLE devices (
  id           TEXT PRIMARY KEY,                 -- dev_…
  name         TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
  pubkey_spki  BLOB NOT NULL,                    -- ECDSA P-256 SubjectPublicKeyInfo, DER
  pubkey_sha   BLOB NOT NULL UNIQUE,             -- sha256(pubkey_spki)
  user_agent   TEXT,                             -- ≤ 160 chars, display only
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,                 -- written at most once per 5 min
  revoked_at   INTEGER                           -- set ⇒ refused forever; row kept for the audit
);

CREATE TABLE pairing (                            -- at most one pending code
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  code_mac   BLOB NOT NULL,                      -- HMAC-SHA256(hmacKey, normalised code)
  expires_at INTEGER NOT NULL,                   -- created + 10 min
  tries_left INTEGER NOT NULL                    -- starts at 5
);

CREATE TABLE push_subscriptions (
  endpoint   TEXT PRIMARY KEY CHECK (length(endpoint) <= 2048),
  device_id  TEXT NOT NULL REFERENCES devices(id),
  p256dh     BLOB NOT NULL,                      -- 65 bytes, uncompressed point
  auth       BLOB NOT NULL,                      -- 16 bytes
  vapid_sha  BLOB NOT NULL,                      -- sha256 of the VAPID public key it was made for
  created_at INTEGER NOT NULL,
  last_ok_at INTEGER,
  fail_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX push_by_device ON push_subscriptions(device_id);

CREATE TABLE notify_rules (                       -- one row per device, created at pairing
  device_id     TEXT PRIMARY KEY REFERENCES devices(id),
  needs_you     INTEGER NOT NULL DEFAULT 1,
  finished      INTEGER NOT NULL DEFAULT 1,
  errors        INTEGER NOT NULL DEFAULT 1,      -- reserved for backends that report an error status
  unreachable   INTEGER NOT NULL DEFAULT 0,
  show_text     INTEGER NOT NULL DEFAULT 1,
  snooze_until  INTEGER,
  snoozed_n     INTEGER NOT NULL DEFAULT 0,      -- pushes swallowed by the current snooze
  snoozed_names TEXT,                            -- JSON array of ≤ 5 agent display names
  updated_at    INTEGER NOT NULL
);

CREATE TABLE sends (                              -- the send log, the queue and the audit trail
  id          INTEGER PRIMARY KEY,               -- hub send id; "s<id>" towards the coordinator
  device_id   TEXT NOT NULL REFERENCES devices(id),
  rid         TEXT NOT NULL CHECK (length(rid) BETWEEN 8 AND 64),  -- client request id
  req_sha     BLOB NOT NULL,                     -- sha256 of the canonical request
  machine     TEXT NOT NULL,
  terminal    TEXT NOT NULL,
  conv_key    TEXT,                              -- stream key the aim names, if any
  kind        TEXT NOT NULL CHECK (kind IN ('text','ask','keys','raw','interrupt')),
  aim         TEXT NOT NULL,                     -- JSON as received: ids and hashes only
  dialog_id   TEXT,                              -- ask, or keys aimed at a dialog
  keys        TEXT,                              -- JSON {keys,count} | {option} | {key}; never free text
  text        TEXT,                              -- text/raw only; NULL once state = 'done'
  text_sha    BLOB,                              -- kept after the wipe (allow list, reconciliation)
  text_bytes  INTEGER,
  state       TEXT NOT NULL CHECK (state IN ('accepted','queued','sending','done')),
  outcome     TEXT CHECK (outcome IN
                ('delivered','refused','unconfirmed','mismatch','cancelled','expired','unknown','failed')),
  reason      TEXT,                              -- refusal/failure code
  detail      TEXT,                              -- JSON for the client; no screen text
  prompt_id   TEXT,                              -- transcript event id of the delivered prompt
  queued_completion INTEGER,                     -- herdr completion_seq when last (re)queued
  held_ms     INTEGER NOT NULL DEFAULT 0,        -- time spent in the device outbox, client-reported
  client_at   INTEGER NOT NULL,                  -- client clock, display only
  accepted_at INTEGER NOT NULL,
  started_at  INTEGER,
  finished_at INTEGER,
  version     INTEGER NOT NULL,                  -- meta.send_version at the last change
  UNIQUE (device_id, rid),
  CHECK ((state = 'done') = (outcome IS NOT NULL)),
  CHECK (state <> 'done' OR text IS NULL)
);
CREATE INDEX sends_open ON sends(machine, terminal, accepted_at, id) WHERE state <> 'done';
CREATE INDEX sends_sync ON sends(device_id, version);
CREATE INDEX sends_done ON sends(finished_at) WHERE state = 'done';

CREATE TABLE asks (                               -- dialog episodes: id ↔ (block_seq, hash)
  id          TEXT PRIMARY KEY,                  -- dlg_…
  machine     TEXT NOT NULL,
  terminal    TEXT NOT NULL,
  conv_key    TEXT,
  block_seq   INTEGER NOT NULL,                  -- herdr state_change_seq on entering blocked
  dialog_hash TEXT NOT NULL,                     -- Dialog.Hash; '' when the screen was unreadable
  call_id     TEXT,                              -- pending tool call, when the transcript names one
  kind        TEXT NOT NULL,                     -- permission|question|plan|trust|unknown
  opened_at   INTEGER NOT NULL,
  closed_at   INTEGER,
  spent_by    INTEGER REFERENCES sends(id)       -- a hub send that may have pressed its commit key
);
CREATE UNIQUE INDEX asks_open ON asks(machine, terminal, block_seq, dialog_hash) WHERE closed_at IS NULL;

CREATE TABLE sightings (                          -- History; herdr forgets closed panes
  machine       TEXT NOT NULL,
  conv_key      TEXT NOT NULL,
  kind          TEXT NOT NULL,                   -- claude|codex
  terminal      TEXT NOT NULL,                   -- last terminal it was live in
  title         TEXT,                            -- herdr terminal_title_stripped, ≤ 200 chars
  label         TEXT,                            -- herdr pane label
  cwd           TEXT,
  first_seen_at INTEGER NOT NULL,
  last_seen_at  INTEGER NOT NULL,                -- written at most once per 60 s
  settled_at    INTEGER,                         -- last working→idle/done (unseen)
  ended_at      INTEGER,
  PRIMARY KEY (machine, conv_key)
) WITHOUT ROWID;
CREATE INDEX sightings_recent ON sightings(last_seen_at DESC, machine, conv_key);

CREATE TABLE notifications (                      -- push dedup and audit
  machine    TEXT NOT NULL,
  terminal   TEXT NOT NULL,                      -- '' for machine-level kinds (unreachable)
  episode    TEXT NOT NULL,                      -- 'b<block_seq>'|'c<completion_seq>'|'s<state_change_seq>'|'u<down_since>'
  kind       TEXT NOT NULL,                      -- needs_you|reminder|finished|unreachable
  conv_key   TEXT,                               -- informational, not part of the key
  decided_at INTEGER NOT NULL,
  result     TEXT NOT NULL,                      -- pending|sent|suppressed|snoozed|disabled|failed
  pushed     INTEGER NOT NULL DEFAULT 0,         -- subscriptions that answered 201
  PRIMARY KEY (machine, terminal, episode, kind)
) WITHOUT ROWID;
