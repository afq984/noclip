-- Box schema 1. All identities below a box are local to it. Keep this
-- extension independent of the base tables, including the terminal send log.
CREATE TABLE boxes (
  id TEXT PRIMARY KEY,
  label TEXT NOT NULL,
  create_device TEXT NOT NULL CHECK (create_device <> ''),
  create_key TEXT NOT NULL CHECK (length(CAST(create_key AS BLOB)) BETWEEN 1 AND 64
    AND instr(create_key,char(0)) = 0 AND create_key NOT GLOB '*[^a-zA-Z0-9_-]*'),
  create_label TEXT NOT NULL,
  create_harnesses TEXT NOT NULL CHECK (json_type(create_harnesses) = 'array'),
  created_at INTEGER NOT NULL,
  phase TEXT NOT NULL CHECK (phase IN ('creating','stopped','starting','running','stopping','deleting')),
  home TEXT NOT NULL,
  config_home TEXT NOT NULL,
  data_home TEXT NOT NULL,
  runtime_dir TEXT NOT NULL,
  state_dir TEXT NOT NULL,
  desired_revision INTEGER,
  launch_revision INTEGER,
  last_request_id INTEGER NOT NULL DEFAULT 0 CHECK (last_request_id >= 0),
  UNIQUE (create_device, create_key),
  CHECK (desired_revision IS NOT NULL OR phase IN ('creating','deleting')),
  CHECK (launch_revision IS NOT NULL OR phase NOT IN ('starting','running','stopping')),
  -- The box host is the user's own account: its home is their real home, which
  -- noclip never deletes, records as a folder it made, or copies a login into.
  CHECK (id <> 'host' OR phase <> 'deleting'),
  FOREIGN KEY (id, desired_revision) REFERENCES box_settings(box, revision),
  FOREIGN KEY (id, launch_revision) REFERENCES box_settings(box, revision)
) STRICT, WITHOUT ROWID;

CREATE TABLE box_folders (
  box TEXT NOT NULL REFERENCES boxes(id) ON DELETE CASCADE,
  role TEXT NOT NULL CHECK (role IN ('data','home','journal','runtime')),
  inode INTEGER NOT NULL CHECK (inode <> 0),
  birth_sec INTEGER NOT NULL,
  birth_nsec INTEGER NOT NULL CHECK (birth_nsec BETWEEN 0 AND 999999999),
  PRIMARY KEY (box, role),
  CHECK (box <> 'host' OR role <> 'home')
) STRICT, WITHOUT ROWID;

-- Keep the published choices even when a later revision is waiting for launch.
CREATE TABLE box_settings (
  box TEXT NOT NULL REFERENCES boxes(id) ON DELETE CASCADE,
  revision INTEGER NOT NULL CHECK (revision > 0),
  program TEXT NOT NULL,
  harnesses TEXT NOT NULL CHECK (json_type(harnesses) = 'array'),
  picks TEXT NOT NULL CHECK (picks = '[]'),
  state_dir TEXT NOT NULL,
  protect TEXT NOT NULL CHECK (json_type(protect) = 'array'),
  PRIMARY KEY (box, revision)
) STRICT, WITHOUT ROWID;

