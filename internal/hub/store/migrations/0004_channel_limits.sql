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
