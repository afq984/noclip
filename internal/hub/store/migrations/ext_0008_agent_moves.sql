-- Each time a run of a box's or host's agent went on in another session of its own
-- accord, as Claude Code does on /clear: session is the new one, and before the one
-- it had. job is the run's ID, and n counts its moves.
CREATE TABLE agent_moves (
  box     TEXT NOT NULL,
  job     TEXT NOT NULL,
  n       INTEGER NOT NULL,
  session TEXT NOT NULL,
  before  TEXT NOT NULL,
  PRIMARY KEY (box, job, n)
) STRICT, WITHOUT ROWID;
CREATE INDEX agent_move_session ON agent_moves(box, session);
