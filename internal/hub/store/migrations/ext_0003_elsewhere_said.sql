-- What was said in another program that had the session of a host's agent, such
-- as a terminal, and the agent went on without: the last of it, one row for each
-- agent. The words stay in the session's file. said is the ID of their last row
-- there, and first and last are the offsets of their first and last row. own is
-- the agent's entrypoint, by which its rows are told from theirs. since is when
-- the hub saw the program go, 0 when not known. dismissed says that the user has
-- dealt with them.
CREATE TABLE elsewhere_said (
  box       TEXT NOT NULL,
  agent     TEXT NOT NULL,
  session   TEXT NOT NULL,
  own       TEXT NOT NULL,
  said      TEXT NOT NULL,
  first     INTEGER NOT NULL,
  last      INTEGER NOT NULL,
  terminal  INTEGER NOT NULL,
  since     INTEGER NOT NULL,
  dismissed INTEGER NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
