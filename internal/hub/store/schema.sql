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
CREATE INDEX sightings_live_terminal ON sightings(machine, terminal) WHERE ended_at IS NULL;
CREATE INDEX sightings_machine_recent ON sightings(machine, last_seen_at DESC, conv_key);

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

CREATE TABLE managed_agents (
  machine TEXT NOT NULL,
  terminal TEXT NOT NULL,
  by_machine TEXT,
  by_terminal TEXT,
  since INTEGER NOT NULL,
  PRIMARY KEY (machine, terminal),
  CHECK ((by_machine IS NULL) = (by_terminal IS NULL))
) WITHOUT ROWID;

CREATE TABLE threads (
  id TEXT PRIMARY KEY, created_by TEXT NOT NULL, created_at INTEGER NOT NULL,
  last_seq INTEGER NOT NULL DEFAULT 0);
CREATE TABLE messages (
  id TEXT PRIMARY KEY, thread TEXT NOT NULL REFERENCES threads(id), seq INTEGER NOT NULL,
  sender TEXT NOT NULL,                   -- agent:m/term
  sender_conv TEXT,                       -- conversation key at send time
  sender_label TEXT NOT NULL,             -- sanitised, frozen at send
  cid TEXT CHECK (cid IS NULL OR length(cid) BETWEEN 16 AND 64),   -- NULL after 24 h
  req_sha BLOB NOT NULL,                  -- sha256 of the canonical request (cid excluded)
  reply_to TEXT REFERENCES messages(id),
  awaits_reply INTEGER NOT NULL DEFAULT 0, auto_reply INTEGER NOT NULL DEFAULT 0,
  body TEXT, body_sha BLOB NOT NULL, body_bytes INTEGER NOT NULL,
  created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, wiped_at INTEGER,
  UNIQUE (thread, seq), UNIQUE (sender, cid),
  CHECK ((body IS NULL) = (wiped_at IS NOT NULL)));
CREATE INDEX messages_cid_live ON messages(created_at) WHERE cid IS NOT NULL;
CREATE INDEX messages_thread_sender ON messages(thread, sender, seq);
CREATE TABLE deliveries (
  msg TEXT NOT NULL REFERENCES messages(id), recipient TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('queued','claimed','read','expired','failed','cancelled')),
  claim TEXT, lease_until INTEGER,        -- set exactly while claimed
  attempts INTEGER NOT NULL DEFAULT 0,
  rung_at INTEGER, rings INTEGER NOT NULL DEFAULT 0,   -- doorbell bookkeeping, not evidence
  read_at INTEGER, read_conv TEXT, reason TEXT,
  CHECK ((state = 'claimed') = (claim IS NOT NULL AND lease_until IS NOT NULL)),
  PRIMARY KEY (msg, recipient)) WITHOUT ROWID;
CREATE INDEX deliveries_unread ON deliveries(recipient, state, msg) WHERE state IN ('queued','claimed');
ALTER TABLE deliveries ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;
UPDATE deliveries SET expires_at=(SELECT expires_at FROM messages WHERE id=msg);
CREATE INDEX deliveries_pending_expiry ON deliveries(expires_at)
  WHERE state IN ('queued','claimed');
CREATE INDEX deliveries_claim_expiry ON deliveries(lease_until) WHERE state='claimed';
CREATE INDEX deliveries_claim_token ON deliveries(recipient,claim) WHERE state='claimed';
CREATE INDEX messages_sender_recent ON messages(sender,created_at);
CREATE INDEX deliveries_read_recent ON deliveries(recipient,read_at) WHERE state='read';

CREATE TABLE channel_sessions (
  principal TEXT PRIMARY KEY, boot_id TEXT NOT NULL, pid INTEGER NOT NULL,
  start INTEGER NOT NULL, session TEXT NOT NULL
) WITHOUT ROWID;

ALTER TABLE asks ADD COLUMN source TEXT NOT NULL DEFAULT 'screen';
ALTER TABLE asks ADD COLUMN input_sha BLOB;
CREATE TABLE approval_holds (
  machine TEXT NOT NULL, terminal TEXT NOT NULL,
  boot_id TEXT NOT NULL, agent_pid INTEGER NOT NULL, agent_start INTEGER NOT NULL,
  device_id TEXT NOT NULL REFERENCES devices(id), since INTEGER NOT NULL,
  PRIMARY KEY (machine, terminal)) WITHOUT ROWID;
ALTER TABLE threads ADD COLUMN owner_of TEXT;
ALTER TABLE threads ADD COLUMN owner_boot TEXT;
ALTER TABLE threads ADD COLUMN owner_pid INTEGER;
ALTER TABLE threads ADD COLUMN owner_start INTEGER;
ALTER TABLE messages ADD COLUMN question TEXT;
ALTER TABLE messages ADD COLUMN answer TEXT;
ALTER TABLE messages ADD COLUMN deleted_at INTEGER;
ALTER TABLE messages ADD COLUMN slot_key TEXT;
ALTER TABLE messages ADD COLUMN slot_event TEXT;
ALTER TABLE messages ADD COLUMN version INTEGER NOT NULL DEFAULT 0;
CREATE INDEX messages_chat_version ON messages(version) WHERE version > 0;
CREATE INDEX threads_owner ON threads(owner_of) WHERE owner_of IS NOT NULL;
CREATE UNIQUE INDEX threads_owner_process ON threads(owner_of,owner_boot,owner_pid,owner_start) WHERE owner_of IS NOT NULL;
CREATE TABLE chat_switch (machine TEXT NOT NULL, terminal TEXT NOT NULL,
  boot_id TEXT NOT NULL, agent_pid INTEGER NOT NULL, agent_start INTEGER NOT NULL,
  device_id TEXT NOT NULL REFERENCES devices(id), since INTEGER NOT NULL,
  PRIMARY KEY (machine, terminal)) WITHOUT ROWID;
