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
  errors        INTEGER NOT NULL DEFAULT 1,
  show_text     INTEGER NOT NULL DEFAULT 1,
  snooze_until  INTEGER,
  snoozed_n     INTEGER NOT NULL DEFAULT 0,      -- pushes swallowed by the current snooze
  snoozed_names TEXT,                            -- JSON array of ≤ 5 agent display names
  updated_at    INTEGER NOT NULL
);

CREATE TABLE notifications (                      -- push dedup and audit
  machine    TEXT NOT NULL,
  terminal   TEXT NOT NULL,
  episode    TEXT NOT NULL,
  kind       TEXT NOT NULL,
  conv_key   TEXT,                               -- informational, not part of the key
  decided_at INTEGER NOT NULL,
  result     TEXT NOT NULL,                      -- pending|sent|suppressed|snoozed|disabled|failed
  pushed     INTEGER NOT NULL DEFAULT 0,         -- subscriptions that answered 201
  PRIMARY KEY (machine, terminal, episode, kind)
) WITHOUT ROWID;

CREATE TABLE blobs (id TEXT PRIMARY KEY,
  state TEXT NOT NULL CHECK (state IN ('pending','ready','deleted')),
  uploader TEXT NOT NULL,
  name TEXT NOT NULL, media TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('image','text')),
  bytes INTEGER NOT NULL, sha256 BLOB NOT NULL,
  width INTEGER, height INTEGER, frames INTEGER, attached INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL, deleted_at INTEGER);
