-- The question that a run's last turn ended with. The next prompt answers it. Who
-- wrote a message up to "since" hadn't seen the question.
CREATE TABLE agy_questions (
  box   TEXT NOT NULL,
  job   TEXT NOT NULL,
  call  TEXT NOT NULL CHECK (call <> ''),
  since INTEGER NOT NULL CHECK (since >= 0), -- a hub ID
  PRIMARY KEY (box, job),
  FOREIGN KEY (box, job) REFERENCES box_starts(box, job) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
