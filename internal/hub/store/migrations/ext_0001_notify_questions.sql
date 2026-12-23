-- The blocked period a box or host agent is in, so that it is pushed once, also
-- across a restart of the hub. episode is the question that began it, open the
-- IDs of those open when last seen, since when the hub first saw it.
CREATE TABLE notify_questions (
  machine TEXT NOT NULL,
  agent   TEXT NOT NULL,
  episode TEXT NOT NULL,
  open    TEXT NOT NULL,
  since   INTEGER NOT NULL,
  PRIMARY KEY (machine, agent)
) STRICT, WITHOUT ROWID;
