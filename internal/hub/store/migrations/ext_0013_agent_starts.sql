-- What is saved of a start of an agent whose harness isn't Claude Code, beside its row
-- in box_starts: that table takes these for Claude Code alone, and the last good hub
-- compares its definition. Both rows come in one transaction. requested_* is what was
-- asked for, NULL where nothing was, and folder, mode and model what the agent got. On
-- a Resume, expected_job is the run it replaces, and origin_job and origin_turn the
-- run and the unfinished turn that it goes on from.
CREATE TABLE agent_starts (
  box              TEXT NOT NULL,
  job              TEXT NOT NULL,
  operation        TEXT NOT NULL CHECK (operation IN ('create','attach','resume')),
  requested_folder TEXT CHECK (requested_folder <> ''),
  requested_mode   TEXT CHECK (requested_mode <> ''),
  requested_model  TEXT CHECK (requested_model <> ''),
  folder           TEXT NOT NULL CHECK (folder <> ''),
  mode             TEXT NOT NULL CHECK (mode <> ''),
  model            TEXT NOT NULL CHECK (model <> ''),
  starter          TEXT NOT NULL CHECK (starter <> ''),
  stock_version    INTEGER NOT NULL CHECK (stock_version > 0),
  expected_job     TEXT,
  origin_job       TEXT,
  origin_turn      TEXT CHECK (origin_turn <> ''),
  PRIMARY KEY (box, job),
  CHECK (CASE WHEN operation='resume' THEN
    expected_job <> '' AND expected_job <> job AND origin_job <> '' AND origin_job <> job
    AND requested_folder IS NULL AND requested_mode IS NULL AND requested_model IS NULL
  ELSE
    expected_job IS NULL AND origin_job IS NULL AND origin_turn IS NULL
  END IS TRUE),
  FOREIGN KEY (box, expected_job) REFERENCES box_starts(box, job),
  FOREIGN KEY (box, origin_job) REFERENCES box_starts(box, job),
  FOREIGN KEY (box, job) REFERENCES box_starts(box, job) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
CREATE INDEX agent_expected_job ON agent_starts(box, expected_job) WHERE expected_job IS NOT NULL;
CREATE INDEX agent_origin_job ON agent_starts(box, origin_job) WHERE origin_job IS NOT NULL;
