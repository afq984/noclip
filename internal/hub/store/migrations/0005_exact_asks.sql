ALTER TABLE asks ADD COLUMN source TEXT NOT NULL DEFAULT 'screen';
ALTER TABLE asks ADD COLUMN input_sha BLOB;
CREATE TABLE approval_holds (
  machine TEXT NOT NULL, terminal TEXT NOT NULL,
  boot_id TEXT NOT NULL, agent_pid INTEGER NOT NULL, agent_start INTEGER NOT NULL,
  device_id TEXT NOT NULL REFERENCES devices(id), since INTEGER NOT NULL,
  PRIMARY KEY (machine, terminal)) WITHOUT ROWID;
