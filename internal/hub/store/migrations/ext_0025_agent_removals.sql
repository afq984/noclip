-- The run of a box's or host's agent that the user removed from the app's list. It counts while it
-- is the agent's latest: another run puts the agent back.
CREATE TABLE agent_removals (
  box   TEXT NOT NULL,
  agent TEXT NOT NULL,
  job   TEXT NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
