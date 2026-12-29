-- Keep the number when the owner deletes all revisions. Even a hub
-- predating presentations deletes the tree when it removes the box.
CREATE TABLE presented_changes (
  box TEXT NOT NULL REFERENCES boxes(id) ON DELETE CASCADE,
  number INTEGER NOT NULL CHECK(number > 0),
  deleted INTEGER NOT NULL DEFAULT 0 CHECK(deleted IN (0,1)),
  PRIMARY KEY (box,number)
) STRICT, WITHOUT ROWID;

CREATE TABLE change_revisions (
  accepted INTEGER PRIMARY KEY,
  box TEXT NOT NULL,
  number INTEGER NOT NULL,
  revision INTEGER NOT NULL CHECK(revision > 0),
  agent TEXT NOT NULL,
  run TEXT NOT NULL,
  harness TEXT NOT NULL,
  session TEXT,
  request_key TEXT NOT NULL,
  digest BLOB NOT NULL CHECK(length(digest)=32),
  title TEXT NOT NULL,
  at INTEGER NOT NULL,
  files INTEGER NOT NULL,
  added INTEGER NOT NULL,
  removed INTEGER NOT NULL,
  bytes INTEGER NOT NULL CHECK(bytes BETWEEN 1 AND 1048576),
  parser INTEGER NOT NULL,
  jj TEXT CHECK(json_type(jj)='object'),
  UNIQUE (box,number,revision),
  UNIQUE (box,run,request_key),
  FOREIGN KEY (box,number) REFERENCES presented_changes(box,number) ON DELETE CASCADE
) STRICT;
CREATE INDEX change_presenter ON change_revisions(box,agent,number);
CREATE INDEX change_bytes ON change_revisions(bytes);

CREATE TABLE change_diffs (
  accepted INTEGER PRIMARY KEY REFERENCES change_revisions(accepted) ON DELETE CASCADE,
  diff BLOB NOT NULL
) STRICT;
