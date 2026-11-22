CREATE TABLE managed_agents (
  machine TEXT NOT NULL,
  terminal TEXT NOT NULL,
  by_machine TEXT,
  by_terminal TEXT,
  since INTEGER NOT NULL,
  PRIMARY KEY (machine, terminal),
  CHECK ((by_machine IS NULL) = (by_terminal IS NULL))
) WITHOUT ROWID;
