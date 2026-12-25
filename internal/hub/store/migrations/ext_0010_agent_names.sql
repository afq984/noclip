-- The name that the user or an agent gave a box's or host's agent, over the one
-- it has from its start (box_drivers.name), which stays. by says who gave it. No
-- row means that nobody has.
CREATE TABLE agent_names (
  box   TEXT NOT NULL,
  agent TEXT NOT NULL,
  name  TEXT NOT NULL CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 64),
  by    TEXT NOT NULL CHECK (by IN ('user','agent')),
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
