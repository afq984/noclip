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
