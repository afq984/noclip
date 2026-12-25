-- What the harness of a box's or host's agent says of its models, one row for each
-- agent. job is the run that says it. list is what it offers, as JSON. model
-- and effort are what it uses, '' until it has said, and asked is the request
-- that this answers. due says that the hub has to ask for these two again.
CREATE TABLE agent_models (
  box    TEXT NOT NULL,
  agent  TEXT NOT NULL,
  job    TEXT NOT NULL,
  list   TEXT NOT NULL,
  model  TEXT NOT NULL,
  effort TEXT NOT NULL,
  asked  INTEGER NOT NULL,
  due    INTEGER NOT NULL,
  PRIMARY KEY (box, agent)
) STRICT, WITHOUT ROWID;
