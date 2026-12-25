-- The messages to a box's or host's agent that were a /clear, once they went to it.
-- hub_id is that of the message.
CREATE TABLE agent_clears (
  box    TEXT NOT NULL,
  hub_id INTEGER NOT NULL,
  PRIMARY KEY (box, hub_id)
) STRICT, WITHOUT ROWID;
