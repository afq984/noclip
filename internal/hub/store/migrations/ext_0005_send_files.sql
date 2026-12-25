-- The files that a message to a host agent carried, by the request that it is.
-- No foreign key: an older hub sweeps and removes what the key would name.
CREATE TABLE send_files (
  box TEXT NOT NULL,
  source TEXT NOT NULL,
  request_key TEXT NOT NULL,
  ord INTEGER NOT NULL,
  blob TEXT NOT NULL,
  name TEXT NOT NULL,
  media TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  width INTEGER NOT NULL,
  height INTEGER NOT NULL,
  PRIMARY KEY (box, source, request_key, ord)
) STRICT, WITHOUT ROWID;
