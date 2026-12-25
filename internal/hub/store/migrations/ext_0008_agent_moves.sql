-- Each time a run of a box's or host's agent went on in another session of its own
-- accord, as Claude Code does on /clear: session is the new one, and before the one
-- it had. job is the run's ID, and n counts its moves. at is when, in ms: the harness's
-- time of the /clear, or the hub's if it gave none. named says that the user has sent
-- the session a message since, which gave the agent its name.
CREATE TABLE agent_moves (
  box     TEXT NOT NULL,
  job     TEXT NOT NULL,
  n       INTEGER NOT NULL,
  session TEXT NOT NULL,
  before  TEXT NOT NULL,
  at      INTEGER NOT NULL,
  named   INTEGER NOT NULL DEFAULT 0 CHECK (named IN (0,1)),
  PRIMARY KEY (box, job, n)
) STRICT, WITHOUT ROWID;
CREATE INDEX agent_move_session ON agent_moves(box, session);