CREATE TABLE box_instances (
  box TEXT NOT NULL REFERENCES boxes(id) ON DELETE CASCADE,
  instance TEXT NOT NULL CHECK (instance <> ''),
  revision INTEGER NOT NULL,
  protocol INTEGER NOT NULL CHECK (protocol > 0),
  first_seen_at INTEGER NOT NULL,
  retired_at INTEGER,
  retired_reason TEXT,
  last_start_id INTEGER NOT NULL DEFAULT 0 CHECK (last_start_id >= 0),
  PRIMARY KEY (box, instance),
  CHECK ((retired_at IS NULL) = (retired_reason IS NULL)),
  FOREIGN KEY (box, revision) REFERENCES box_settings(box, revision)
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX box_active_instance ON box_instances(box) WHERE retired_at IS NULL;

CREATE TABLE box_starts (
  box TEXT NOT NULL REFERENCES boxes(id) ON DELETE CASCADE,
  instance TEXT NOT NULL,
  start_id INTEGER NOT NULL CHECK (start_id > 0),
  job TEXT NOT NULL,
  kind TEXT NOT NULL,                  -- agent or the specific helper
  source TEXT NOT NULL,
  request_key TEXT NOT NULL,
  agent TEXT,
  harness TEXT NOT NULL,
  revision INTEGER NOT NULL,
  session TEXT,
  task_ref TEXT,
  operation TEXT,
  requested_folder TEXT CHECK (requested_folder <> ''),
  requested_mode TEXT CHECK (requested_mode <> ''),
  requested_model TEXT CHECK (requested_model <> ''),
  folder TEXT,
  mode TEXT,
  model TEXT,
  starter TEXT,
  requested_name TEXT CHECK (requested_name <> ''),
  stock_version INTEGER,
  snapshot_policy TEXT,
  accept_incomplete_scan INTEGER,
  expected_job TEXT,
  origin_job TEXT,
  origin_turn TEXT CHECK (origin_turn <> ''),
  message TEXT CHECK (message <> ''),  -- a digest of the first message
  outcome TEXT NOT NULL DEFAULT 'pending' CHECK (outcome IN ('pending','started','notStarted','unknown')),
  process INTEGER CHECK (process > 0),
  PRIMARY KEY (box, instance, start_id),
  UNIQUE (box, job),
  UNIQUE (box, source, request_key),
  UNIQUE (box, instance, process),
  CHECK (box <> 'host' OR kind <> 'login'),
  CHECK (requested_name IS NULL OR (kind = 'agent' AND operation IS NOT 'resume')),
  CHECK ((outcome = 'started') = (process IS NOT NULL)),
  -- IS TRUE rejects a missing required choice even when the expression is NULL.
  CHECK (CASE WHEN kind='agent' AND harness='claude' THEN
    agent <> '' AND session <> '' AND folder <> '' AND mode <> '' AND model <> ''
    AND starter <> '' AND stock_version > 0 AND accept_incomplete_scan IN (0,1)
    AND ((operation='create' AND snapshot_policy='default')
      OR (operation='attach' AND snapshot_policy='off')
      OR (operation='resume' AND snapshot_policy IN ('default','off')))
  ELSE
    operation IS NULL AND requested_folder IS NULL AND requested_mode IS NULL AND requested_model IS NULL
    AND folder IS NULL AND mode IS NULL AND model IS NULL AND starter IS NULL
    AND stock_version IS NULL AND snapshot_policy IS NULL AND accept_incomplete_scan IS NULL
  END IS TRUE),
  CHECK (CASE WHEN operation='resume' THEN
    expected_job <> '' AND expected_job <> job AND origin_job <> '' AND origin_job <> job
    AND requested_folder IS NULL AND requested_mode IS NULL AND requested_model IS NULL
  ELSE
    expected_job IS NULL AND origin_job IS NULL AND origin_turn IS NULL
  END IS TRUE),
  FOREIGN KEY (box, expected_job) REFERENCES box_starts(box, job),
  FOREIGN KEY (box, origin_job) REFERENCES box_starts(box, job),
  FOREIGN KEY (box, instance) REFERENCES box_instances(box, instance) ON DELETE CASCADE,
  FOREIGN KEY (box, revision) REFERENCES box_settings(box, revision)
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX box_pending_start ON box_starts(box, instance) WHERE outcome = 'pending';
CREATE INDEX box_expected_job ON box_starts(box, expected_job) WHERE expected_job IS NOT NULL;
CREATE INDEX box_origin_job ON box_starts(box, origin_job) WHERE origin_job IS NOT NULL;

-- Both positions are consumed byte counts. Startup tracks initialization
-- alone. The decoder's versioned state holds the process's turn history.
CREATE TABLE box_processes (
  box TEXT NOT NULL,
  instance TEXT NOT NULL,
  process INTEGER NOT NULL,
  last_input_id INTEGER NOT NULL DEFAULT 0 CHECK (last_input_id >= 0),
  stdout_consumed INTEGER NOT NULL DEFAULT 0 CHECK (stdout_consumed >= 0),
  stderr_consumed INTEGER NOT NULL DEFAULT 0 CHECK (stderr_consumed >= 0),
  suspended_bytes INTEGER NOT NULL DEFAULT 0 CHECK (suspended_bytes BETWEEN 0 AND 131072),
  suspended_digest BLOB CHECK (length(suspended_digest)=32),
  bad_count INTEGER NOT NULL DEFAULT 0 CHECK (bad_count>=0),
  bad_start INTEGER CHECK (bad_start>=0),
  bad_end INTEGER CHECK (bad_end>bad_start),
  bad_code TEXT CHECK (length(bad_code) BETWEEN 1 AND 64),
  bad_move INTEGER NOT NULL DEFAULT 0 CHECK (bad_move IN (0,1)),
  stdout_eof INTEGER NOT NULL DEFAULT 0 CHECK (stdout_eof IN (0,1)),
  stderr_eof INTEGER NOT NULL DEFAULT 0 CHECK (stderr_eof IN (0,1)),
  stdout_gap INTEGER NOT NULL DEFAULT 0 CHECK (stdout_gap IN (0,1)),
  stderr_gap INTEGER NOT NULL DEFAULT 0 CHECK (stderr_gap IN (0,1)),
  adapter_version INTEGER CHECK (adapter_version > 0),
  adapter_state BLOB CHECK (length(adapter_state) <= 20971520),
  startup TEXT CHECK (startup IN ('waiting','ready','failed')),
  input_state TEXT NOT NULL DEFAULT 'open' CHECK (input_state IN ('open','closing','closed')),
  exit_code INTEGER,
  exit_unknown INTEGER NOT NULL DEFAULT 0 CHECK (exit_unknown IN (0,1)),
  forget_state TEXT NOT NULL DEFAULT 'kept' CHECK (forget_state IN ('kept','pending','forgotten')),
  PRIMARY KEY (box, instance, process),
  CHECK ((adapter_version IS NULL) = (adapter_state IS NULL)),
  CHECK (startup IS NULL OR length(adapter_state) BETWEEN 1 AND 65536),
  CHECK (exit_unknown = 0 OR exit_code IS NULL),
  FOREIGN KEY (box, instance, process) REFERENCES box_starts(box, instance, process) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

-- A held request has no input ID. A login copy records only intent, never
-- credentials or their digest. Its job identifies the harness.
CREATE TABLE box_requests (
  box TEXT NOT NULL,
  hub_id INTEGER NOT NULL CHECK (hub_id > 0),
  source TEXT NOT NULL,
  request_key TEXT NOT NULL,
  job TEXT NOT NULL,
  kind TEXT NOT NULL,
  turn TEXT,
  question TEXT,
  claimed INTEGER NOT NULL DEFAULT 0 CHECK (claimed IN (0,1)),
  state TEXT NOT NULL CHECK (state IN ('held','dispatched','discarded','local')),
  body BLOB,
  body_sha BLOB,
  line_id TEXT,
  line_version TEXT,
  line_bytes INTEGER,
  cancel_queued INTEGER,
  PRIMARY KEY (box, source, request_key),
  UNIQUE (box, hub_id),
  CHECK (box <> 'host' OR kind <> 'login'),
  CHECK (kind <> 'login' OR (body IS NULL AND body_sha IS NULL AND line_id IS NULL)),
  CHECK (kind <> 'message' OR (body_sha IS NOT NULL AND length(body_sha)=32)),
  -- Keep one canonical spelling per UUID so the index catches all collisions.
  CHECK ((line_id IS NULL AND line_version IS NULL AND line_bytes IS NULL) OR
    (length(CAST(line_id AS BLOB))=36 AND line_id GLOB '????????-????-????-????-????????????'
     AND length(replace(line_id,'-',''))=32 AND line_id NOT GLOB '*[^0-9a-f-]*'
     AND line_version <> '' AND line_bytes > 0) IS TRUE),
  CHECK (line_id IS NULL OR
    (body IS NULL AND state <> 'held') OR
    (body IS NOT NULL AND state <> 'discarded' AND length(body)=line_bytes AND substr(body,-1)=x'0a')),
  CHECK (kind NOT IN ('initialize','interrupt') OR (line_id IS NOT NULL AND state='dispatched')),
  CHECK (CASE
    WHEN state='local' THEN kind IN ('stop','drain') AND line_id IS NULL AND cancel_queued IS NULL
      AND body IS NULL AND body_sha IS NULL
    WHEN kind='stop' THEN state='dispatched' AND line_id IS NOT NULL AND cancel_queued IN (0,1)
    ELSE kind <> 'drain' AND cancel_queued IS NULL
  END IS TRUE),
  CHECK (claimed = 0 OR (turn IS NOT NULL AND question IS NOT NULL)),
  FOREIGN KEY (box, job) REFERENCES box_starts(box, job) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
CREATE INDEX box_request_job ON box_requests(box, job);
CREATE INDEX box_request_held ON box_requests(box, job) WHERE state = 'held';
CREATE UNIQUE INDEX box_question_claim ON box_requests(box, job, turn, question) WHERE claimed = 1;
CREATE UNIQUE INDEX box_request_line ON box_requests(box, job, line_id) WHERE line_id IS NOT NULL;
CREATE UNIQUE INDEX box_final_interrupt ON box_requests(box, job) WHERE kind='stop' AND state='dispatched';

CREATE TABLE box_sends (
  device_id TEXT NOT NULL CHECK (device_id <> ''),
  rid TEXT NOT NULL CHECK (length(CAST(rid AS BLOB))=65 AND rid GLOB 'b*'
    AND instr(rid,char(0))=0 AND substr(rid,2) NOT GLOB '*[^0-9a-f]*'),
  req_sha BLOB,
  box TEXT,
  agent TEXT,
  kind TEXT,
  hub_id INTEGER CHECK (hub_id > 0),
  reason TEXT CHECK (length(CAST(reason AS BLOB)) BETWEEN 1 AND 64),
  accepted_at INTEGER,
  at INTEGER NOT NULL,
  version INTEGER NOT NULL CHECK (version > 0),
  PRIMARY KEY (device_id, rid),
  UNIQUE (box, hub_id),
  -- Without a box the row is a spent key. Without a request it was refused.
  CHECK (CASE WHEN box IS NULL THEN
    req_sha IS NULL AND agent IS NULL AND kind IS NULL AND hub_id IS NULL AND reason IS NULL AND accepted_at IS NULL
  ELSE
    length(req_sha)=32 AND box <> '' AND agent <> '' AND kind <> '' AND accepted_at IS NOT NULL
    AND (hub_id IS NOT NULL OR reason IS NOT NULL)
  END IS TRUE),
  FOREIGN KEY (box, hub_id) REFERENCES box_requests(box, hub_id)
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX box_send_sync ON box_sends(device_id, version) WHERE box IS NOT NULL;

CREATE TABLE box_inputs (
  box TEXT NOT NULL,
  instance TEXT NOT NULL,
  process INTEGER NOT NULL,
  input_id INTEGER NOT NULL CHECK (input_id > 0),
  source TEXT NOT NULL,
  request_key TEXT NOT NULL,
  outcome TEXT NOT NULL DEFAULT 'pending' CHECK (outcome IN ('pending','written','notWritten','unknown')),
  PRIMARY KEY (box, instance, process, input_id),
  UNIQUE (box, source, request_key),
  FOREIGN KEY (box, instance, process) REFERENCES box_processes(box, instance, process) ON DELETE CASCADE,
  FOREIGN KEY (box, source, request_key) REFERENCES box_requests(box, source, request_key) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX box_pending_input ON box_inputs(box, instance, process) WHERE outcome = 'pending';

CREATE TABLE box_events (
  box TEXT NOT NULL,
  instance TEXT NOT NULL,
  process INTEGER NOT NULL,
  stream TEXT NOT NULL CHECK (stream IN ('stdout','stderr')),
  end_offset INTEGER NOT NULL CHECK (end_offset >= 0),
  ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
  kind TEXT NOT NULL,
  turn TEXT,
  question TEXT,
  correlation TEXT,
  version INTEGER NOT NULL CHECK (version > 0),
  payload BLOB NOT NULL CHECK (length(payload) <= 20971520),
  decision TEXT NOT NULL CHECK (decision IN ('applied','refused','recorded')),
  matched_hub_id INTEGER,
  PRIMARY KEY (box, instance, process, stream, end_offset, ordinal),
  FOREIGN KEY (box, matched_hub_id) REFERENCES box_requests(box, hub_id),
  FOREIGN KEY (box, instance, process) REFERENCES box_processes(box, instance, process) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

CREATE INDEX box_event_match ON box_events(box, matched_hub_id) WHERE matched_hub_id IS NOT NULL;
-- What the agents list reads of a process's history, on each change.
CREATE INDEX box_event_turn ON box_events(box, instance, process, kind, turn) WHERE decision='applied';

-- A fault bars sends even at zero progress. Explicit discard records loss
-- separately so the first fault survives. A NULL end means unknown extent.
CREATE TABLE box_stream_ranges (
  box TEXT NOT NULL,
  instance TEXT NOT NULL,
  process INTEGER NOT NULL,
  stream TEXT NOT NULL CHECK (stream IN ('stdout','stderr')),
  kind TEXT NOT NULL CHECK (kind IN ('fault','loss')),
  start_offset INTEGER NOT NULL CHECK (start_offset >= 0),
  end_offset INTEGER CHECK (end_offset >= start_offset),
  code TEXT NOT NULL CHECK (length(CAST(code AS BLOB)) BETWEEN 1 AND 64),
  reason TEXT NOT NULL CHECK (length(CAST(reason AS BLOB)) <= 4096),
  PRIMARY KEY (box, instance, process, stream, kind),
  FOREIGN KEY (box, instance, process) REFERENCES box_processes(box, instance, process) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

CREATE TABLE box_drivers (
  box TEXT NOT NULL,
  agent TEXT NOT NULL,
  job TEXT NOT NULL,
  harness TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '', -- the starter's, later the user's; empty without one
  session TEXT,
  turn TEXT,
  resume_job TEXT,
  resume_turn TEXT CHECK (resume_turn <> ''),
  disposition TEXT NOT NULL CHECK (disposition IN ('starting','live','unknown','ended')),
  completions INTEGER NOT NULL DEFAULT 0, -- applied results, over all its runs
  PRIMARY KEY (box, agent),
  UNIQUE (box, job),
  CHECK ((resume_job IS NULL AND resume_turn IS NULL) OR (resume_job <> '' AND session <> '') IS TRUE),
  FOREIGN KEY (box, resume_job) REFERENCES box_starts(box, job),
  FOREIGN KEY (box, job) REFERENCES box_starts(box, job) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX box_session_driver ON box_drivers(box, harness, session)
  WHERE session IS NOT NULL AND disposition <> 'ended';
CREATE INDEX box_resume_job ON box_drivers(box, resume_job) WHERE resume_job IS NOT NULL;
-- Counted as each result is saved: the agents list reads it on every change.
CREATE TRIGGER box_result_count AFTER INSERT ON box_events WHEN new.kind='result' AND new.decision='applied'
BEGIN
  UPDATE box_drivers SET completions=completions+1 WHERE box=new.box AND agent=
    (SELECT agent FROM box_starts WHERE box=new.box AND instance=new.instance AND process=new.process);
END;