CREATE TABLE blobs (id TEXT PRIMARY KEY,
  state TEXT NOT NULL CHECK (state IN ('pending','ready','deleted')),
  uploader TEXT NOT NULL,
  name TEXT NOT NULL, media TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('image','text')),
  bytes INTEGER NOT NULL, sha256 BLOB NOT NULL,
  width INTEGER, height INTEGER, frames INTEGER, attached INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL, deleted_at INTEGER);
CREATE TABLE message_blobs (msg TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  ord INTEGER NOT NULL, blob TEXT NOT NULL REFERENCES blobs(id),
  PRIMARY KEY (msg, ord)) WITHOUT ROWID;
ALTER TABLE notify_rules ADD COLUMN chat INTEGER NOT NULL DEFAULT 1;
INSERT INTO meta VALUES ('chat_version', '0');

CREATE TRIGGER chat_after_message_insert AFTER INSERT ON messages
WHEN EXISTS (SELECT 1 FROM threads WHERE id=NEW.thread AND owner_of IS NOT NULL)
BEGIN
  UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='chat_version';
  UPDATE messages SET version=(SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version') WHERE id=NEW.id;
END;
CREATE TRIGGER chat_after_message_update AFTER UPDATE OF question,answer,deleted_at,slot_key,slot_event ON messages
WHEN OLD.version>0
BEGIN
  UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='chat_version';
  UPDATE messages SET version=(SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version') WHERE id=NEW.id;
END;
CREATE TRIGGER chat_after_delivery_update AFTER UPDATE OF state,rung_at,read_at,reason ON deliveries
WHEN EXISTS (SELECT 1 FROM messages WHERE id=NEW.msg AND version>0)
  AND (OLD.state IS NOT NEW.state OR OLD.rung_at IS NOT NEW.rung_at OR OLD.read_at IS NOT NEW.read_at OR OLD.reason IS NOT NEW.reason)
BEGIN
  UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='chat_version';
  UPDATE messages SET version=(SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version') WHERE id=NEW.msg;
END;

ALTER TABLE approval_holds ADD COLUMN hold INTEGER NOT NULL DEFAULT 1 CHECK (hold IN (0, 1));
CREATE TABLE approval_defaults (
  harness TEXT PRIMARY KEY
) WITHOUT ROWID;
ALTER TABLE messages ADD COLUMN chat_conv TEXT;
CREATE TABLE chat_observed_conversations (
  principal TEXT PRIMARY KEY, boot_id TEXT NOT NULL, pid INTEGER NOT NULL,
  start INTEGER NOT NULL, conv_key TEXT
) WITHOUT ROWID;
CREATE INDEX messages_chat_conversation ON messages(thread,chat_conv,created_at) WHERE version>0;

-- Recorded evidence wins. For older rows with none, prefer a sighting covering
-- the send (distance zero), then the nearest same-terminal sighting. An open
-- sighting covers only the span actually observed.
UPDATE messages AS m SET chat_conv=COALESCE(
  NULLIF(slot_key,''),
  (SELECT NULLIF(d.read_conv,'') FROM deliveries d WHERE d.msg=m.id),
  NULLIF(sender_conv,''),
  (SELECT conv_key FROM (
    SELECT s.conv_key,s.first_seen_at,
      MAX(0,s.first_seen_at-m.created_at,m.created_at-COALESCE(s.ended_at,s.last_seen_at)) AS distance
    FROM sightings s JOIN threads t ON t.id=m.thread
    WHERE t.owner_of='agent:'||s.machine||'/'||s.terminal
   ) ORDER BY distance,first_seen_at DESC,conv_key LIMIT 1)
) WHERE version>0;

DROP TRIGGER chat_after_message_update;
CREATE TRIGGER chat_after_message_update AFTER UPDATE OF question,answer,deleted_at,slot_key,slot_event,chat_conv ON messages
WHEN OLD.version>0
BEGIN
  UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='chat_version';
  UPDATE messages SET version=(SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version') WHERE id=NEW.id;
END;

ALTER TABLE approval_defaults ADD COLUMN hold INTEGER NOT NULL DEFAULT 1 CHECK (hold IN (0, 1));

CREATE TABLE message_file_links (
    msg TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    occurrence INTEGER NOT NULL CHECK (occurrence >= 0),
    digest TEXT NOT NULL CHECK (length(digest) = 64),
    machine TEXT NOT NULL,
    path TEXT NOT NULL CHECK (substr(path, 1, 1) = '/'),
    line INTEGER NOT NULL DEFAULT 0,
    column_no INTEGER NOT NULL DEFAULT 0,
    end_line INTEGER NOT NULL DEFAULT 0,
    heading TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (msg, occurrence)
) WITHOUT ROWID;

CREATE TRIGGER wipe_message_file_links AFTER UPDATE OF body ON messages
WHEN NEW.body IS NULL
BEGIN
    DELETE FROM message_file_links WHERE msg = NEW.id;
END;
