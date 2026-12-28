-- When a box last got a copy of a harness's login again, in Unix milliseconds.
-- Nothing of the login is kept.
CREATE TABLE login_copies (
  box       TEXT NOT NULL,
  harness   TEXT NOT NULL,
  copied_at INTEGER NOT NULL,
  PRIMARY KEY (box, harness)
) STRICT, WITHOUT ROWID;
