-- The models that each harness offers, as JSON: one list for the host and all boxes. asked is 1 if
-- the harness's own server answered when the hub last asked for them. harness_models isn't written
-- any more, and stays for the last good hub.
CREATE TABLE harness_lists (
  harness TEXT NOT NULL PRIMARY KEY,
  list    TEXT NOT NULL,
  asked   INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
-- What agents told before: of Claude Code the latest, and of another harness the fullest.
INSERT INTO harness_lists SELECT 'claude',m.list,0 FROM agent_models m LEFT JOIN run_starts s USING(box,job)
  WHERE m.list<>'[]' ORDER BY s.at DESC LIMIT 1;
INSERT INTO harness_lists SELECT harness,list,0 FROM harness_models WHERE true ORDER BY length(list) DESC
  ON CONFLICT DO NOTHING;
