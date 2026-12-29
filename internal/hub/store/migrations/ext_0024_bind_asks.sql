-- The bind mounts that a box was created with, as box.create named them, to
-- tell a retry from another request under the same key. No row: it named none.
CREATE TABLE bind_asks (
  box   TEXT NOT NULL PRIMARY KEY,
  asked TEXT NOT NULL
) STRICT, WITHOUT ROWID;
