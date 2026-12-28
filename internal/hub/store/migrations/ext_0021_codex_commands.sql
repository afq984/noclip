-- The turns of Codex's agents that a command of the user's began, as compact or review. line is the
-- ID of that message's line. Codex's file has the turn, and doesn't say what began it.
CREATE TABLE codex_commands (
  box     TEXT NOT NULL,
  agent   TEXT NOT NULL,
  turn    TEXT NOT NULL,
  line    TEXT NOT NULL,
  command TEXT NOT NULL,
  PRIMARY KEY (box, agent, turn)
) STRICT, WITHOUT ROWID;

-- What agent_commands is for other harnesses, with where each skill is, and those that went. A hub
-- from before this offers what agent_commands has, but would send a Codex command as plain text.
CREATE TABLE codex_lists (
  box   TEXT NOT NULL,
  agent TEXT NOT NULL,
  list  TEXT NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
