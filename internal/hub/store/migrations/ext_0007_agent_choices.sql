-- The models and efforts that the user chose for a box's or host's agent, in the
-- app or by a message such as /model. The latest of a kind goes to the agent's
-- next run. request is the hub ID of the request or the message. value is '' after
-- a message, until the harness has said what it changed.
CREATE TABLE agent_choices (
  box     TEXT NOT NULL,
  agent   TEXT NOT NULL,
  kind    TEXT NOT NULL CHECK (kind IN ('model','effort')),
  request INTEGER NOT NULL,
  value   TEXT NOT NULL,
  PRIMARY KEY (box, agent, kind, request)
) STRICT, WITHOUT ROWID;
