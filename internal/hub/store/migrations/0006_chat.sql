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
