-- The commands that the harness of a box's or host's agent said last that it takes, as
-- JSON, one row for each agent.
CREATE TABLE agent_commands (
  box   TEXT NOT NULL,
  agent TEXT NOT NULL,
  list  TEXT NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
