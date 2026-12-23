-- When the hub accepted the start or Resume that made a run of a box's or host's
-- agent, by the hub's clock in ms. job is the run's ID.
CREATE TABLE run_starts (
  box TEXT NOT NULL,
  job TEXT NOT NULL,
  at  INTEGER NOT NULL,
  PRIMARY KEY (box, job)
) STRICT, WITHOUT ROWID;
