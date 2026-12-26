-- A prompt may answer a question or introduce a new user step. Keep the
-- process's first evidence separate from a verified link to that step.
CREATE TABLE agy_prompts (
  box        TEXT NOT NULL,
  hub_id     INTEGER NOT NULL,
  answer     TEXT CHECK (answer <> ''),
  message    TEXT CHECK (message <> ''),
  call       TEXT CHECK (call <> ''),
  session    TEXT CHECK (session <> ''),
  trajectory TEXT CHECK (trajectory <> ''),
  turn       TEXT CHECK (turn <> ''),
  idx        INTEGER CHECK (idx >= 0),
  key        TEXT CHECK (key <> ''),
  line       TEXT CHECK (line <> ''),
  PRIMARY KEY (box, hub_id),
  FOREIGN KEY (box, hub_id) REFERENCES box_requests(box, hub_id) ON DELETE CASCADE,
  CHECK (message IS NULL OR call IS NULL),
  CHECK ((session IS NULL AND trajectory IS NULL AND turn IS NULL AND idx IS NULL AND key IS NULL AND line IS NULL)
      OR (answer IS NULL AND (message IS NOT NULL OR call IS NOT NULL)
          AND session IS NOT NULL AND trajectory IS NOT NULL AND turn IS NOT NULL AND idx IS NOT NULL
          AND key IS NOT NULL AND line IS NOT NULL))
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX agy_user_step ON agy_prompts(box, session, trajectory, idx) WHERE idx IS NOT NULL;
