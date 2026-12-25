-- The models and efforts that the user asked for, for a box's or host's agent, in the
-- app or by a message such as /model. request is the hub ID of the request or the
-- message. took counts what the harness took, in the order it did, and is NULL
-- otherwise. The last of a kind goes to the agent's next run.
CREATE TABLE agent_choices (
  box     TEXT NOT NULL,
  agent   TEXT NOT NULL,
  kind    TEXT NOT NULL CHECK (kind IN ('model','effort')),
  request INTEGER NOT NULL,
  value   TEXT NOT NULL,
  took    INTEGER,
  PRIMARY KEY (box, agent, kind, request)
) STRICT, WITHOUT ROWID;
