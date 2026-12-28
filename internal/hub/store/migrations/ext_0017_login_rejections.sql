-- First and latest of an agent's consecutive rejected turns, in hub milliseconds.
CREATE TABLE login_rejections (
  box TEXT NOT NULL,
  agent TEXT NOT NULL,
  first_at INTEGER NOT NULL,
  last_at INTEGER NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
