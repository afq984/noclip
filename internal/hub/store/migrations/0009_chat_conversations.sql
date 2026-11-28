ALTER TABLE messages ADD COLUMN chat_conv TEXT;
CREATE TABLE chat_observed_conversations (principal TEXT PRIMARY KEY, conv_key TEXT) WITHOUT ROWID;
CREATE INDEX messages_chat_conversation ON messages(thread,chat_conv,created_at) WHERE version>0;

-- Prefer recorded positions. Older rows fall back to the sighting covering
-- their send, the legacy read association, or the first later sighting.
UPDATE messages AS m SET chat_conv=COALESCE(
  NULLIF(slot_key,''), NULLIF(sender_conv,''),
  (SELECT s.conv_key FROM sightings s JOIN threads t ON t.id=m.thread
   WHERE t.owner_of='agent:'||s.machine||'/'||s.terminal
     AND s.first_seen_at<=m.created_at AND (s.ended_at IS NULL OR s.ended_at>=m.created_at)
   ORDER BY s.first_seen_at DESC,s.conv_key LIMIT 1),
  (SELECT NULLIF(d.read_conv,'') FROM deliveries d WHERE d.msg=m.id),
  (SELECT s.conv_key FROM sightings s JOIN threads t ON t.id=m.thread
   WHERE t.owner_of='agent:'||s.machine||'/'||s.terminal AND s.first_seen_at>m.created_at
   ORDER BY s.first_seen_at,s.conv_key LIMIT 1)
) WHERE version>0;

DROP TRIGGER chat_after_message_update;
CREATE TRIGGER chat_after_message_update AFTER UPDATE OF question,answer,deleted_at,slot_key,slot_event,chat_conv ON messages
WHEN OLD.version>0
BEGIN
  UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='chat_version';
  UPDATE messages SET version=(SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version') WHERE id=NEW.id;
END;
