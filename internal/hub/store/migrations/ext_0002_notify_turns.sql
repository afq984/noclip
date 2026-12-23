-- What has been dealt with of a box or host agent's turns, so that "Finished" is
-- pushed once, also across a restart of the hub. seen is the completion count
-- read. due is
-- what still waits to be pushed, '' for nothing, and user says a turn of the
-- user's is in it. told says that an error has been pushed, and no turn has
-- succeeded nor the user written since. turn is the one last seen open. began and settled are when the
-- hub saw the first turn since the last push begin, and the agent come to rest;
-- 0 when not known.
CREATE TABLE notify_turns (
  machine TEXT NOT NULL,
  agent   TEXT NOT NULL,
  seen    INTEGER NOT NULL,
  due     TEXT NOT NULL CHECK (due IN ('','done','failed')),
  user    INTEGER NOT NULL,
  told    INTEGER NOT NULL,
  turn    TEXT NOT NULL,
  began   INTEGER NOT NULL,
  settled INTEGER NOT NULL,
  PRIMARY KEY (machine, agent)
) STRICT, WITHOUT ROWID;
