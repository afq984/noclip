-- What the harness of a box's or host's agent says of its models, one row for each
-- agent. job is the run that says it. list is what it offers, as JSON. model and
-- effort are what it uses, '' until it has said. Only answers to requests from
-- since on say these two: with each change it is the next request. due is 0 once
-- such an answer has come, 1 while it has to be asked for, and 2 from then on.
-- message is the user's message that may have made the change, or 0.
CREATE TABLE agent_models (
  box     TEXT NOT NULL,
  agent   TEXT NOT NULL,
  job     TEXT NOT NULL,
  list    TEXT NOT NULL,
  model   TEXT NOT NULL,
  effort  TEXT NOT NULL,
  since   INTEGER NOT NULL,
  due     INTEGER NOT NULL,
  message INTEGER NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
