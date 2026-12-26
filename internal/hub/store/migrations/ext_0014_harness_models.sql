-- The models that a harness other than Claude Code listed last in a box or on the host,
-- for the next agent that's started there. Claude Code's are in agent_models.
CREATE TABLE harness_models (
  box     TEXT NOT NULL,
  harness TEXT NOT NULL,
  list    TEXT NOT NULL,
  PRIMARY KEY (box, harness)
) STRICT, WITHOUT ROWID;
