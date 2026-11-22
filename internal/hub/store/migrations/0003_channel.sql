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
