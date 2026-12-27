-- The model and the effort of an agent whose harness changes them only with a turn, as Codex.
-- model and effort are in use: what the harness said as its process began, or has taken with a
-- turn since. The model is '' while that isn't known, the effort where the harness named none.
-- next_model and next_effort are what the user picked for the next turn, NULL if nothing waits.
-- level is the effort that the user picked last: it goes along with another model that has it.
-- request is the hub ID of the message that began the last turn, or is to, and named_model and
-- named_effort are what that message named.
CREATE TABLE turn_models (
  box          TEXT NOT NULL,
  agent        TEXT NOT NULL,
  model        TEXT NOT NULL,
  effort       TEXT NOT NULL,
  next_model   TEXT CHECK (next_model <> ''),
  next_effort  TEXT,
  level        TEXT NOT NULL,
  request      INTEGER NOT NULL,
  named_model  TEXT,
  named_effort TEXT,
  PRIMARY KEY (box, agent),
  CHECK ((next_model IS NULL) = (next_effort IS NULL)),
  CHECK ((named_model IS NULL) = (named_effort IS NULL))
) STRICT, WITHOUT ROWID;
