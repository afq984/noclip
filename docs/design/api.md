# Hub data model and APIs

Inputs:
- `docs/working-decisions.md`;
- `docs/design/ux.md` (cited `ux §5.2`);
- `docs/design/transcript-events.md` (cited `te §3.3`);
- [integrations.md](integrations.md) (herdr, Claude Code and Codex behaviour), plus `internal/proto`,
  `cmd/coord` and `internal/transport`.

herdr facts come from `herdr api schema` 0.9.5 (protocol 22) and collie's `HERDR_API.md`. Collie's
`pairing.ts`, `push.ts` and ADR 0010 were read for ideas only.

## 0. Key decisions and conventions

- **K1. One WebSocket.** The client uses one WebSocket (`/v1/ws`, permessage-deflate) plus two
  plain HTTPS endpoints (§2.1).
- **K2. Device credential.** A non-extractable WebCrypto ECDSA P-256 key signs a per-connection
  nonce. There are no cookies, no bearer tokens and no WebAuthn (§3).
- **K3. Screen work runs on the coordinator.** It converts `ansi` reads to styled runs,
  hashes and detects dialogs with per-agent profiles. The hub holds what needs state: dialog ids,
  per-viewer diffs and the send log (§5).
- **K4. One path for typing.** Every byte typed into a pane goes through one coordinator method,
  `input.send`. Under a machine-wide lock per terminal, it re-reads the screen, checks the aim, types
  and verifies. Other herdr mutation is debug-only (§5.5).
- **K5. One table for the send log and the queue: `sends`.** Queued text is the only user text at
  rest on the hub. It is bounded, and wiped at the final outcome (§1.4).
- **K6. Input is serialized per agent.** Each agent has an in-memory lane that runs one input
  operation at a time. Every row transition is a conditional `UPDATE` made under the lane's lock
  (§2.6).

**Conventions.**
- **Times:** integer Unix milliseconds on the hub clock, except `clientAt`.
- **Wire JSON:** lowerCamel keys; optional fields are omitted.
- **Identity:**
  - `m` is the machine: the herdr machine profile id, or `local`.
  - `term` is the herdr `terminal_id`; an agent is `m/term`.
  - `key` is a transcript stream key (`te §3.1`); a conversation is `(m, key)`.
- **Screen and dialog hashes:** hex of the first 16 bytes of SHA-256.
- **`textSha`:** the full SHA-256 of `coordapi.Normalize(text)`, where `Normalize` applies NFC,
  turns `\r\n` into `\n` and trims trailing whitespace. Both sides use the same function.
- **Ids:** a prefix plus lowercase unpadded base32 of `crypto/rand` bytes: `dev_` (16 bytes), `dlg_`
  (10 bytes) and `hub_` (16 bytes).

## 1. Hub storage

### 1.1 Files and the invariant

| File | Default path | Mode |
|---|---|---|
| Database | `$XDG_STATE_HOME/noclip/hub.db` (+ `-wal`, `-shm`) | 0600, directory 0700 |
| Secrets | `$XDG_STATE_HOME/noclip/secrets.json` | 0600 |
| Settings | `$XDG_CONFIG_HOME/noclip/noclip.toml`: public URL, push subject, delays, limits, retention | hand-edited |
| Admin socket | `$XDG_RUNTIME_DIR/noclip/admin.sock` (§6) | 0600, directory 0700 |

**Invariant: no transcript or screen text at rest on the hub.**
- **Never written** to SQLite, logs, crash output or temp files: transcript text, screen rows,
  dialog titles, subjects and option labels, first prompts, and activity lines.
- **What the hub stores:** metadata (herdr's terminal title, pane label and cwd, per docs/working-decisions.md, UX decision 7), hashes, event ids and dialog ids.
- **In memory only:** the last frame per viewed agent, the current Ask, and `line2`.
- **The one exception:** queued and in-flight send text (§1.4).
- **Logs:** byte counts and 8-character sha prefixes only. A send test captures every log line and
  greps it for the sent text.
- **Coordinator stderr:** goes through a writer that caps lines at 512 bytes and 20 lines a minute
  per machine. The coordinator never logs params or screen text.

### 1.2 Driver and pragmas

- **Driver:** `modernc.org/sqlite` (pure Go), pinned.
- **Connections:** one `*sql.DB` with `SetMaxOpenConns(1)`. Writes use `BEGIN IMMEDIATE`. Only
  `noclip serve` opens the database (§6).
- **Pragmas, set on open:**
  - `journal_mode=WAL`;
  - `synchronous=FULL`: an accepted send must survive power loss, or a retry could repeat it
    (§7.3);
  - `foreign_keys=ON`;
  - `busy_timeout=5000`;
  - `secure_delete=ON`: wiped text is zeroed in freed pages;
  - `temp_store=MEMORY`.
- **Checkpoint:** after a transaction that wipes text, run `PRAGMA wal_checkpoint(TRUNCATE)`, at
  most once a minute.

### 1.3 Schema (`internal/hub/store/migrations/0001_init.sql`)

```sql
CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) WITHOUT ROWID;
INSERT INTO meta VALUES ('send_version', '0');   -- sync counter for the sends stream (§2.2)

CREATE TABLE devices (
  id           TEXT PRIMARY KEY,                 -- dev_…
  name         TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
  pubkey_spki  BLOB NOT NULL,                    -- ECDSA P-256 SubjectPublicKeyInfo, DER
  pubkey_sha   BLOB NOT NULL UNIQUE,             -- sha256(pubkey_spki)
  user_agent   TEXT,                             -- ≤ 160 chars, display only
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,                 -- written at most once per 5 min
  revoked_at   INTEGER                           -- set ⇒ refused forever; row kept for the audit
);

CREATE TABLE pairing (                            -- at most one pending code
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  code_mac   BLOB NOT NULL,                      -- HMAC-SHA256(hmacKey, normalised code)
  expires_at INTEGER NOT NULL,                   -- created + 10 min
  tries_left INTEGER NOT NULL                    -- starts at 5
);

CREATE TABLE push_subscriptions (
  endpoint   TEXT PRIMARY KEY CHECK (length(endpoint) <= 2048),
  device_id  TEXT NOT NULL REFERENCES devices(id),
  p256dh     BLOB NOT NULL,                      -- 65 bytes, uncompressed point
  auth       BLOB NOT NULL,                      -- 16 bytes
  vapid_sha  BLOB NOT NULL,                      -- sha256 of the VAPID public key it was made for
  created_at INTEGER NOT NULL,
  last_ok_at INTEGER,
  fail_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX push_by_device ON push_subscriptions(device_id);

CREATE TABLE notify_rules (                       -- one row per device, created at pairing
  device_id     TEXT PRIMARY KEY REFERENCES devices(id),
  needs_you     INTEGER NOT NULL DEFAULT 1,
  finished      INTEGER NOT NULL DEFAULT 1,
  errors        INTEGER NOT NULL DEFAULT 1,      -- for herdr-core; nothing fires it on 0.9.5
  unreachable   INTEGER NOT NULL DEFAULT 0,
  show_text     INTEGER NOT NULL DEFAULT 1,
  snooze_until  INTEGER,
  snoozed_n     INTEGER NOT NULL DEFAULT 0,      -- pushes swallowed by the current snooze
  snoozed_names TEXT,                            -- JSON array of ≤ 5 agent display names
  updated_at    INTEGER NOT NULL
);

CREATE TABLE sends (                              -- the send log, the queue and the audit trail
  id          INTEGER PRIMARY KEY,               -- hub send id; "s<id>" towards the coordinator
  device_id   TEXT NOT NULL REFERENCES devices(id),
  rid         TEXT NOT NULL CHECK (length(rid) BETWEEN 8 AND 64),  -- client request id
  req_sha     BLOB NOT NULL,                     -- sha256 of the canonical request (§2.6)
  machine     TEXT NOT NULL,
  terminal    TEXT NOT NULL,
  conv_key    TEXT,                              -- stream key the aim names, if any
  kind        TEXT NOT NULL CHECK (kind IN ('text','ask','keys','raw','interrupt')),
  aim         TEXT NOT NULL,                     -- JSON as received: ids and hashes only
  dialog_id   TEXT,                              -- ask, or keys aimed at a dialog
  keys        TEXT,                              -- JSON {keys,count} | {option} | {key}; ask text lives only in text
  text        TEXT,                              -- text/raw only; NULL once state = 'done'
  text_sha    BLOB,                              -- kept after the wipe (allow list, reconciliation)
  text_bytes  INTEGER,
  state       TEXT NOT NULL CHECK (state IN ('accepted','queued','sending','done')),
  outcome     TEXT CHECK (outcome IN
                ('delivered','refused','unconfirmed','mismatch','cancelled','expired','unknown','failed')),
  reason      TEXT,                              -- refusal/failure code (§2.5)
  detail      TEXT,                              -- JSON for the client; no screen text
  prompt_id   TEXT,                              -- transcript event id of the delivered prompt
  queued_completion INTEGER,                     -- herdr completion_seq when last (re)queued
  held_ms     INTEGER NOT NULL DEFAULT 0,        -- time spent in the device outbox, client-reported
  client_at   INTEGER NOT NULL,                  -- client clock, display only
  accepted_at INTEGER NOT NULL,
  started_at  INTEGER,
  finished_at INTEGER,
  version     INTEGER NOT NULL,                  -- meta.send_version at the last change
  UNIQUE (device_id, rid),
  CHECK ((state = 'done') = (outcome IS NOT NULL)),
  CHECK (state <> 'done' OR text IS NULL)
);
CREATE INDEX sends_open ON sends(machine, terminal, accepted_at, id) WHERE state <> 'done';
CREATE INDEX sends_sync ON sends(device_id, version);
CREATE INDEX sends_done ON sends(finished_at) WHERE state = 'done';

CREATE TABLE asks (                               -- dialog episodes: id ↔ (block_seq, hash)
  id          TEXT PRIMARY KEY,                  -- dlg_…
  machine     TEXT NOT NULL,
  terminal    TEXT NOT NULL,
  conv_key    TEXT,
  block_seq   INTEGER NOT NULL,                  -- herdr state_change_seq on entering blocked
  dialog_hash TEXT NOT NULL,                     -- Dialog.Hash; '' when the screen was unreadable
  call_id     TEXT,                              -- pending tool call, when the transcript names one
  kind        TEXT NOT NULL,                     -- permission|question|plan|trust|unknown
  opened_at   INTEGER NOT NULL,
  closed_at   INTEGER,
  spent_by    INTEGER REFERENCES sends(id)       -- a hub send that may have pressed its commit key
);
CREATE UNIQUE INDEX asks_open ON asks(machine, terminal, block_seq, dialog_hash) WHERE closed_at IS NULL;

CREATE TABLE sightings (                          -- History; herdr forgets closed panes
  machine       TEXT NOT NULL,
  conv_key      TEXT NOT NULL,
  kind          TEXT NOT NULL,                   -- claude|codex
  terminal      TEXT NOT NULL,                   -- last terminal it was live in
  title         TEXT,                            -- herdr terminal_title_stripped, ≤ 200 chars
  label         TEXT,                            -- herdr pane label
  cwd           TEXT,
  first_seen_at INTEGER NOT NULL,
  last_seen_at  INTEGER NOT NULL,                -- written at most once per 60 s
  settled_at    INTEGER,                         -- last working→idle/done (unseen, ux §2.2)
  ended_at      INTEGER,
  PRIMARY KEY (machine, conv_key)
) WITHOUT ROWID;
CREATE INDEX sightings_recent ON sightings(last_seen_at DESC, machine, conv_key);

CREATE TABLE notifications (                      -- push dedup and audit
  machine    TEXT NOT NULL,
  terminal   TEXT NOT NULL,                      -- '' for machine-level kinds (unreachable)
  episode    TEXT NOT NULL,                      -- 'b<block_seq>'|'c<completion_seq>'|'s<state_change_seq>'|'u<down_since>'
  kind       TEXT NOT NULL,                      -- needs_you|reminder|finished|unreachable
  conv_key   TEXT,                               -- informational, not part of the key
  decided_at INTEGER NOT NULL,
  result     TEXT NOT NULL,                      -- pending|sent|suppressed|snoozed|disabled|failed
  pushed     INTEGER NOT NULL DEFAULT 0,         -- subscriptions that answered 201
  PRIMARY KEY (machine, terminal, episode, kind)
) WITHOUT ROWID;
```

### 1.4 Queued text: counted and bounded

Queued text counts against the invariant, so the schema enforces its life:
1. it is written once, at accept;
2. it is read at delivery;
3. it is set to `NULL` together with `state='done'`, which the `CHECK` enforces.

Limits, from `noclip.toml [limits]`:

| Limit | Default | Refusal |
|---|---|---|
| Text per send | ≤ 16 KiB of UTF-8 | `too_large` |
| Non-done sends per agent | ≤ 8 | `queue_full` |
| Non-done sends per device | ≤ 32 | `queue_full` |
| Text in non-done rows, hub-wide | ≤ 4 MiB | `queue_full` |
| Time queued | 24 h (`queue_expiry_hours`) | `expired/queued_too_long` |

### 1.5 Retention and migrations

**Retention.** An hourly job, which takes each lane's lock for that lane's sends (§2.6), deletes:
- `done` sends after 90 days;
- closed asks after 30 days, before their sends;
- notifications after 30 days;
- an expired `pairing` row;
- migration backups after 24 h.

It also expires queued sends. Session sightings and revoked devices stay. `PRAGMA optimize` runs daily.

**Migrations.** Files are `migrations/NNNN_name.sql`: embedded, forward-only, and never edited once
applied. `noclip serve` on startup:
1. take the `serve.lock` flock (§6);
2. read `PRAGMA user_version`, and refuse if it is newer than the newest file;
3. if it is older, write `VACUUM INTO 'hub.db.pre-<N>'` at 0600. It may hold queued text, so
   retention deletes it after 24 h;
4. apply each newer file in its own `BEGIN IMMEDIATE`, which also sets `user_version`.

A test migrates an empty database to the latest version and compares it with the golden
`schema.sql`.

### 1.6 Secrets file

```json
{"version":1,"hubId":"hub_…","createdAt":1762100000000,
 "vapid":{"d":"<b64url 32-byte scalar>","pub":"<b64url 65-byte point>"},"hmacKey":"<b64url 32 bytes>"}
```

- **Creation:** on first start: a temp file at 0600, fsync, rename, then fsync the directory.
- **Permissions:** the hub refuses to start if the file or its directory is group- or
  world-accessible.
- **`hmacKey`:** working-decisions.md's "session key", renamed because this design has no sessions (K2).
  It keys the pairing-code MAC, so a copy of `hub.db` can't brute-force a pending code offline.
- **`hubId`:** signed in every auth (§3.2).
- **Rotation:** `noclip secrets rotate-vapid` goes through the admin socket. It replaces `vapid` and
  deletes every subscription; clients see the new `welcome.vapidKey` and subscribe again.

## 2. Hub ↔ client protocol

### 2.1 Transport

**Recommendation: HTTPS for the shell, pairing and metadata, plus one WebSocket for everything
live.** Over SSE plus POST it saves:
- **round trips:** one TLS connection and one reconnect, instead of a stream plus a request per
  send, key and presence change;
- **a second channel:** acks and key-pad round trips are naturally two-way;
- **bytes:** permessage-deflate with context takeover compresses repeated keys and names *across*
  messages. SSE gets only per-response gzip, which proxies tend to buffer. gzip alone already gives
  about 3.3× on transcript JSON (`te §4.1`).

**Server.**
- **Library:** `github.com/coder/websocket`, with `CompressionContextTakeover` and a 128-byte
  threshold. A client without deflate still works.
- **Read limit:** 64 KiB per client message.
- **Listening:** deployed hubs use `listen = "unix:/absolute/path.sock"` behind Tailscale
  serve (§3.4). Loopback TCP remains available when `tailscale_logins` is empty.

| Endpoint | Auth | Purpose |
|---|---|---|
| `GET /`, `/assets/*`, `/sw.js`, `/manifest.webmanifest` | none (no data) | PWA shell; hashed, immutable, precompressed |
| `GET /v1/meta` | none | `{hubId, version, shell, vapidKey}` |
| `POST /v1/pair` | pairing code | §3.1 |
| `GET /v1/ws`, subprotocol `hub.v1` | in-band signature | everything else |

When `tailscale_logins` is non-empty, every HTTP request in this table, every other
asset or route, and the WebSocket upgrade also require `Tailscale-User-Login` to match
an entry using ASCII case-insensitive comparison, without trimming or normalization.
A missing or wrong login receives **403** with the plain-text body
`This hub only accepts its owner's Tailscale account.` (followed by a newline),
before routing or upgrading. Expected logins are never returned. Each refusal logs
the presented login (or `none`) and `X-Forwarded-For` on one line. An empty list keeps
the existing endpoint authentication behavior.

**Envelope.** Every message is an object with `t`.
- **Requests:** a client request carries `id`, at most 16 characters and unique per connection.
- **Replies:** carry `re`, and are either the typed result or
  `{"t":"err","re","code","msg","detail"?,"retry"?}`.
- **Hub-initiated messages** have no `re`.
- **Unknown types:** an unknown client `t` gets `err{bad_request}`; the client ignores unknown hub
  types.

**Heartbeat.**
- **Client:** `ping` every 20 s, answered by `pong{now}`. The client uses it for RTT (ux §8.3).
- **Hub:** closes a socket that has been silent for 60 s, and sends WebSocket-level pings every
  30 s.

**Outbound priorities**, highest first:
1. `pong`, `err`, replies and `send.state`;
2. `agents.*`;
3. `conv.*` and `history.*`;
4. `screen.*`.

A new screen message for an agent replaces the queued one. Over 4 MiB queued, the hub closes the
socket with 4408.

| Close code | Meaning | Client action |
|---|---|---|
| 4400 | bad request or auth timeout | reconnect |
| 4401 | unknown device or bad signature | Pairing; nothing stored is deleted |
| 4403 | revoked | clear IndexedDB, then Pairing ("This device was unpaired") |
| 4408 | too slow | reconnect |
| 4426 | protocol version, or an app from before Codex | update the shell and reload |

### 2.2 Connect, streams, resume, client cache

```
hub → {"t":"hello","proto":3,"hubId":"hub_…","nonce":"<b64url 32 bytes>","now":1762100000000}
cli → {"t":"auth","proto":3,"device":"dev_…","sig":"<b64url 64-byte r||s>","shell":"<build>"}
hub → {"t":"welcome","device":{"id":"dev_…","name":"Sam's iPhone"},"epoch":"e_…","now":…,"vapidKey":"…",
       "limits":{"textBytes":16384,"queuePerAgent":8},"settings":{"delays":{"needsYouS":20}}}
cli → {"t":"resume","id":"1","agents":{"epoch":"e_…","v":5512},"sends":{"since":88231},
       "presence":{"m":"devbox","term":"t7","view":"transcript","visible":true,"active":true}}
```

**Before `welcome`** the hub accepts only `auth`, and explicitly closes with 4400 (`auth timeout`)
after 10 s, so a slow valid device reconnects rather than being sent to Pairing. Invalid credentials
still close with 4401. `proto` is the
hub↔client protocol version (3), independent of the coordinator protocol (3, §5). A version
mismatch closes with 4426 so the cached web shell updates. The WebSocket subprotocol remains `hub.v1`
so older shells can reach that update path.
`shell` names the app. The hub also closes `"lit"`, the app from before Codex, with 4426: its page
could send a Codex draft to Claude Code. The app now sends `"lit-2"`; `proto` stays 3, so that it
still works with the earlier hub. A page with no `shell` is let in.

**On `resume`** the hub **first registers the connection** for live agent deltas and `send.state`,
then computes the catch-up. Registration and the agents journal read happen under the state lock,
so nothing commits unseen in between.

| Stream | Sequence | Resume |
|---|---|---|
| `agents` | `(epoch, v)`: `epoch` is random per hub process; `v` rises by 1 per change | Same epoch and `v` still in the journal (the last 1024 deltas): the deltas after `v`. Otherwise an `agents.snapshot`, in pages when long (§2.9). |
| `sends` (own device) | `version` (`meta.send_version`, persistent) | The oldest 500 rows with `version > since`, in order, then `{"t":"sends.more","since":<last>}` if more remain. The client asks again with that value. `since` is the highest version the client has stored. |
| `boxSends` (own device) | `version` of `box.send.state` | Every box message changed since, up to 100 (§2.9). |
| `conv` | the transcript `cursor` (`te §3.3`) | `conv.open` with the cached cursor (§2.3) |
| `screen` | `rev` per agent, in memory | `screen.view` |

**A later `resume`** on a connection can overtake what is still queued, so it moves no cursor back: an older `(epoch, v)`
in the same epoch is ignored. Its `sends.since` and `chat.since` aren't taken at all, as the hub keeps its own place:
the reply to a new message can put the app's ahead of pages still to come. An app that wants a list again leaves `agents`
or `sends` out. Leaving `chat` out changes nothing. A `resume` while a list is arriving in pages (§2.9) drops the pages
not yet queued, and the hub answers from where this one says the app is. The app keeps its old list until a new one is
whole.

**Ordering.** One publisher per connection emits `send.state` by re-reading `sends` in `version`
order after each commit, so a device never sees version N+1 before N.

**Client IndexedDB.**

| Store | Key | Contents |
|---|---|---|
| `cred` | singleton | `{hubId, deviceId, keyPair}`; the private key is non-extractable |
| `agents` | singleton | `{epoch, v, snapshot}` |
| `streams` | `[m, key]` | header `{gen, pv}`, cursor, `start`, `fromStart`, last-open time |
| `events` | `[m, key, off, n]` | transcript events (`te §1.3.5`) |
| `sends` | `rid` | `{rid, m, term, conv, kind, aim, payload, state, outcome, reason, clientAt, version}`. The outbox is the rows with `state:"held"`. |
| `drafts`, `marks`, `prefs`, `summaries` | | ux §5.3, §2.2, §4.5, §4.3 |

**Cache limits.**
- `events` is capped at 50 MB and evicts whole streams, least recently opened first.
- Never evicted: `cred`, unfinished `sends` and `drafts`.
- Screen frames are never persisted.
- Unpair and revocation delete the database, the notifications shown and the push subscription.
  One that is cut off is finished before the phone pairs again, and other open pages stop first.
- The database records its hub's ID. A phone paired with a hub that has another ID deletes what is
  stored before any of it is read or sent.

### 2.3 Agents, Ask cards, conversations

```json
{"t":"agents.snapshot","epoch":"e_…","v":5512,
 "machines":[{"m":"local","label":"Local","state":"up"},
             {"m":"devbox","label":"devbox","state":"down","since":1762099000000,"error":"ssh: exit 255"}],
 "agents":[Agent,…]}
{"t":"agents.delta","epoch":"e_…","v":5513,"upsert":[Agent],"remove":[{"m":"devbox","term":"t3","at":…}],"machines":[…]}

Agent = {"m":"devbox","term":"t7","kind":"claude","name":"api-refactor","label":"api-refactor",
  "harnessName":"Claude","capabilities":{"hold":true,"typedAnswers":true,"holdShowsDialog":true},
  "title":"Fix flaky auth test","cwd":"~/src/api","status":"blocked","since":…,"turnStartedAt":…,
  "settledAt":…,"completionSeq":12,"line2":{"text":"Allow Bash: go test ./auth/...","src":"dialog"},
  "conv":{"key":"claude/0b5f…","liveness":"live"},"ask":Ask,
  "answered":{"dialog":"dlg_…","by":"Work laptop","label":"Yes","at":…},"queued":1,"stale":false,"asOf":…}
```

**Machines and deltas.**
- **Machine `state`:** `up | connecting | down | incompatible`.
- **`machines`:** a snapshot lists the machines the hub has registered by then, possibly none, ordered
  by `m` and over all its pages (§2.9), and replaces the app's list. `agents.delta` has only the
  machines that changed, each whole: the app replaces or adds by `m` and keeps the others. A delta
  never removes one.
- **`remove`:** the pane is gone ("Ended", ux §4.1).
- **Deltas** carry whole records. Status and Ask changes go at once; other changes are coalesced to
  at most one per agent per second.

**Harness capabilities.** Clients use `capabilities.hold` for Hold availability and
`capabilities.typedAnswers` for typed answers. `hold` describes harness support, while
`approvals.hold` describes the agent's current setting. `capabilities.holdShowsDialog`
indicates that the terminal may show an approval during a hold. Missing capabilities
default to false. Use `harnessName` in prose and `kind` as a display identifier.
A permission Ask may carry a hub-supplied `badge` for its heading.

**Hold settings.** The authenticated agent stream includes `approvalDefaults` in
`agents.snapshot` and when the settings change in `agents.delta`. Each entry has
`kind`, `name`, `hold`, and `holdShowsDialog`. Entries follow the harness table order
and include only harnesses that support Hold. The entry's `hold` is the effective
default: the owner's explicit choice, or `holdShowsDialog` when no choice is stored.
A paired device stores an explicit on or off with `approvals.default.set{id,kind,hold}`.
An agent's `approvals.hold` is its effective setting, `defaultHold` is the effective
harness default and `overridden` marks a process override.
Omitted flags are false. `approvals.set{id,m,term,hold}` takes a boolean to set
an override or `null` to follow the default. Both mutations reply `ok{re}`.
An agent whose live process cannot be identified has `approvals.processUnavailable`
and an effective Hold of false. An override request for that process returns
`approval_process_unavailable`.

**Ended holds.** A screen fallback issues a new screen-bound Ask with `state:"fallback"`
and its previous held ID in `prev`. `fallbackCause:"interrupted"` means the hook closed
early or the keepalive failed. `"disconnected"` means a fresh screen observation followed a
lost link. `state:"unknown"` locks the Ask while the link is unavailable or while it is
unclear whether the harness received a decision. A possibly answered Ask keeps its original
binding until a fresh live-screen read shows the prompt has cleared or the hub observes
a different live session.

**Explicit management.** An Agent carries `managed: { by: { m, term }, away?: true }`
when the owner has assigned a manager. The hub persists the link and its Unix
millisecond timestamp in `managed_agents`. Links survive pane reuse and hub restarts.

An authenticated request
`{"t":"agent.manage","id":"m1","m":"local","term":"t7","managed":true,"by":{"m":"local","term":"t3"}}`
assigns or replaces the manager. Send `managed:false` and omit `by` to clear the link. Success replies with
`{"t":"ok","re":"m1"}` and publishes the changed Agent through `agents.delta`.
An omitted manager on assignment returns `manager_required`. An unmark with
`by` returns `bad_request`. Cross-machine, self and cyclic links return
`other_machine`, `self` and `cycle` respectively. A missing manager or one on
a machine awaiting its first fresh snapshot returns `unknown_manager`.
The same-user local admin commands are `noclip agents manage <pane-or-terminal>
--by <pane-or-terminal> [--machine <m>]` and `noclip agents unmanage
<pane-or-terminal> [--machine <m>]`; machine defaults to `local`. Pane IDs resolve
from the coordinator snapshot on that machine. Results print the resolved
`m`, `term`, `managed` boolean, and `by` for an assignment. A worker's terminal
ID can be assigned before it appears, with a current manager.

The hub removes a link after the worker is continuously absent for 60 seconds
on an up machine with a fresh snapshot. If the manager is continuously absent
for that long, the hub derives `managed.away: true` and publishes the change
through `agents.delta`. Disconnects reset pending absence clocks. The worker
counts as yours while its manager is away, including during a reconnect.
It goes quiet when the manager is seen again on an up, ready machine.
Quiet agents stay out of attention counts, non-chat pushes and
Alt+N/↑/↓ navigation. They remain interactive when opened.

**Agent fields.**

| Field | Values and source |
|---|---|
| `status` | herdr's `idle \| working \| blocked \| done \| unknown` |
| `name` | label, else title, else the cwd basename |
| `line2.src` | `dialog \| step \| reply` |
| `ask` | present exactly while `status == "blocked"`, parsed or not |
| `answered` | the last episode a hub send answered, kept for 10 min; `typed:true` has an empty `label` and displays “You typed an answer” or “<device> typed an answer” |
| `queued` | non-done sends of all devices |
| `stale` and `asOf` | `stale` is true while the machine isn't `up`; `asOf` freezes then |

```json
Ask = {"id":"dlg_7kq2…","hash":"9f1c…","exact":"77ab…","kind":"permission","parsed":true,"title":"Bash command",
  "subject":"rm -rf build/ && make\nClean and rebuild the project","question":"Do you want to proceed?",
  "options":[{"n":"1","key":"1","label":"Yes","role":"approve","def":true},
             {"n":"2","key":"2","label":"Yes, and don't ask again for rm -rf build/*","role":"approve_always"},
             {"n":"3","key":"3","label":"No, and tell Claude what to do differently","role":"deny_feedback"}],
  "footerKeys":["Escape","Tab"],"multi":[1,3],"callId":"toolu_01…","openedAt":…,"asOf":…}
```

**Ask fields.**

| Field | Values and limits |
|---|---|
| `kind` | `permission \| question \| plan \| trust \| unknown` |
| `role` | `approve \| approve_always \| deny \| deny_feedback \| answer \| submit \| other`. `approve_always` identifies permission widening; every option selects, then Send confirms. |
| `multi` | `[i, n]`: question *i* of *n* in a multi-question dialog (ux §6.2) |
| `needsText` | `true` marks a field; only measured Claude question fields accept Ask text (docs/working-decisions.md, UX decision 4) |
| unparsed | `parsed:false` and `options:[]`; `title` is the last non-blank row above the input box |
| size | `subject` ≤ 1 KiB; `title` and `question` ≤ 200 chars; ≤ 12 options with labels and hints ≤ 200 chars; ≤ 3 KiB total, shrinking hints before labels |
| `clipped` | an option label or hint was shortened; typed sends to that field refuse with `answer_field_busy` because the full desk value was not shown |
| text | every string is shown as the agent wrote it |

**Conversations** pass the transcript model through unchanged (`te §1`, `te §4.4`). The hub adds
`m` and its envelope.

| Client → hub | Hub does | Reply |
|---|---|---|
| `{"t":"conv.open","id","m","key"\|"parent":{"key","toolUseId"},"cursor"?,"budget"?:{"bytes","turns"}}` | `transcript.open` (§5.2), then `read since cursor` or `read tail` | `conv.page` |
| `{"t":"conv.more","id","m","key","cursor"}` | `read since`: catch-up paging, paced by the client | `conv.page` |
| `{"t":"conv.before","id","m","key","before":"<Pos>","budget"?}` | `read before` | `conv.page` |
| `{"t":"conv.fetch","id","m","key","handle","offset"?,"limit"?}` | `transcript.fetch` (≤ 20 KiB) | `{"t":"conv.text","re",…}` |
| `{"t":"conv.close","m","key"}` | cancels the live watch | — |

```json
{"t":"conv.page","re":"7","m":"devbox","key":"claude/0b5f…","stream":{"key":"…","gen":"…","pv":"…"},
 "liveness":{"state":"live"},"events":[…],"agents":{…},"start":"<Pos>","previousPrompt":"18734:0","cursor":"c3:…","fromStart":false,
 "more":false,"reset":{"reason":"rewritten"}}
{"t":"conv.events","m":"devbox","key":"…","events":[…],"cursor":"c3:…","agents":{…},"liveness":{…}}
{"t":"conv.moved","m":"devbox","key":"claude/old","to":"claude/new"}
```

**Live watch.**
- **When it starts:** after a page with `more:false`, the hub starts a coordinator
  `transcript.watch` **for this connection and conversation**, from that page's cursor. There is no
  gap and no shared cursor.
- **Merging:** watch pages within 250 ms merge into one `conv.events` of at most 64 KiB. They never
  merge across a reset: a page with `reset` goes out alone as a `conv.page` without `re`, and the
  client drops that stream's cache first.
- **Limit:** at most 8 watches per connection; a ninth closes the one opened least recently.
- **Budget:** defaults to 3 turns, with a hard 64 KiB limit on the complete marshalled
  `conv.page`/`conv.events` reply (including `conv.before` results and watch resets).
  The hub passes the measured JSON cost of `t`, `m`, `key`, and optional `re` to the
  coordinator; the coordinator counts events, agents, stream, cursor, start, liveness,
  and reset metadata before accepting each row. Direct coordinator callers reserve
  1 KiB for routing. `conv.text` has the same guarantee at 20 KiB, including escaping.
  Slow mode sends `turns:1`. A requested smaller byte target yields to one row for
  progress; the full frame limit always applies.
- **Agent message facts:** optional `peerChat` maps transcript message IDs to hub records
  with direction, sender and recipient labels, delivery state and reply flags. The hub
  includes only same-machine messages sent from or read in that conversation, and reserves
  up to 4 KiB for the records. It sends excess references in `chat.peerRefs` before the
  associated transcript frame. Match them by `m`, `key`, `forCursor` and optional
  `forRequest`, and save the IDs with the page. Fetch those IDs with `chat.get` and a
  `peer` object containing `m` and `key`. The `chat.page` reply includes the same
  scoped `peerChat` map.
- **Partial turns:** bytes take precedence over prompt boundaries. A page can start
  with assistant text or an orphan tool result. `start` is the first included row's
  byte position and `fromStart` is true only at offset zero; `more` means forward
  catch-up remains. `conv.before` excludes its `before` row and pages toward zero.
  The client prepends these events while retaining its latest live cursor, and
  merges agent maps across pages. Agent maps contain only calls referenced on a page;
  type/description previews are capped at 80/160 characters.
- **Prompt anchor:** a prompt-free tail or reset page includes `previousPrompt` when
  an earlier prompt exists, except in a subagent's own conversation, which nobody writes to. It is the latest prompt ID before `start` in the same
  file snapshot. The client keeps this ID alongside its events and uses the
  newest of the two sources. Earlier pages and watch updates can advance this
  knowledge. A reset or new stream generation discards the old anchor.
- **Oversized rows:** previews are deterministic across paging directions. Rows over
  40 KiB (events plus referenced agents) shorten body previews to 512, 128, then zero
  bytes and replace diff hunks with existing `More` handles. Original bodies
  remain fetchable. If event count or non-body metadata still cannot fit, one
  `row-overflow` notice exposes the complete JSON row through a `More` handle
  ending in `/row`. Byte cursors still consume exactly that row. Oversized diff fetches
  return their JSON as paginated text; smaller diffs retain structured responses.
  The hub retains its final size guard and logs any violation before `too_large`.

**History** (ux §4.3).
- **Query:**
  `{"t":"history.query","id","q"?,"m"?,"live"?,"kind"?,"open"?,"before"?:"<cursor>","limit"?:50}`
  returns `history.page{rows:[{m,key,kind,term,title,label,cwd,firstSeenAt,lastSeenAt,endedAt,live,open}],next}`.
  Pass the opaque `next` cursor unchanged as `before` to get the following page. An empty `next` marks the last page.
  Rows are ordered by `last_seen_at DESC, machine, conv_key`, and those without a key by `term`. `q` is a case-insensitive `LIKE` over
  title, label, cwd and key.
- **`cwd`:** of this computer's and host agents' rows, the home is written `~`, as for agents; other machines' are as
  sighted. `q` finds a folder both ways, but that of a box's agent only as it's shown.
- **`open`:** a row's says that `conv.open` of `m` and `key` would give the conversation now: the machine is linked,
  or the hub reads it itself. `"open":true` in the query asks for only those.
- **What the hub adds** to what it has seen in terminals, with no writes:
  - Host agents' conversations (`m` is `box:host`), from the hub's records, `live` while the agent runs
    and then `term` is its ID. Other boxes' aren't listed. One also seen in a terminal is that one row: the
    terminal's while it runs there, else the host agent's. With boxes off, host agents' conversations aren't listed as this computer's.
  - The agents that the user removed from the list (`agent.remove`), of boxes too and of every harness: `m` and `term` name the
    agent as in `agents.snapshot`, and `lastSeenAt` is its age there. `key` is its conversation's, or `""` if it has none, as
    one that never started. A conversation that has a host agent's row has no second one.
  - This computer's conversations of Claude Code, Codex and Antigravity from their files (`~/.claude/projects`,
    `~/.codex/sessions`, `~/.gemini/antigravity-cli/conversations`), with `local` linked or not. A conversation also seen in a terminal is one row, under that
    sighting's key (of a rewound Codex session's, the one that runs, or was last seen), with what the link says of it;
    one from its file only has `term` empty and isn't `live`. `lastSeenAt` is the later of the sighting and when the
    file was last written, `title` the first thing the user wrote in it, and a file with
    none, or of a subagent, isn't listed. Without the link no row of this computer is
    `live`: nothing says whether its session still runs. Titles and
    folders are kept in memory only. `q` searches those of the latest 500 files that had to be read, and older files
    by key.
- **Summaries:** `{"t":"history.summaries","id","items":[{m,key}]}` (≤ 32 items) returns
  `{items:[{m,key,firstPrompt,prompts,state:"ok"|"missing"|"unreachable"}]}`. These come from the
  coordinators (§5.6) and are never stored on the hub.

### 2.4 Screen snapshots

**Requests.**
- **View:** `{"t":"screen.view","m","term","on":true,"rate":"normal"|"slow"}` starts or updates a
  view, and is answered with a full frame. `on:false` or a disconnect stops it; "Paused" is
  `on:false`.
- **Refresh:** `{"t":"screen.refresh","id","m","term"}` (⟳) forces a read and returns a full frame.

**Polling and rates.**
- **Polling:** the hub runs one coordinator `screen.watch` per viewed agent. It polls every 1000 ms
  if any viewer is `normal`, else every 3000 ms, and stops 5 s after the last viewer leaves.
- **Per viewer:** each viewer gets at most one message per its own interval.

```json
{"t":"screen.frame","m":"devbox","term":"t7","rev":4182,"hash":"…","stable":"…","dialogExact":"…","scrolled":false,
 "asOf":…,"styles":[{},{"fg":2,"b":1},{"fg":"#d7875f","bg":236,"r":1}],"lines":[[["╭─ Bash ",0],["rm",1]],[["…",0]]]}
{"t":"screen.diff","m":"devbox","term":"t7","rev":4183,"base":4182,"hash":"…","stable":"…","dialogExact":"…",
 "scrolled":false,"asOf":…,"styles":[…],"set":[[3,[["❯ 2. Yes",1]]],[4,[["  1. Yes",0]]]]}
```

**Encoding.**
- **Runs:** `[text, styleIndex]`, or `[text, styleIndex, cells]` when the display width differs from
  the rune count.
- **Styles:** each message carries its own `styles` table:

  | Key | Meaning |
  |---|---|
  | `fg`, `bg` | 0–255 for a palette index, `"#rrggbb"` for RGB; absent means the default |
  | `b`, `d`, `i`, `u`, `r`, `s` | bold, dim, italic, underline, reverse, strike |

- **`scrolled`:** the operator has scrolled the pane at the terminal. The frame still shows the live
  screen (§5.4).

**Diffs.**
- **Hub side:** for each viewer the hub keeps the `rev`, `rowHashes` and row count of the last
  message actually written to that viewer. It computes a diff **when the message leaves the outbound
  queue**, against that state. A changed row count produces a full frame.
- **Client side:** the client applies a diff only if its rev equals `base`; otherwise it sends
  `screen.view` again.

**Aim material.** `hash`, `stable` and `dialogExact` are what keys and raw text aim at (§2.5).
`dialogExact` is `""` when no dialog is up.

### 2.5 Sends, aims, refusals, queue state

```json
{"t":"send","id":"9","rid":"01JBX7Q3…","m":"devbox","term":"t7","kind":"text",
 "aim":{…},"payload":{…},"clientAt":1762100000000,"heldMs":0}
```

**`rid`** is `crypto.randomUUID()` or a ULID, made at the tap and stored in the outbox. **Every
retry resends the identical message.** The reply is `send.state` with `re`; later changes arrive as
`send.state` without `re`.

| `kind` | `aim` (ux §2.3) | `payload` | May queue |
|---|---|---|---|
| `text` (composer) | `{"conv":"<key>","lastPrompt":"<eventId>"\|null,"dialog":null\|"dlg_…"}` | `{"text":"…"}` | yes: while `working`, or `blocked` on exactly `aim.dialog` |
| `ask` | `{"dialog":"dlg_…","hash":"<Ask.hash>"}` | `{"option":"2","text":"…"?}` (text only for `needsText`) | no |
| `keys`, dialog up | `{"dialog":"dlg_…","exact":"<dialogExact>"}` | `{"keys":["Down"],"count":3}`. `count` is 1–20; above 1 only for a single arrow key. | no |
| `keys`, no dialog | `{"stable":"<stable>"}` | same | no |
| `raw` (Type mode) | `{"stable":"<stable>"}` | `{"text":"…","submit":true}`: one line; `submit` presses Enter after it | no |
| `interrupt` | `{"conv":"<key>"}`, or `{}` when no session is known | `{"key":"Escape"\|"ctrl+c"}` | no |

Optional Ask `text` has the composer's 16,384-byte UTF-8/control-character limit.
The phone trims leading/trailing whitespace; the hub rejects untrimmed or multiline Ask text
with `bad_request`. The single-line answer field uses Enter to Send. It is
allowed only for a Claude AskUserQuestion `NeedsText` option on a single-choice question or
wizard step. Store it in `sends.text`, never `keys`; wipe it on every final outcome and retain
`text_sha`. Wrapped field contents (`options[].hint`) are shown alongside the label.

**Aim fields.**
- **`lastPrompt`:** the newest prompt ID the client knows for the stream, from
  `user{source:"prompt"}` events or `previousPrompt` in a conversation page.
  `null` means the client has neither.
- **`aim.dialog` on `text`:** the Ask on screen when the user tapped Send.
- **`aim.confirmMoved` on `text`:** set to `true` after the owner taps **Send anyway** on a
  `conversation_moved` refusal. Use a fresh `rid` for the same text and stream, re-aiming at
  `detail.latest` when present. The retry may queue behind an active turn. The live session,
  dialog and input checks still apply.

**Validation.**
- **Characters:** `text` may contain `\n` and `\t`, but no other C0 control, no DEL and no ESC.
  `raw` allows only `\t`. Anything else is `bad_request`, so a payload can't end a bracketed paste
  early.
- **Key names** follow herdr's grammar: `Up`, `Down`, `Left`, `Right`, `Tab`, `shift+tab`, `Enter`,
  `Escape`, `Backspace`, `ctrl+c` and the digits `1`–`9`. Ask keys come from the profile, never from
  the client. A herdr 0.9.5 integration test sends every name.

```json
{"t":"send.state","re":"9","rid":"01JBX7Q3…","m":"devbox","term":"t7","kind":"text","version":88232,
 "state":"queued","queuePos":1,"at":…}
{"t":"send.state","rid":"01JBX7Q3…","version":88240,"state":"done","outcome":"refused","reason":"conversation_moved",
 "detail":{"prompts":2,"from":["Work laptop"],"latest":"20511:0"},"at":…}
```

**States.**
- **`accepted`:** recorded, not routed yet.
- **`queued`:** waiting for the turn to end. `queuePos` is 1-based within the agent, and is re-sent
  whenever it changes.
- **`sending`:** `input.send` is in flight.
- **`done`:** finished, plus an outcome.

Two states exist only on the client: `held` (the outbox) and "no reply" (no `send.state` within
10 s).

**A `refused` outcome means no byte reached the pane.**

| Outcome | Reason | Meaning and `detail` |
|---|---|---|
| `delivered` | — | text: submitted and confirmed (`promptId` when the row was seen). ask: the dialog closed or changed after the key (`next`: the new Ask's id). keys, raw, interrupt: sent (`rev`, `hash`, `stable` and `dialogExact` to aim the next key). |
| `refused` | `dialog_open` | an Ask the user didn't aim at is open: `{dialog}` |
| | `conversation_moved` | prompts after `lastPrompt` that didn't come from this device: `{prompts, from:[device name \| "terminal"], latest}`. The owner can use **Send anyway** to confirm delivery even if more prompts arrive. |
| | `session_changed` | the pane runs another stream now: `{key}` |
| | `agent_gone` | the pane closed |
| | `dialog_changed` | the hash or the episode differs: `{dialog}`, the current Ask |
| | `dialog_gone` | no dialog, or the episode was answered or closed: `{by?, at?}` |
| | `screen_changed` | the stable or exact hash differs, or the input box can't be found: `{rev}` |
| | `input_busy` | the agent's input box holds text typed at the terminal |
| | `status_unknown` | `text` while the status is `unknown`; use `raw` |
| | `no_session` | the aim needs a conversation, and the pane has none |
| | `machine_unreachable` | `{since}` |
| | `queue_full`, `too_large` | §1.4 |
| | `not_supported` | unsupported field kind, missing text for `needsText`, or text for an ordinary option |
| `refused` / `unconfirmed` | `answer_field_busy` | the field no longer holds exactly the desk text shown to the person; never clear it |
| | `answer_not_focused` | the verified walk/focus failed; no paste or committing Enter |
| | `answer_not_cleared` | no clear progress or the 26-round cap was reached |
| | `answer_not_echoed` | the exact typed text was not visible, including the final read before Enter |
| | `answer_not_visible` | unreadable token, grammar-like text (`[ ]`, `[✔]`, option/footer/rule fragments), whitespace/placeholder/checkmark ambiguity, or the conservative 20-row bound; refused before any byte |
| | `answer_not_settled` | no two consecutive matching screen reads within the 1.5 s step budget; no further input |
| `expired` | `held_too_long`, `queued_too_long` | `heldMs` over 30 min (text, raw) or 5 min (ask); queued over 24 h (configurable) |
| `cancelled` | — | `send.cancel` won |
| `mismatch` | — | Ask walk: the pointer missed the row; arrows were sent, Enter was not |
| `unconfirmed` | `not_echoed`, `not_submitted` | text was typed; there is no proof it was submitted (§5.5) |
| `unknown` | `coordinator_lost`, `hub_restart`, `timeout` | typing may have started (§7.2) |
| `failed` | `herdr_error`, `lock_timeout`, `timeout_before_typing` | nothing was typed, for a reason other than the aim |

**Cancel and query.**
- **`send.cancel`:** `{"t":"send.cancel","id","rid"}` turns `accepted` or `queued` into
  `cancelled`; otherwise it returns `err{too_late}`.
- **`send.query`:** `{"t":"send.query","id","rids":[…]}` (≤ 50) returns each current `send.state`,
  or `state:"none"` for an unknown rid.

### 2.6 The send pipeline (`internal/hub/sendq`)

**Lanes.** Each agent `(m, term)` has a lane with:
- an in-memory **lock**;
- a **run FIFO** that executes one operation at a time, in `(accepted_at, id)` order;
- a **queue FIFO** of queued text, which never blocks the run FIFO.

**Interrupts** jump to the front of the run FIFO, but still wait for an operation already in flight,
which is bounded (§5.5).

**Every transition runs under the lane lock** as `UPDATE sends SET … WHERE id=? AND state IN (…)`
and bumps `version`. A zero row count means a race was lost, and the attempt is dropped.

| From | To | By |
|---|---|---|
| — | `accepted` | accept (insert) |
| `accepted` | `queued` | decide |
| `accepted`, `queued` | `sending` | decide, release |
| `sending` | `queued` | `busy` reply (nothing typed) |
| `accepted`, `queued` | `done` (refused, expired, cancelled) | decide, cancel, expiry job, agent gone |
| `sending` | `done` | coordinator reply, channel loss, timeout, restart |
| `done/unknown` | `done/<other>` | a late `input.send` reply, or `input.verify` found (§7.2); at most once |

**The steps.**
1. **Validate** shape, characters, key names and sizes. Compute
   `req_sha = sha256(canonical JSON {m, term, kind, aim, payload})` with sorted keys and no spaces.
2. **Insert or look up** `(device_id, rid)` in one `BEGIN IMMEDIATE`:
   - **same `req_sha`:** return the stored state; nothing reruns;
   - **different `req_sha`:** `err{rid_conflict}`;
   - **new rid:** apply the §1.4 limits and the `heldMs` expiry. A `keys` send with `heldMs > 0` is
     `refused/screen_changed`, because keys are never held (ux §5.4). Otherwise insert `accepted`.
3. **Decide** at the head of the run FIFO, from the hub's agent state. The first match wins:

   | Situation | Result |
   |---|---|
   | machine not `up` | `refused/machine_unreachable` |
   | agent absent | `refused/agent_gone` |
   | `text` and no `agent.conv`, or `interrupt` with `aim.conv` and no `agent.conv` | `refused/no_session` |
   | `text` or `interrupt` with `aim.conv` ≠ `agent.conv.key` | `refused/session_changed` |
   | `interrupt` | execute |
   | `text` while `working`, **or while the queue FIFO is non-empty** (keeps the order) | `queued`: `queued_completion = completionSeq`, appended to the queue FIFO |
   | `text`, `blocked`, `aim.dialog == ask.id` | `queued`, as above |
   | `text`, `blocked`, any other aim | `refused/dialog_open` |
   | `text`, `unknown` | `refused/status_unknown` |
   | `keys{stable}` or `raw` while `blocked` | `refused/dialog_open` |
   | `ask` or `keys{dialog}` with `aim.dialog` ≠ the current `ask.id` | `refused/dialog_changed` if an Ask is open, else `refused/dialog_gone{by}` |
   | `ask` whose `asks` row has `spent_by` | `refused/dialog_gone{by}` |
   | otherwise | execute |

4. **Execute.**
   1. Move the row to `sending` and **commit before calling the coordinator**.
   2. Call `input.send` (§5.5) with a 30 s deadline.
   3. A `busy` reply returns a `text` send to the **front** of the queue FIFO, with
      `queued_completion` taken from the reply.
   4. Any other reply writes `done`, the outcome and `text=NULL`.
   5. For an `ask`, any outcome reached after the first byte (`delivered`, `unconfirmed`,
      `unknown`) also sets `asks.spent_by`, in the same transaction. A spent dialog id is never
      used again (ux §6.1).
   6. If the hub's deadline passes, it writes `unknown/timeout` and **keeps the lane held** until
      the reply arrives or the channel drops. A late reply replaces `unknown`.
5. **Release** (§5.7). The head of the queue FIFO moves to the run FIFO when **all** of these hold:
   - `status ∈ {idle, done}`;
   - the lane isn't `awaitWorking`;
   - either `completionSeq > head.queued_completion`, or a **2 s timer** has seen idle or done held
     continuously. The timer covers interrupts, which may not bump `completion_seq`.

   **`awaitWorking`** is set when a `text` send is delivered. It clears when `working` is observed,
   or 10 s after delivery without it (a slash command that starts no turn). So each queued message
   waits for the turn its predecessor started to end (ux §5.2). After a refusal, the next head is
   tried at once.
6. **Allow list for `conversation_moved`.**
   - **Receipts:** up to 32 retained `text` receipts in the same `(m, conv)` with
     `prompt_id` after the requested anchor. Each carries the ID, SHA, and whether
     it belongs to the requesting device. A matching receipt resolves that prompt
     before any hash fallback applies. Only an own receipt allows it.
   - **Fallback:** separately, up to 32 of this device's most recent `text` sends in
     the same conversation with outcome `delivered`, `unconfirmed`, or `unknown` and
     no prompt ID, accepted within 24 h. Their captured anchors must be at or
     after the requested anchor, with `null` ordered before any prompt. The hub
     excludes sends whose verification says `not_found`. Each SHA can match one
     otherwise unclaimed prompt strictly after that send's captured anchor.
   - **Attribution:** `detail.from` prefers the offending prompt's receipt when
     available, then uses receiptless send hashes. An unmatched prompt is attributed
     to `"terminal"`.

**Presence.** `{"t":"presence","m"?,"term"?,"view"?,"visible":bool,"active":bool}`. `m` and `term`
are omitted when no conversation is on screen. `active` means a tap, scroll or key in the last
2 min.
- **When the client sends it:** on a route change, on `visibilitychange`, when `active` flips, and
  every 10 s while visible.
- **Hub side:** kept per connection, in memory. It is dropped on disconnect, or after 25 s without a
  `presence` or `ping`.

**Errors.**

| Code | Meaning |
|---|---|
| `bad_request`, `rid_conflict`, `too_late`, `not_found`, `too_large`, `internal` | as named |
| `machine_unreachable`, `coordinator` | the latter carries `detail.code` |
| `rate_limited` | over 10 sends per second or 30 per 10 s per device; over 20 `conv.*` per second |

### 2.6.1 Verification and explicit resend

An unknown text send carries `verification: "pending" | "not_found" | "exhausted" |
"failed"` in `send.state`, with the same status in its metadata-only `detail`.
An older unknown row without this metadata is pending. This field survives omission
of a large `detail` or optional m/term routing fields to fit the outbound budget. Unknown never means no bytes typed.

After reconnect the hub verifies asynchronously, leaving agent updates live. On the
coordinator's protocol error `in_progress`, it waits 0.5, 1, 2, 4, 4 and 4 seconds
before retrying (15.5 s total, plus RPC time; 25 s overall bound). It never resends
input. A successful `found:true` marks the original delivered; `found:false` keeps
unknown with `verification:"not_found"`. Exhaustion or RPC failure remains gated.

`send.verify{id,rid}` explicitly checks an own-device unknown text send again and
returns its `send.state`; committed results follow in the usual sends stream.
Repeated checks share an active probe. Disconnecting a phone does not cancel it.

The hub rejects a matching normalized text SHA under a fresh rid, including raw
Type and other devices, while verification is pending or unresolved. Errors are
`verification_pending` or `verification_required`; an already accepted duplicate is
refused with the same reason at execution. Original-rid retries remain idempotent.
After a completed negative check, the owner may explicitly confirm Send again and
submit a fresh request/aim with `resendOf:<original rid>`. The hub validates the
reference and content; a stale reference cannot resend an already delivered row.
The SHA allow list in §2.6 is unchanged. Another device's completed negative check
can permit fresh input; it never supplies an allow-list entry for that device.

The web app disables Send again until eligible and require confirmation; Check
screen and Check delivery remain available. Unconfirmed/not_submitted is shown as
typed without confirmation, not as “not sent”. Occupied composers/fields retain
`input_busy` and point to Screen/Keys; unsupported fields retain `not_supported`.
Fallback dialogs retain their exact aims. Every Ask option, including `approve_always`,
selects first and requires Send to confirm.

### 2.7 Settings, devices, push subscriptions

| Client → hub | Reply |
|---|---|
| `rules.get`, `rules.set{rules:{needsYou?,finished?,errors?,unreachable?,showText?,snoozeUntil?}}` | `rules{…}` |
| `push.subscribe{endpoint,keys:{p256dh,auth},replaces?}` | `ok`. Upserts by endpoint for this device, drops `replaces` if it is this device's, and resets `fail_count`. |
| `push.unsubscribe{endpoint}`, `push.test` | `ok` |
| `devices.list` | `devices[{id,name,createdAt,lastSeenAt,current}]`, revoked devices omitted |
| `devices.revoke{device}` | `ok`, then revocation (§3.2). Revoking yourself is Unpair. |

### 2.8 Bandwidth budgets

Uncompressed JSON; deflate typically divides these by 3 to 5.

| Message | Budget | Rate |
|---|---|---|
| `welcome` | ≤ 3 KiB | per connect |
| `agents.snapshot` | ≤ 250 B per agent + ≤ 3 KiB per Ask; cap 128 KiB | connect, epoch change |
| `agents.delta` | ≤ 400 B, or ≤ 3.5 KiB with an Ask | ≤ 1/s per agent, except status and Ask |
| `conv.page`, `conv.events` | ≤ 64 KiB | on request / coalesced over 250 ms |
| `conv.text` | ≤ 20 KiB | on request |
| `screen.frame` | ≤ 48 KiB (typically 8–20 KiB at 120×40) | view, ⟳, key ack, resize |
| `screen.diff` | changed rows, typically < 1 KiB | ≤ 1/s normal, ≤ 1 per 3 s slow, never hidden |
| `send.state` | ≤ 300 B | per change |
| `presence` | ≤ 120 B | every 10 s while visible, plus changes |
| `ping`, `pong` | ≤ 60 B | every 20 s |
| Push payload | ≤ 3,800 B plaintext | §4.2 |

The load budgets add 20% to measurements from fixed fixtures, except the cold shell's, which adds
10%. WebSocket measurements use uncompressed JSON and the actual server data frames after
permessage-deflate, including frame headers. The cold shell measures each first-paint resource body
once, including the registered worker. The hub negotiates precompressed gzip and Brotli assets from
the production build. The cold-shell cap applies to the served gzip bodies. The test also checks
identity responses against the original files. Production startup does not fetch the mock JSON
fixtures. The shell's self-hosted Inter font files are already compressed WOFF2. They are checked as
served unchanged with `font/woff2` and counted against their own cap rather than the gzip one, since
a one-time download matters less than live traffic (owner).
The gzip cap is wide: the initial load's size doesn't matter much (owner, 2026-12-25), so it only has
to catch a big library added by accident.

| Load | Raw bytes | Compressed bytes | Cap bytes | Gate test |
|---|---:|---:|---:|---|
| Cold Lit shell | — | 146,076 gzip | 300,000 gzip | `TestColdAppLoadBudget` |
| Cold Lit shell fonts (Inter 4.1, two variable WOFF2 files) | 740,216 | already compressed | 762,423 | `TestColdAppLoadBudget` |
| Agent list, 50 agents across three machines | 32,311 | 5,557 | 6,668 | `TestAgentListLoadBudget` |
| Opening a long transcript with 50 chat messages, including hydration | 98,905 | 6,789 | 8,146 | `TestOpenAgentLoadBudget` |
| First Chat page of 500 messages with attachments | 30,583 | 3,717 | 4,460 | `TestChatHistoryLoadBudget` |
| Same-epoch resume after an hour, 50 agent changes and 200 finished sends | 71,695 | 17,391 | 20,869 | `TestReconnectLoadBudget` |

### 2.9 Boxes

Create, start, stop and delete a box. Start an agent, prompt it, Interrupt, Stop and Resume. Discarding unreadable output waits until after the first trial.
Types: `web/shared/protocol.ts`. One status per box: `web/shared/box-status.ts`. The mock: `web/shared/mock-box-hub.ts`. What the hub records and recovers:
[Boxes in the hub](box-hub.md).

**Versions.** `welcome.boxes` lists the harnesses known to the hub, and what noclip can do with their agents: where
they start (`places`, left out where none can), whether a start names a model (`models`), whether a live agent's can
be changed from its next turn on (`modelNextTurn`, "Models" below), whether a start that names none has that of the
harness's settings (`asSet`), whether a message goes in during a turn (`midTurn`), which words are commands
(`commands`, of which `bare` take no words and `alone` have a turn of their own), which only the harness's own terminal has
(`terminalOnly`), how a session goes on in a terminal (`terminal`), whether its agents can run programs from the
folder without a question, which New agent says for the host (`folderPrograms`), and whether an older conversation can
go on here (`continues`). The app follows this and never the harness's name: what isn't there isn't offered. Of a harness
whose agents the hub can't start only the name is there. A hub from before `places`, as after going back a version, sends
none of these: the app then takes a harness whose agents it can start to start wherever a box lists it, with a model
to name and messages during a turn. With such a hub there is no "Continue in a terminal…", and no word is a command
until the hub lists the agent's: the app has no harness's program or words of its own. A harness that was picked on
New agent and that the hub doesn't offer, or doesn't list at all, stays picked, and nothing starts in its place.
`agents` is for an app from before `places`, which offers what has it as it offers Claude Code: in every place whose
list has the harness, ticked in New box, and with Claude Code started where the picked one isn't there. So it is `true`
for Claude Code alone, and an app that knows `places` doesn't read it beside them. A tab can stay open with such an app
long after the hub has a later one.
New box offers only harnesses with `box` in `places`.
For a new key the hub refuses any other listed harness (`box_failed`, `setup`) before reading login files or saving a box.
An existing key still finds its box with its original choices.
Without `welcome.boxes` the app offers nothing about boxes. Boxes came with `proto` 3; an older app gets 4426 and updates. A newer
app meeting a rolled-back hub gets 4426 and fetches that hub's shell. A hub without these messages answers them with
`bad_request`. With `welcome.boxes.off`, the hub's sentence on why, boxes are off: the app says that, never that there are none, offers no box action, and every request is `box_unavailable`.

**The host.** With `host_agents = true` in `noclip.toml`, agents can also run on the host itself, outside every box:
as the user, in the user's real home, with what that reaches. The host is one entry in `boxes`, `box: "host"` with
`kind: "host"`; `kind` is absent on boxes. It takes the requests below by that ID. The hub starts its unit when the hub
starts, and for an `agent.start` that finds it stopped. A host agent's Claude Code may ask for up to 7 days for a command (2 hours in a box). A Stop of it ends what is in the unit: after a crash of its box
program agents can work on until systemd ends them, and what they started through `systemd-run --user` goes on. Without
the setting the host isn't listed, its requests are `not_found`, and a unit already running is left to run.
With the host on, `welcome.boxes.off` isn't sent. While boxes are off, `agent.start` for a box is `box_unavailable`
(`failed`), and `box.start` and `box.stop` are `box_failed` (`setup`); `msg` says why. So it does of an `agent.start`
or `agent.resume` on the host that the hub's host refused to start it for.

**Rules.**
- **Keys.** The app saves `key` (1–64 of `a-zA-Z0-9_-`) before it sends; it belongs to the paired device. The same key
  and choices return the same box or agent, a failed one included. Different choices get `rid_conflict`. In a box,
  `agent.start` and `agent.resume` share one scope of keys and `agent.stop` has its own. A repeat is answered from what
  was saved, before the current run is looked at. `scan_failed`, `scan_incomplete`, `session_held` and `mode_unknown` save nothing, so
  the same key may be sent again.
- **The stream is the truth.** `ok` and `err` aren't replayed after a reconnect; snapshots and deltas show the state.
  With no reply, the app may resend any request that has a `key` or `rid`, and `agent.discard`, unchanged, but not an
  Interrupt. It never
  resends `box.start` or `box.stop` by itself: they act on the box as it is when they arrive.
- **Unknown is said.** `outcome_unknown`, a `..._unconfirmed` reason and an unknown loss are neither success nor
  failure.
- **Hub's words only.** The hub chooses box statuses, driver states, reasons, IDs and `turn`; no text from a box's
  output goes into them. A loss amount rests on the box's report and is for display only. The exception is
  `driver.error`, on a `failed` driver: the harness's last lines on stderr as plain text, at most 512 B and never cut
  within a character, shown as text and deciding nothing. It's left out if nothing was printed. Where the harness's adapter
  knows the reason, `driver.error` is a sentence of the hub's, and `driver.original` has those lines.
- **`line2` is from the box's output,** as `driver.error` is: it is for display only, cleaned, and decides nothing.
  While the agent works or is blocked it is the tool it last began to use in this turn ("Edit docs/start.md", with the path under the agent's
  folder, or the command; `src: "step"`), else the first line of what it has written in this turn (`src: "reply"`), else
  nothing. Otherwise it is the first line of what it last wrote. At most 120 characters and 200 encoded bytes. What a
  Codex or Antigravity agent wrote is told once its turn ends. A new line alone doesn't send the agent: every 5 s one
  `agents.delta` has `lines: [{m, term, line2}]` with those that changed. It isn't saved. A new hub reads it again from
  the end of each session's file, in the background: a host agent's at once, a box's once the box is open. It comes
  with the whole agent, once, and with `since`.
- **Logins.** `noLogin` lists the home-relative login files that weren't there to copy, only in the reply of the call
  that prepared the home. Its absence says nothing, and no message says an agent is logged in.

**After a hub restart** the epoch is new, so a reconnecting client gets a snapshot, not deltas. Send versions carry on,
so `resume.sends.since` and `resume.boxSends.since` still work. Boxes and agents are listed again, running
boxes as recovering until the hub has caught up, and held prompts stay held. A creation that was under way is listed
`incomplete`, and one that was starting or stopping `start_unconfirmed` or `stop_unconfirmed` until the hub checks it.

**Box status.** A delta carries each changed box whole, in `boxUpsert`. A start or stop that isn't `ok` is
`box_unavailable`, `outcome_unknown`, or `box_failed{box,reason}`. The hub's code behind these: `Manager.Create` and
`SetRunning` in `internal/hub/boxes/router.go`.

| Status | `phase` · `router` · `reason` | `box.start` | `box.stop` |
|---|---|---|---|
| preparing | creating | `box_unavailable` | `box_unavailable` |
| incomplete | creating · · incomplete | `box_unavailable` | `box_unavailable` |
| pending installation | stopped · · pending_install | installs and starts, or `pending_install` again | `ok` or `check_failed`; stops a unit that runs under it, else `unit_active` |
| stopped | stopped | starts, or fails with a reason below | `ok` or `check_failed`; stops a unit that runs under it, else `unit_active` |
| failed | stopped · · start_failed or exited | as stopped | as stopped |
| failed | stopped · · unit_active | `unit_active` while that process runs | stops it: `ok`, else `unit_active` |
| starting | starting (start_unconfirmed, check_failed, settings_changed) | waits for that start, or checks it again | cancels it, stops |
| running | running (check_failed, settings_changed, stop_unconfirmed) | checks the box again: `ok`, `check_failed`, `settings_changed` or `incompatible` | stops |
| recovering | running · recovering (stalled, check_failed, settings_changed, stop_unconfirmed) | as running | stops |
| restart | running · restart, or starting · · incompatible | `incompatible` | stops |
| stopping | stopping (stop_unconfirmed) | finishes the stop, then starts; `stop_unconfirmed` while the old run is there | tries again |
| deleting | deleting | `box_unavailable` | `box_unavailable` |

Any start or stop can also fail `setup`, and a stop can end `outcome_unknown`.

- **Taking work.** `router` says whether the box takes work; `reason` says what the last attempt found. A failed check of
  a running box leaves `router` as it was, so a box can read `check_failed` or `settings_changed` and still take work. A
  check that finds a running box's process gone ends its runs, and the same `box.start` may start it again.
- **Order.** Requests for one box run one at a time. A Stop cancels every start that is waiting or running, and a later
  start waits for it and checks again. `cancelled` says that a Stop overtook the start, not that the box is stopped.
  A start or stop goes on when the connection that asked for it drops.
- **Saved settings.** A box that isn't running takes the hub's new program and protected paths when it next starts. A
  running or starting box whose mounts now overlap a protected path is refused `settings_changed` until it is stopped; a
  changed list alone doesn't count. If the mounts can't be read, the check failed (`check_failed`). If the hub's
  own folders moved, every start of the box fails `setup`; a stop needs only the runtime folder.
- **A Stop that can't be recorded,** as on a full disk, still stops the box. The reply is `check_failed` while the record
  says running.
- **Boxes off.** The app can't stop a box then; the hub's log names the units still running and how to stop them.

| Reason | Meaning | What the user can do |
|---|---|---|
| `setup` | The hub can't set up or manage boxes on its host. A creation finds a folder it can't use, or a login file it can't copy (`detail.file`), before it saves a box. When the host refused something, `msg` says what. | Fix the host, then retry. |
| `incomplete` | Creation stopped part way. `detail.file` names the login file it failed on, when known. | Create another box, with a new key. |
| `pending_install` | Created, not installed. | Start, or repeat the creation. |
| `start_failed` | The box was launched and didn't come up. `Box.why` says why, where noclip's own launcher failed. | Start again. |
| `cancelled` (reply only) | A Stop overtook this start. | See the box's status. |
| `exited` | The box is confirmed gone without a Stop, as after the computer restarts. | Start again, or Stop to dismiss it. |
| `check_failed` | The hub couldn't check the box. It isn't known to have exited, or to be stopped. | Try again. |
| `start_unconfirmed`, `stop_unconfirmed` | Can't tell whether it started or stopped. | Repeat, or Stop. |
| `unit_active` | An unexpected box process is running; noclip can't tell its origin. A Start leaves it alone. | Stop. |
| `settings_changed` | The box, still up, mounts a path the hub now protects. | Stop, then Start. |
| `incompatible` | The box speaks a protocol the hub doesn't. | Stop, then Start. |
| `stalled` | An agent's output can't be read. | Stop the box, start it, then send a message. |
| `recovery_failed` | The hub can't reopen the box. | Stop the box, start it, then send a message. |
| `closed` | The hub won't serve this box, as when it can't read the box's record. Every request for it is refused but `box.stop`, which says `ok` once its unit is gone and changes no record: the box stays `closed`, and is never retired or deleted. Other boxes aren't affected. | Stop still works and ends its processes. The hub's log says why. |

`Box.agent` names the agent that `stalled` or `recovery_failed` is about.

`Box.why`, only with `start_failed`, is the launcher's own error as one plain line of at most 512 bytes, with the home as
`~`. It is absent where the launcher went as far as it goes: what bubblewrap, pasta or the box's processes print is only
in the unit's journal.

`exited` is saved: a stopped box reads it until it starts again or the user stops it. A Stop that the hub's end cut off
counts as the user's Stop. `start_failed`, `check_failed`, `unit_active` and `settings_changed` are the hub's memory of
the last attempt. A hub restart forgets them, and the next start or stop finds what is wrong again. `check_failed` never
replaces `incomplete` or `pending_install`.

**Warnings** (`boxWarnings` in `box-status.ts`). New box names the logins copied in and warns that this may log out
agents on Host, and in other boxes where there are any. It says a box can't be deleted yet unless the hub offers
deletion.
Before stopping a box the app warns that unfinished work may be lost and files stay. Where no agent can have
unfinished work, it says only that files stay.

**Copying logins again.** Where `welcome.boxes.copyLogin` is true, the app may send
`box.copyLogin{box, harnesses}`, only on the user's own tap: the logins of those harnesses go from the hub's account into
that running box, replacing its own, and never the other way. The answer is `ok` with `logins`, a result for each:
`copied`; `none`, the hub's account has no login; `failed`, the box still has what it had; `unknown`, the login was sent
and no end of it heard; `restart`, the box's program is from before this and needs one restart. A box that isn't running
is refused `box_unavailable`. Nothing is tried again by itself. A box lists `loginCopied`, the hub time of each
harness's last copy, and a harness report has `rereadsLogin` where a running agent reads the new file from its next
message on. The hub runs the copy attached ([boxes.md](boxes.md)): the login is the command's input, and no login bytes
are in the hub's records, logs or replies. What a box answers is its own word about itself.

**Bind mounts** ([boxes.md](boxes.md#bind-mounts)). Where `welcome.boxes.bindMounts` is true, the app may send
`box.bindMounts.add{box?, path, write?}` and `box.bindMounts.remove{box, path}`. `path` is in full or with the home as
`~`; `write` left out is read-only. `add` follows links and answers `ok{path, keys?}`: the folder as listed, and the
known places of login keys that it is, holds or lies in. Adding a folder that is listed sets its `write`. Without `box`
it only checks and saves nothing. `remove` answers `ok`, also if the folder isn't listed. A refused folder is
`bad_request` with `detail{reason: "folder", why, folder, what?}`, `why` as in the folder picker below or `too_long`
(over 256 bytes), `too_many` (32), `holds` (`what`: `noclip`, `box`, `system`, `keys`) or `nested` (`what`: the listed
folder that it lies in or holds). `box.create` takes `bindMounts: [{path, write?}]`: if one is refused, no box is
made and `detail.folder` is that `path` as sent. The same folder twice is refused (`why: "twice"`). Each box in the list that can have bind mounts has `bindMounts`, `[]` with none:
`{path, at, write?, state?, why?, keys?}`. `at` is the folder in the box (`/host/home/…`), as `agent.start` takes it and an
agent's `cwd` has it. No `state` is as listed; a running box also has `next` (from its next start),
`removed` (until then), `out` (left out of this start, `why`: `gone`, `link`, `no_access`, `protected`, `failed`) and
`unknown` (the hub can't tell).

**New agent.** While the selected box takes agents, New agent names it by its label and says
“It has its own files and can use the internet.” The description follows [Security promises](../decisions.md#security-promises).
The box has its own files (`ownFolderList` and `ownFolders` in `internal/box/launch/launch.go` bind its own
home and journals). Agents in that box share them. The network rules allow public internet traffic (`internal/box/netrules/netrules.go`,
`Ruleset`). At box startup `internal/box/launch/network.go` takes the host interface prefixes from `HostPrefixes` and
loads the rules blocking those addresses and directly connected networks before running the box. This is a snapshot.
It doesn't cover public addresses added later or public networks reached through a router. Port 53 DNS uses the host's
resolver, so private names may be visible.

**Requests.** Every one can also get `not_found` or `bad_request`. `detail.reason` of `box_unavailable` is the status
`boxStatus` shows for the box, and of `agent_state` the driver's state.

| Request | Success | Refusals | Repeated | After a reconnect |
|---|---|---|---|---|
| `box.create{key,label,harnesses}`; `label` as under Budgets | `ok{box,noLogin?}` once set up | `rid_conflict`; `box_failed`: setup (no `box`: nothing to show), incomplete or pending_install | The box as it is, without `noLogin`. incomplete stays so (logins are never copied again; a new box needs a new key). pending_install tries installing again. | The box is listed; resending tells which is yours. |
| `box.start{box}` | `ok` once running | `box_unavailable`, `box_failed{box,reason}`, `outcome_unknown` | Acts on the current state. | starting, then running or failed |
| `box.stop{box}` | `ok` once confirmed stopped | `box_unavailable`, `box_failed{reason: setup, check_failed or unit_active}`, `outcome_unknown` | `ok` if stopped. | stopping, then stopped |
| `agent.start{key,box,harness,folder?,mode?,model?,effort?,name?,message?,session?,acceptIncompleteScan?}` | `ok{box,agent,run}` once saved, before the harness is ready | `box_unavailable` (also while recovering), `not_supported`, `rid_conflict`, `outcome_unknown`; with `session` also `session_taken`, `agent_state` (`session_move`), `session_held`, `scan_failed`, `scan_incomplete` | The same agent, even a failed one; a new try needs a new key. | driver starting, initializing, then live, failed or unconfirmed |
| `agent.stop{key,box,run}` | `ok` once saved; not proof of exit | `box_unavailable`, `agent_state` (`run_changed` when `run` isn't the current one) | Same key: `ok`. A new key once it's stopping: `agent_state`. | stopping, then stopped, stopping with a `loss`, or unconfirmed (exit_unknown) |
| `agent.endLeft{box,commands}`, `box` as `{box,agent}`; `commands` as in the agent's `left`, at most 64 | `ok` once signalled, or gone already | `not_found`, `bad_request`, `box_unavailable`, `outcome_unknown` | Ends nothing else: a command is named by run, PID and start. | the record's `left` |
| `agent.resume{key,box,run,acceptIncompleteScan?}`, `run` from `driver.run` | `ok{run}` once saved, the new run | `box_unavailable`, `agent_state` (`run_changed` when `run` isn't the latest; else not offered, or `session_move`), `not_supported` (a harness that this hub can't start), `session_held`, `scan_failed`, `scan_incomplete`, `mode_unknown`, `rid_conflict`; `bad_request` for its folder, as for `agent.start` | The same attempt. | driver starting; `outcome` stays until it is live |
| `agent.models{box}` | `ok{models,value?,effort?}` | `box_unavailable`, `agent_state` (the driver's state, or its `reason`), `not_supported`, `outcome_unknown` (no answer in 5 s) | Asks again. | the record's `model` and `effort` |
| `agent.commands{box}` | `ok{commands}`, empty until the harness has said any | `box_unavailable` (only while boxes are off) | Reads again. | none |
| `agent.configure{key,box,run,model?,effort?}`, at least one of the two | `ok{value?,effort?}`: what holds then, or with `modelNextTurn` from the next turn on | `box_unavailable`, `agent_state` (as `agent.models`, or `run_changed`), `not_supported` (not in the list), `harness_refused` with the harness's sentence in `msg`, `rid_conflict`, `outcome_unknown` (no answer in 5 s) | Changes nothing again, and says what holds now. After `outcome_unknown` a new key is harmless. With `modelNextTurn` the key isn't remembered: it picks the same again, also over a later pick. | the record's `model` and `effort` |
| `agent.rename{box,name}`, `box` as `{box,agent}`; `name` as at `agent.start`, or `""` | `ok` once saved | `not_found`, `bad_request` (no `name`, or one that can't be a name), `box_unavailable` | Changes nothing again. It has no `key`. | the record's `name` and `renamed` |
| `agent.remove{box,run,removed}`, `run` from `driver.run`, `removed` true or false | `ok` once saved | `not_found`, `bad_request`, `not_supported`, `box_unavailable` (only while boxes are off), `agent_state` (`run_changed` when `run` isn't the latest; else the state of a driver that hasn't ended) | Changes nothing again. It has no `key`. | the record's `removed` |
| `agent.discard{box,loss}`, after the trial | `ok` once recorded | `not_supported` in the trial; later `agent_state`, `loss_changed` | `ok` if that loss was discarded. | `driver.loss` is gone |

- **Stopping a box** ends every process in it and keeps its home. A turn without a result becomes `outcome: "unknown"`,
  and Resume is offered. Stopping one agent does the same to that agent, and works while its box is recovering.
- **agent.stop** is the hub's Stop, not its drain: it saves that the agent's input is to be closed, and bars every later
  write. `ok` means saved and promises no more. The hub also sends one Interrupt if it can at that moment: the agent
  ready and unfaulted, no write waiting for its outcome, the box not recovering, and the harness able to take it.
  Otherwise it only closes. A close that failed or timed out stays owed, and is sent once the hub reaches the same process
  again (`internal/hub/boxes/controls.go`). Work already written may still run. A closed input doesn't end the
  process at once: neither `stopping` nor `unconfirmed` proves it exited, `stopped` does. An agent still there 10 s after
  the hub saw the Stop gets `SIGTERM` to its process group, and 10 s later `SIGKILL`
  (`internal/hub/boxes/agentstop.go`), so a Stop also ends one that hangs, and cuts off a turn that takes longer. A
  hub restart or a box opened again counts the time anew. A process outside the group goes on until its box or the host's unit
  stops: Claude Code starts some commands in groups of their own, and after `SIGKILL` nothing ends those, which on the
  host run on the user's machine. One that holds the agent's output, as after an agent that ended by itself,
  doesn't keep it from `stopped`: 10 s after the process is gone, what has come is read and the box closes its end
  (`internal/hub/boxes/live.go`). The command goes on, but writing there now gets it a broken pipe. While the box has
  no room for more output, which its agents share, the hub can't tell how far the agent's own goes: 30 s after the
  process is gone it stops waiting to learn that: it reads what the box holds by then, stays `stopping` until it has,
  and says `output_lost`, as more may have been still to come. A hub restart or a box opened again counts both times
  anew. Interrupt instead ends one turn and leaves the session running.
- **agent.start.** The hub looks up the key first: a repeat is answered with the agent saved under it. Only a new key
  gets an agent ID, which the hub picks. It begins with the time of creation, so IDs sort oldest first, and that is the
  order of a box's agents, new ones last. The user chooses harness, folder, mode and model
  (`docs/decisions.md`). Each harness in `welcome.boxes` whose agents the hub can start lists its `modes`, the default
  first. Only modes that don't ask are listed, as the app can't answer approvals yet: for Claude Code
  `["bypassPermissions"]`. An omitted folder means the home. Resume keeps all choices.
- **The model and effort of a new agent** come from `Box.modelsOf`, which has a list for each harness, by its `kind`.
  That of Claude Code is the same as `agent.models` gives: what it told last, to the box's agent that started latest, or
  if none was told, to the latest of all. That of another harness is what it told last in this box. A list that names
  none doesn't count. Without a list there is nothing to choose, and the harness isn't in the field. It is told with the
  box, so the page has it at once, and the box targets below leave it out. `Box.models` is Claude Code's list again, for
  a page from before `modelsOf`; a hub from before it tells only that one, and the app reads it. With each list at its
  32 KiB a box with both harnesses would tell 96 KiB of them, more than the 65,536 B below and less than the 128 KiB
  that close the socket. Real lists have a few KiB. A choice that isn't in it is `not_supported`; an effort without a
  model has to be one of `default`'s. What is left out isn't said to Claude Code, which then does what the user's own
  settings say. `default` is said: it's the harness's choice, and may be another model than the settings have (tried
  with 2.1.358). A model with a `defaultEffort` goes with that effort where the start names none: the hub says it to the
  harness, and the app shows it as the one in use. The choices are saved in `agent_choices`, as those of
  `agent.configure`, with the request 0.
- **Answers to agent.start.** An `err` other than `outcome_unknown` means that this request saved no agent, except while
  boxes are off: the hub looks nothing up then, so the app keeps the key. After `rid_conflict` the key belongs to an
  agent with other choices. `outcome_unknown` means the hub couldn't look the key up, so an agent may be saved: the app
  sends the same request again, never a new key. `ok` comes when the start has been sent, and in a box that doesn't
  answer only after 10 s, though the agent is saved at once: the app mustn't call a start failed before that.
  Refused whatever the box's state:
  - `folder`: any folder the box can use, as the box sees it: absolute, or relative to its home (`~` and `~/…` too).
    Within its budget, with no control character and no empty, `.`
    or `..` part, else `bad_request`. A path outside what the box mounts is `bad_request` with `detail.reason: "folder"`.
    Under `/host` that is any folder but the bind mounts that the running box has and the folders in them, also one that a
    link leads out of them. The hub asks the box whether the folder is there. If it isn't, nothing is saved, and `detail`
    is as on the host: `why` is `missing`, `not_folder` or `no_access`, and `folder` has the box's home as `~`. If the box
    doesn't answer within 3 s, the start goes on, and fails if the folder isn't there.
    `work`, which the app offers in a box that has run nothing, is made in the box's home if nothing has that name.
    Whatever the box put there is left as it is.
  - `folder` on the host: any existing folder the user can enter, `~` and `~/…` included, but none in a box's home or
    journals: there the box writes what a host agent would trust, hooks included. Links are followed first, and the
    agent starts in the folder they lead to. A refused folder is `bad_request` with
    `detail: {reason: "folder", why: "missing" | "not_folder" | "no_access" | "box_home", folder, from?, box?, boxFolder?}`.
    `folder` is the folder after its links, with the home as `~`; `from` is what was asked, when a link led elsewhere;
    `box` is the box whose home or journals hold it, and `boxFolder` the same folder as that box sees it (`~/src/web`),
    both only with `box_home`, and `boxFolder` not for a journal folder.
  - `model` and `effort`: within their budget, no control character, not starting `-`, else `bad_request`.
  - `name`: a label for the new agent. Within its budget, with something visible in it, and with no control,
    invisible, direction or line-breaking character, else `bad_request`. Zero-width joiners and variation selectors may
    follow something visible, as emoji and some scripts need them. The app cleans the words it takes from a message.
    Leave it out for none. It is part of the request: the same key with another name is `rid_conflict`.
  - `mode`, `model` or `effort`: one that isn't listed is `not_supported`. That includes the mode `default`, which Claude
    Code uses for one that asks.
- **A first message:** `message: {rid, text}`, with `rid` as for `box.send`. The hub saves it in the step that saves
  the start, as a held message of the new run, so it waits, goes in and has its states as a `box.send` of that `rid`,
  and a repeat posted as one is the same message. A bad `rid`, or a `text` that is empty, over
  `welcome.limits.textBytes` or has a control character other than newline and tab, is `bad_request`. A repeat of the
  `key` gives the same agent only with the same `rid` and `text`: another of either, or a `message` added or left out,
  is `rid_conflict`, so the app never waits for a `rid` the hub doesn't have. A `rid` the device has used for another
  message is `rid_conflict` too, and saves nothing. If the start fails, the message is `done`, refused · not_written,
  saved in the step that records the failure.
- **Going on with a conversation** that noclip didn't start: `agent.start` with `session`, a History row's `key`. The
  hub takes the file, the session's ID and the folder it ran in from its own look at this computer's conversations,
  never from the app, and the new agent resumes that session as it is. `box` is `host`, and `harness` `claude`: a
  Codex conversation, or any box, is `not_supported`, as a box has no conversation that noclip didn't start. With
  `folder` or `message` it is `bad_request`; the app sends its message once the agent is there. Without a `name`
  the agent gets the conversation's title, cut to fit, where that is a name.
  - `not_found`: the key names no conversation that History would list. The folder is refused as `agent.resume`
    refuses one, `why: "missing"` also for a folder that has become a link.
  - `session_taken`: an agent has this session, `detail: {box, agent}`, and the app opens that one. A start that failed
    before it was ready doesn't count, so it can be tried again, with a new key.
  - `session_held`, `scan_failed` and `scan_incomplete` as for `agent.resume`, saving nothing.
  - `agent_state`, `reason: "session_move"`, as `agent.resume` refuses it: another host agent may be in the session.
  - A start that failed to take a session over has no `conv`: the conversation is the next one's to show.
  - History then lists the conversation once, as the host agent's. A row that can go on, and that no terminal runs now, carries
    `continue: {box: "host"}`, or `{why: "host_off"}` while host agents are off: a Claude Code conversation of this
    computer's that no agent has. Other rows carry no `continue`.
- **Login rejection.** For a box agent whose latest turn ended in an authentication failure,
  `loginRejectedAt` and `loginRejectedSince` are the hub times in milliseconds of the latest and first
  consecutive rejections. They are absent on Host and clear on a subsequent turn without an error: one that found no
  network or an overloaded API, or was interrupted, says nothing about the login.
  A retry within a turn, a local command or an empty notification leaves them alone.
- **agent.resume** never sends a prompt again. A message from another agent or from noclip that was kept when the
  box stopped goes in once the new run is ready, and starts a turn. After `scan_incomplete`, the user may accept the incomplete scan. On the
  host the new run gets the environment the hub has now, and starts in the folder the agent ran in, under the same rules
  as `agent.start` then and there. A folder that is gone, or is now a link, is refused as `agent.start` refuses one, with
  `why: "missing"` for the link. A conversation is saved from its first message on: where none was written to any run of
  the agent, the new run makes the session again under the same ID. Where one was written and not read, the first
  Resume fails `init_failed` with Claude Code's `No conversation found …`, and the next one does the same.
- **Automatic stop.** The hub saves the fault and closes input for an oversized line or a complete line
  that isn't a UTF-8 JSON object. It skips blank lines and unknown notices. An object it cannot interpret safely
  for a turn, request or reply suspends the agent, as does an unexpected session change.
  A partial final line at EOF or output after a saved Stop never turns the end into an automatic stop.
  A gap, an invalid offset, an uncertain match to the hub's records or an unfamiliar turn outcome
  suspends the agent with Stop available. The hub never assumes a turn ended from an unknown status.
  It uses the Stop signal timers. `driver.cutOff` is `protocol`
  or `limit` when a suspended agent has 64 MiB unread still in the box across both pipes.
  The run reports stopping, then stopped or failed if it never became ready. It never sets `userStopped`.
  An idle agent cut off after readiness also needs attention. `closedQuestions` holds the last open prompts for
  display. A held message comes back refused as `agent_gone`. A missing receipt still means unconfirmed.
- For a protocol line, `driver.badLine` has `kind` (invalid, oversized or unexpected), `bytes` observed so far,
  `prefix` (first 512 bytes as text), and `more` if longer. A gap has no line. Treat the text as untrusted.
  Show it on request in the conversation only. The hub keeps the fault even after a new run is ready.
- Cutoffs require explicit Resume. While checking for the agent's transcript, `checkingResume` is true.
  A missing record gives `missingRecord` and no Resume. Recheck at Resume and refuse `record_missing` if gone.
  A transcript may omit the last work. The app offers a new start when no run was ready or no record remains.

**Driver states** (`driver`, sentences in `driverNote`). The box is checked first. A change that overtakes a request is
refused `agent_state` with the state the hub then has (a closed input reads `stopping` or `stopped`, a process the box no
longer lists `unconfirmed`), never an internal error.

| `state` · `reason` | Meaning | Prompt | Interrupt | `agent.stop` |
|---|---|---|---|---|
| starting | Reserved, with no answer yet about its process; a lost query is asked again. | held | `agent_starting` | `agent_state`: stop the box |
| initializing | A process, not yet ready. Silence stays here. | held | `turn_changed` | `ok` |
| live | Ready. | held or written | the open turn | `ok` |
| live or initializing · stalled, session_moved, output_unusable | The hub follows it no further and writes nothing. The turn stays unresolved and written work may still run. The record has `outcome: "unknown"`, so that the app has it wait for the user. | `agent_suspended` | `agent_suspended` | `ok` |
| stopping (with `loss`) | A close is saved, or cleanup is due. The process may still run. | `agent_gone` | `agent_gone` | `agent_state` |
| stopped | Ended. | `agent_gone` | `agent_gone` | `agent_state` |
| failed · start_failed, init_failed | The latest attempt never became ready. | `agent_gone` | `agent_gone` | `agent_state` |
| unconfirmed · start_unconfirmed | The box answered that it can't tell. The agent's name and session stay reserved. | `agent_gone` | `agent_gone` | `agent_state` |
| unconfirmed · exit_unknown | The exit can't be learned. | `agent_gone` | `agent_gone` | `agent_state` |

- A box's `stalled` reason is different: output shared by all its agents can't be read, so the box takes no work. One
  agent's stall leaves the box and its other agents working.
- `resume: true` only on an ended driver with an attempt that was once ready; a Stop or an exit, known or not, makes no
  target. A first start that failed or was suspended before it was ready has nothing to resume. A failed Resume keeps the
  earlier target and `outcome: "unknown"`.
- `userStopped: true` says that the user's Stop ended the run: of the agent (the Stop saved before
  its exit, and the exit not a crash's signal), or of its box or the host, which ended an agent still running. `outcome`
  and the turn's records stay as they are; the app shows the stop instead of "Cut off". A crash, a box that went
  by itself or was replaced, and an agent that had ended before its box stopped don't set it.
  The run is the one `outcome` is about, so a Resume under way or failed keeps both, and both go when the new run is
  live; without an `outcome` it is the latest run, and goes with the next.
- **Cut-off work.** An agent has `interrupted` where its last work was cut off, that is its run ended with a turn
  open: `user` (a Stop, of the agent, its box or the host), `noclip` (an automatic stop, as `driver.cutOff`) or
  `itself` (the agent, its box or the host went by itself). A turn that a Stop's interrupt ended is one of them;
  one that completed as the Stop came isn't, nor one that the user's Interrupt ended. It stays over further stops and
  resumes, also while the next turn is open, until a turn ends. The list and the line at the end of the conversation are the app's words from
  it. For a line that stays, the first message of a later run carries the same `interrupted` on its `user` event,
  where work before it was cut off: the app draws the line directly above that message. The hub reads it from its
  records, so it's there after a reload and a restart, on Host as in a box. Subagents and commands that ran with no turn open don't count.
- While any agent in a box may have moved to another session, every Resume in that box is refused `agent_state` with
  reason `session_move`, until that agent is `stopped`. A Stop, or another reason taking the shown one's place, doesn't
  lift it.
- `scan_failed`: the hub couldn't scan for another process on the session, and nothing can be accepted. `scan_incomplete`:
  the scan ran in part, and the user may accept it.
- `mode_unknown`: a later version of the hub saved the agent in a mode that this one doesn't know, and what this one
  does by default may go further. So it starts nothing in that mode: a start that the later version left half done fails
  `init_failed`, with the reason in `driver.error`, and the agent can't start another of its harness.

Behind these, in `internal/hub/boxes`: a hold needs a bound, live driver (`inputs.go:268–306`); ready needs the
Initialize written and answered (`inputs.go:377–416`); Resume's target moves only for a ready driver (`starts.go:350–355`);
the session-move bar (`starts.go:225–241`); the two scan outcomes (`claude.go:29–37,88–102`).

**Addresses.** A box agent's `m` is `box:<box ID>` and its `term` the agent's ID. `:` is outside the alphabet of
machine IDs (`internal/hub/adapters.go:26–38`), so no terminal can have that address, and it keys routes, watches,
presence and cached pages apart from terminals. Input doesn't use it: `box.send` names `box` and `agent`.

`transcript` is true for a box agent whose conversation the hub reads itself. A client
opens it with `conv.open` of `m` and `conv.key`, once it has a `conv`; where `transcript` is false it opens none.

A host agent has `left: {commands: [{run, pid, start, since, command, folder?}], more?}` while commands that its ended runs
started are still running ([boxes.md](boxes.md), "What an ended agent left running"): a row per command, the oldest
first, `since` in Unix milliseconds, `run` the run that started it, `folder` the folder that the command shown runs
in at the box's last answer. A row goes without it where the processes shown aren't all in one folder, or the box is
from before it. It is absent when the hub can't tell, and for an
agent with nothing to tell of. An empty `commands` says that what was listed has ended: only that, never absence, is
what an app may show as ended. `command` may hold secrets. `agent.endLeft` sends SIGTERM to a command and all under it, and SIGKILL 10 s
later; `ok` promises no more, and a command that is still listed after that didn't end.

A later version of the hub can leave an agent of a harness that this one can't start. It is
listed with its state, and `agent.stop` ends it. Its `transcript` is false and its `driver` never has `resume`. A
message, an Interrupt and a Resume are refused `not_supported`. A message that waited for it still waits, for the
next version, and can be cancelled ([adapter-codex.md](adapter-codex.md)).

- The hub dispatches on `box.send`, and on the `box:` prefix, before it looks up or validates anything as a terminal.
  A box request that fails is refused; it is never retried as a terminal's.
- `box.send` with an `m` or `term` is `bad_request`.
- A `send` with a `box` or `agent` member, whatever its value, is `bad_request`, checked before anything is looked up:
  its `m` and `term` may be a real terminal's, which would otherwise get the input. The hub decodes requests leniently
  (`internal/hub/api/api.go`, `handle`), so it has to look for the two members itself.
- A box address takes `presence` and the `conv.*` messages. Any other message naming one anywhere (`m`, `by.m`,
  `peer.m`, `items[].m`), a `send` included, is refused `not_supported`. A
  box agent has no screen (`screen.view` sends no frame), Hold, dialog or delivery verification (`send.verify`).
- A terminal send with `aim.turn` is `bad_request`, as today (`internal/hub/sendq/sendq.go:154–167`).

**Prompts and Interrupt** are `box.send{rid,box,agent,kind,aim,clientAt,heldMs,payload}`. The hub saves one record per
device and `rid`, apart from the terminal queue. A box message's state is
`box.send.state{rid,kind,version,at,state,…}`, never `send.state`: `queued` (`queuePos`), `sending`, `done` (`outcome`,
`reason`) or `none`, with `receipt` and `promptUid`: the `uid` of the conversation's event for the message, from its
first state on. The app hides its own copy once the conversation shows an event with that `uid`.

- **`promptUid`** is the `uid` of the event that shows a text message in the conversation, for the app to hide its own
  copy by. Every state of a message that was saved to be sent has it, `queued` included; one refused at once, `none`,
  an Interrupt and an answer have none, nor has a message that Antigravity takes as the answer to its question, once
  it's written: the question shows it. A message that the harness joined with others has its own event too. But the hub
  can't always tell joined messages apart, and then only the last one's `uid` is there ("Conversations" below). So the
  app also drops its copy once `receipt` has `started`. The hub tells that at least 300 ms after it learned it, behind
  the conversation's own updates, which usually show the message by then.
- **`rid`** is `b` and 64 random lowercase hex digits, made at the tap and saved, with the whole message, before it is
  posted. A terminal's is 8–64 bytes, so the two never meet: `send.query` and `send.cancel` take either, and answer a
  box `rid` with `box.send.state`. Any other form on `box.send`, or `send.verify` of a box `rid`, is an error.
- **While Antigravity's question waits** for the next message, only one that the user or the agent's starter wrote since
  it was asked goes. All else waits, in its order, until a turn ends without a question. For that one there is room
  behind a full queue. A Resume leaves no question open.
- **`run`** is `driver.run` as the app saw it at the tap: `aim: {run}` on a prompt, `aim: {run, turn}` on an Interrupt,
  `aim: {run, question}` on an answer. `agent.stop` and `agent.resume` carry it too. Nothing is ever moved to a later
  run, but by a prompt that asks for a resume.
- **A prompt that resumes:** with `welcome.boxes.sendResumes: true`, a prompt may have `resume: true` beside `aim`,
  whose `run` is the ended run the user saw, and `acceptIncompleteScan: true`, as `agent.resume` takes it. The hub
  resumes the agent from that run and holds the message for the new one, in one request: the `rid` is the resume's key,
  so a repeat finds what was done. A message that comes later with the same ended `run` is held for the run that was
  resumed from it, however the resume was asked, while that is the agent's last; after another one it is `run_changed`.
  Of a run that hasn't ended, `resume` says nothing. The app asks only where the agent had ended at the user's tap,
  and keeps that with the message: one composed for a run that was going, and posted after the agent was stopped, asks
  for nothing and isn't sent. The reply's `box.send.state` has `run`, the one that holds the
  message, also on a repeat; one refused at once has none. A refused resume is answered with an `err` as
  `agent.resume` answers it, and nothing is saved. It has `retry: true` only while the box is recovering or starting,
  or the hub can't tell whether the run is saved. Nothing is resumed for a message held over 30 minutes or too large.
- **A retry is the same message:** `rid`, `box`, `agent`, `kind`, `aim` and `payload`. `heldMs` is the time since the
  tap, worked out again for each post, and the comparison leaves out `id`, `clientAt` and `heldMs`. The hub looks up the
  `rid` before the agent: the same message gets the saved state, and a changed one `rid_conflict`.
- **Prompt:** `kind: "text"`, `payload: {text, blocks?}` ("Files", above). An agent that is initializing or busy takes a hold, which also waits
  through a recovery. `send.cancel` drops a held one, and says `cancelled` again if repeated; later it is `too_late`,
  and of a `rid` that the device never sent `not_found`. The app offers Cancel once a message has waited for a second,
  as most go at once, and puts the text back in the field.
  A `text` has no control character but newline and tab: another one is `bad_request`, and the app takes them out before
  it sends.
- **Interrupt:** `kind: "interrupt"`, `payload: {key: "Escape"}`. It needs a live tap: the app never retries one, and the
  hub never holds one or writes it again. It isn't counted in the limits below. The hub looks through what the agent wrote
  and it hasn't read yet, reads that first if a turn ended in it, and then checks in the transaction that saves the write
  that the named turn is open. Output that never pauses holds an Interrupt up for 0.3 seconds at most. For 10 seconds
  after the agent took one, another of the same turn is refused `turn_changed`: the turn is ending, so a second one could
  only end the next. An agent in plan mode stays in it, and "go ahead" brings its next plan: only an approval, below, ends
  plan mode.
  Antigravity says nothing of an Interrupt but in the turn's result, so it reads `sending` until then, and a turn gets
  only one.
- **An answer:** `kind: "ask"`, with a question's `id` as `aim.question`. `payload` is `{answers}`, one `{q, picks, text?}`
  for each part of the question, as for a terminal's: `q` is the part's place, `picks` are the options' places, more than
  one only where `multiple` says so, and `text` is the user's own words. Or it is `{text}`, one reply to the whole
  question. The hub takes the labels from its own record, so a card that was cut to fit can be answered. Own words are at
  most `welcome.limits.textBytes` in all, with the control characters a prompt may have. Answers that don't fit the
  question are `bad_request`.
  - Like an Interrupt it goes at once, isn't held, isn't counted in the limits below and is never written again. The app
    posts it again, under the same `rid`, only after a reply with `retry`. After a lost reply it asks `send.query`, and
    on `none` it leaves the next try to the user.
  - The first answer that is saved has the question, whichever device it's from. A later one is refused, and `by` in the
    reply names the device that was first. If the box says that nothing of the first was written, the question takes
    another one, also from a device that read `question_answered`. After an answer that reads unknown the agent takes no
    more input, so another one reads refused · agent_gone.
  - A plan is a question of `kind: "plan"`, and takes one of two: `{approve: true}`, or `{text}`, which goes back to the
    agent as what to change and never approves. The agent then stays in plan mode, and comes with its next plan.
  - What an answer is aimed at only the hub's own record says. An answer in a form that isn't the question's is
    `bad_request`: `answers` to a plan, for one, whose approval would be the same line to Claude Code. What waits and has
    no `kind` is `not_supported`, and an ID that names anything else `question_gone`.
  - An answer is the user writing to the agent: the turn counts as the user's for notifications. An agent that another
    one started asks the user the same way, and the one that started it isn't told of the answer.
- **What the hub can't rule out:** Claude Code ends whatever turn is open when the Interrupt arrives, so when the named
  turn ends within the milliseconds the line takes, and a message already waits in Claude Code, that message's turn is
  ended instead. The Interrupt then reads failed · `turn_changed`, and that turn's own result says that it was interrupted.
  The message isn't lost: it stays in the conversation, marked as interrupted by the user, and the model reads it with the
  next message, but doesn't answer it before.
  Antigravity gets the next message only after the turn's result. If that says anything but "cancelled" after an
  Interrupt was written, the Interrupt may still end the next turn. So the agent is suspended, `output_unusable`, and
  goes on after a Stop and a Resume.
- **`hit`** on the Interrupt's state names what it ended then: the `promptUid` of each message in that turn, also another
  device's or agent's, but only the last 4. It comes with a later `version` than `turn_changed`, as only that turn's result says that it was
  interrupted. The app can offer to go on. Without `hit`, no message was hit, or that result isn't in yet, or the user
  ended that turn on purpose too, with an Interrupt of its own or a Stop.

`version` and `since` stay JSON numbers: integers from 0 to 9,007,199,254,740,991, which a browser holds exactly. The hub
takes them from one counter in the transaction that saves the row, and rolls back the whole of one that would pass the
bound, a batch included. It checks the stored values when it opens the store, after an older hub has run too, and doesn't
serve with one past the bound. A `since` outside the range is `bad_request`.

**Refused for good, or not now.** A lasting refusal is saved and answered as `box.send.state` `done`: the message is
finished, and a new try needs a new `rid`. With a passing one this post saved nothing, and the answer is
`err{code, retry: true}`: the app keeps a prompt in its outbox and posts it again as a retry. So a prompt written offline
survives a hub restart under its `rid`.

| Saved refusal | `outcome` · `reason` |
|---|---|
| `heldMs` over 30 minutes; queued over 24 hours (configurable) | expired · held_too_long; expired · queued_too_long |
| No such agent, or its run ended | refused · agent_gone |
| Another run has replaced the one aimed at | refused · run_changed |
| The agent is suspended | refused · agent_suspended |
| The Interrupt's turn isn't the open one | refused · turn_changed |
| The question was withdrawn, its turn is over, or there's no such one | refused · question_gone |
| Another answer was first | refused · question_answered |
| Too large, or content the harness can't take | refused · too_large, not_supported |

| Not saved | `code` |
|---|---|
| The box is recovering or reconnecting, or boxes are off | `box_unavailable` |
| An answer or an Interrupt, with no answer yet about the agent's process | `agent_starting` |
| A limit below is full | `queue_full` |
| Over the rate of §2.7 | `rate_limited` |
| For 2 seconds another write held the slot an Interrupt or an answer needs, or the hub hadn't read the end of a turn | `busy` |

These carry `retry: true`. A box that isn't in the hub's list is `not_found`, without it. `internal`, also without it,
means that the hub can't tell whether the message was saved. The app keeps it as unanswered, offers no Cancel, and asks
again with the same `rid`.

**Waiting after "not now".** A change of the agent's or box's record gets one try, 1 second later. Otherwise the app
posts again after a new connection has caught up, or after 5 seconds, doubling to 60 (`boxRetryMs`), never within 5
seconds of the last try. A `send.query` answer of `none` waits the same way (today the app resends at once,
`web/lit/model.ts:648`). An agent's waiting messages go oldest first, the next one once the one before has a state. An
Interrupt is never posted again, and an answer only after such a reply.

**Keeping the text.** A message the user wrote never disappears without a word. `delivered` only says the harness took
it: a prompt waiting behind a turn starts after that turn ends, if at all. The app keeps the text until `receipt` has
`started`, or the user cancels or dismisses it, and asks `send.query` for every message whose text it still keeps. On
`cancelled`, `refused` or `discarded` without `started` it says the agent dropped the message and offers **Send again**
(`boxDropped`). If the run ends first with neither, it says the agent may not have worked on it, and that sending again
could deliver it twice. After
`refused` or `expired` nothing was written, and it offers **Send again**: a new message, with a new `rid`, aimed at the
run the agent has then, after Resume if the agent is stopped. Never by itself. A host restart ends every run, so a
message written offline comes back `agent_gone` or `run_changed`. After `unknown` or `unconfirmed`, sending again warns
that it could arrive twice (`boxRecoveryText`).

Proposed limits, the team's and not the owner's: `welcome.limits` (16 KiB of text, 8 open per agent) hold for box
prompts, counted apart from terminal sends, with 32 open per device and 4 MiB of encoded input in all. Open is every one
that isn't `done`: held, being written, or written with no word from the agent yet. The rate counts both kinds together.

**What a saved message says.** A write can't be taken back, and may happen before the hub knows what came of it.

| Last evidence | `state`, `outcome` · `reason` |
|---|---|
| Held | `queued` at `queuePos`, counted from 1 |
| Cancelled; or before the write the run ended or the agent was suspended: nothing was sent | `done`, cancelled; refused · agent_gone or agent_suspended |
| Codex's `/compact` with words, or its skill has gone: nothing was sent | `done`, refused · takes_no_words or skill_gone |
| Antigravity refused the model that the user picked: nothing was sent | `done`, refused · model_gone |
| The write is committed | `sending` |
| The box says nothing of a message was written | `queued` again, before any later one. If its run takes no more input, `done`, refused · agent_gone or agent_suspended. After three cut writes in a row, `done`, refused · not_written |
| The turn ended while its Interrupt was being saved: nothing was sent | `done`, refused · turn_changed |
| The box says nothing of an Interrupt or an answer was written | `done`, refused · not_written |
| Whether it was written can't be told | `done`, unknown |
| Written, no receipt yet | `sending` |
| Its run ended with no receipt | `done`, unconfirmed |
| The harness acknowledged it | `done`, delivered |
| The hub found its row in Antigravity's file, or the question it answers has ended | `done`, delivered, with the receipt `started` |
| The harness refused it after the write | `done`, failed |
| The harness took an Interrupt after the result of the turn it names | `done`, failed · turn_changed |
| Antigravity's result of that turn says "cancelled"; anything else | `done`, delivered; failed · turn_changed |
| The harness took the answer | `done`, delivered |
| The harness withdrew the question before it read the answer | `done`, failed · question_gone |
| The question's turn ended, and the harness said nothing of the answer | `done`, unconfirmed |

`receipt` lists what the harness said, apart from the outcome (an answer has none): `acknowledged`, `started`, `still_queued`, `refused`,
`cancelled`, `discarded`, and `conflict` when two can't both be true. It can arrive while `sending`, and later evidence
can refine a `done` send under a higher `version`. `delivered` never ends a turn: an Interrupt's answer says only what
the harness said to the request, and the turn ends with its own result, in the Agent. noclip resends none of these.
After `unknown` or `unconfirmed` the app says that sending the text again could deliver it twice
(`boxRecoveryText`). A send still `sending` after 30 seconds is shown as not confirmed yet, with Stop.

**After the first trial,** though the types and this section have them: the 24-hour limit, the 32 per device and 4 MiB
limits, `queuePos`, and the receipts `still_queued` and `conflict`.

**Box messages have their own stream,** and `send.state`, `sends.more` and the `sends` cursor stay as they are.

- `version` is a number from 1 to 9,007,199,254,740,991, and no two box messages of a device share one. A change takes a
  higher version and is sent again; gaps are normal. `welcome.boxes.sendVersion` is the device's highest, 0 with none. A
  hub that reports less than the app's cursor has lost records, and the app starts again from 0. With `off`, the app
  ignores `sendVersion`.
- `resume.boxSends:{since}` asks for every box message changed since, in version order. A resume without it gets none.
  There are no pages yet: past 100 the hub sends the 100 with the highest versions. The app asks `send.query` (50 `rid`s
  at a time) for each message whose text it still keeps, so only a late refinement of one it let go can be missed.
- A reply, a `box.send.state` with `re`, can overtake an earlier push. So only a push, one without `re`, moves the
  cursor; a reply updates its own `rid` alone. Either replaces what the app has for a `rid` only with a higher `version`.
- The app saves the states it applied together with the cursor, under a key of its own, scoped to the hub and paired
  device and starting at 0.
- Boxes and agents share the one `(epoch, v)` journal. A new box's `boxUpsert` comes before any agent of it, and `v`
  rises by one from delta to delta, and one connection misses none: after a `resume` the hub sends every later change
  in order, or a snapshot. A later `resume` never sends one twice. `ok` can come before the delta that shows what it did.

**Nothing trusted comes from a box.** "The hub treats everything in a box as untrusted" and "A harness's report comes
from inside a box, so it is display data, never a security fact" (`docs/decisions.md`). No ID, session change, time,
diagnostic, attribution or capability a box supplies routes a request, names a target or turns a feature on.

| Agent field | Where the hub gets it |
|---|---|
| `m`, `term`, `box`, `kind`, `harnessName` | Its own box record and the harness chosen at `agent.start`. |
| `name` | The one given since its start ("Names", below), else the one given at `agent.start`, else empty: the app then shows the folder's last part. Only a label: nothing finds an agent by it. After a `/clear` an agent that the user started gets a new one in place of the start's, made of the first words they write next, as the app makes the first; comments and files are none. One given since holds. |
| `renamed` | `{by: "user"\|"agent", was}`, only where `name` was given since the start: who gave it, and the name without it, which may be `""`. |
| `sessionId` | The agent's session ID, once a message has been written to it or it went on with a conversation. For a host agent, what its harness's `terminal` command takes, in `cwd`. |
| `session` | The same, of a Claude Code agent alone: an app from before `sessionId` gives `claude --resume` for each host agent that has it. |
| `startedBy` | The saved start's starter: the ID of the agent in the same box that started this one. Left out when the user did, as for every agent so far. |
| `conv.key`, `cwd` | The saved start: the session and folder noclip chose. Only after a `/clear` is the session the one that Claude Code went on in, and `conv.key` changes while the agent runs. `cwd` is sent with the box's or host's home written `~` (`~` itself, or `~/…`); what is saved is the full path. |
| `turn` | A handle the hub mints from the job and the position where it committed the turn's opening, never the harness's UUID. Not listed while the driver is `initializing`. The Interrupt checks it again after waiting to write. |
| `status` | The first that holds: `unknown` unless the driver is live and followed (no `driver.reason`), or with `outcome: "unknown"`; `blocked` while it has an open question, or no turn and its last one ended with a question (Antigravity's: it isn't in `questions`, and the next message answers it); `working` while a committed turn is open; else `idle`. A suspended agent keeps its `turn` and questions. |
| `since`, `asOf` | The hub's clock, when it committed the fact. Kept in memory: after a restart they are the time of the last row in the session's file, once that is read, but none for an agent at work. One that waits for an answer has its oldest question's. Left out while the hub doesn't know them, and the app then shows no time or duration. |
| `driver.startedAt` | The hub's clock, in ms, when it accepted the start or Resume that made `driver.run`. It is saved, so it is the same on every device and after a restart. Left out for a run started before the hub saved it. |
| `completionSeq` | The hub's count of committed results. A turn of Claude Code's own in which the model wasn't asked, as it tells of work a stopped run left, isn't counted. |
| `mode` | `"plan"` while the harness says that it is in plan mode: it plans, and changes nothing. No other mode is sent. Only while `status` isn't `unknown`. |
| `model`, `effort` | The name of the model that the harness says it uses, and its effort where the model has levels ("Models", below). Only while `status` isn't `unknown`, and where the harness tells it. |
| `nextModel` | `{model, effort?}`: what the user picked for the agent's next turn, in the words of `model` and `effort`. Only with `modelNextTurn`, and left out when nothing waits. |
| `background` | `{agents?, commands?, tasks?, unlisted?}`: the work Claude Code lists as running beside or after its main turn (`system/background_tasks_changed`, the whole list each time), and the subagents that the turn itself waits for, which aren't in that list. `commands` counts `local_bash` (the Monitor tool's too), `monitor_ws`, `monitor_mcp` and `mcp_task`; `agents` counts every other type, ones the hub doesn't know included. `ambient` tasks aren't counted. A zero is left out, and the field when both are. Only while `status` isn't `unknown`. `tasks` is each of them, `{id, kind: "agent"\|"command", type?, description?, startedAt?, call?}`, in the order they came: one that still runs never moves. `id` is Claude Code's, `type` a subagent's ("Explore"), `description` the model's words, or a command that it gave none; the two are cut to 80 and 200 B. `startedAt` is in ms, by the clock of Claude Code's machine, and left out where Claude Code doesn't say it (2.1.332). `call` is the tool use that started a subagent the turn waits for: its step has no result yet to name it. What doesn't fit is left out ("Hard limits", below). `unlisted: true`: that includes a subagent the turn waits for, which isn't counted either; until the turn ends. |
| `context` | `{used, limit}`, in tokens: how full the agent's context is. Both are figures that the harness gives, never worked out from a model's name. `used` is the last request of the main conversation and its answer; a subagent's don't count. At `limit` the harness compacts by itself, as far as it says where that is: Claude Code does, and with automatic compaction off its `limit` is the model's window; for Codex it's the window, and it compacts a little before that. `used` can be above `limit`. Told at each step of a turn. Left out until both are known, and again after a compaction, a `/clear`, a change of the model and in a new run, until the harness reports anew. An agent that has stopped keeps its last one. Left out too with a `driver.reason`, for agents in a terminal, and for Antigravity, which compacts far below the window it reports and doesn't say where. |
| `elsewhere` | `{state, both?, said?, terminal?, since?, pid?}`: another program has the session of a host agent, or had it ("Another program in the session"). From Claude Code's own list of its live sessions and the session's file. `open` and `written` only while the driver is `live`, `both` always. |
| `stale` | True while the hub can't watch the box (`router` set, closed, or in any phase but `running`), and while it can't read the agent's records; `asOf` is its last contact. Never for an agent whose driver is `stopped` or `failed`: nothing about it can change unseen. |
| `conv.liveness` | From `driver.state`: `pending` before the driver is live, `live` while live or stopping, `exited` once it ends or fails, `stale` while unconfirmed. |
| Who sent a prompt | The saved request's device, never an echo. |

Model, mode, harness version, events the adapter doesn't recognise, messages, loss amounts and a question's words are the
box's own. They are bounded and only displayed.

**Background work.** The status stays `idle` while it runs, as the agent takes a message at once. "Finished" waits for
the main turn's end and for no `agents`. `commands` don't hold it back, as a server left running would for good; they
stay shown, since one that ends can start the agent again. When a task ends, Claude Code starts a turn of its own:
`working`, a new `turn` and `since`, and one more `completionSeq` at its result.

**Models of a harness with `modelNextTurn`,** which are Codex and Antigravity. The two requests are the same, and the hub answers both
from its records. `agent.models` gives the list that the harness told last in this box, and in `value` and `effort`
the pick that waits, or else what is in use. `agent.configure` saves a pick for the next turn, and `ok` says what that
turn will have. To pick what is in use takes back one that waits, also with a model that the list doesn't have: its
`value` is then the record's `model`. A model picked without an effort gets one that goes with it, and is
`not_supported` if none does. More in [Codex agents](adapter-codex.md) and [Antigravity agents](adapter-agy.md).

**Models of a Claude Code agent.** All that the hub says of them is Claude Code's: it has no list of its own, and
names none itself. It asks with control requests, which Claude Code answers in about 20 ms, also at work and while it
waits for the user (`internal/hub/boxes/models.go`).

- **`agent.models`** asks for the list (`list_models`) and what holds now (`get_settings`) and waits for both. A model is
  `{value, name, description?, efforts?}`, in Claude Code's order. What an entry lacks, or has in a form that isn't
  known, is left out; one without a usable `value` isn't listed. `value` in the answer is the entry that stands for the model
  in use, and left out if none does. If several do, it's the one the user chose, otherwise the first.
- **Removing from the list.** Where `welcome.boxes.remove` is true, `agent.remove` takes an agent that has ended from the
  app's list, on every device, or puts it back. It's sent as before, with `removed: true`, and the app shows it in History
  (§2.3) and not in the list; its page, Resume and the rest work as before. The mark is of the run that the user saw, so
  another run, whoever starts it, stands in the list. Nothing is deleted. An older hub lists it again.
- **Names.** `agent.rename` names an agent for the user, running or stopped, and `noclip-msg rename` lets an agent name
  itself and those it started ([Messages between agents](agent-messages.md)). The hub saves such a name beside the one
  from the start, which stays: an empty name from the user takes the given one away, and `renamed.was` shows again. A
  name that the user gave can't be changed by an agent until the user takes it away. The name holds over Stop, Resume
  and a restart of the hub, reaches every device with the record, and is what notifications, messages between agents and
  the history list call the agent from then on. Messages already sent keep the old one.
- **`agent.configure`** has the agent use a model of the list (`set_model`), one of its efforts (`apply_flag_settings`), or
  both, and then asks what holds. The hub refuses what isn't in the list, as Claude Code says yes to any word. A model
  starts with Claude Code's next request to its API, so also in the middle of a turn, and an effort with the next turn. A
  subagent that runs keeps its model. Nothing is written into the user's settings.
- **The next run** gets the user's choice, as `--model` and `--effort`: Claude Code itself goes on with the model of its last
  answer, and forgets the effort. An agent whose user never chose gets neither. A message that was a command, such as
  `/model`, `/effort` or `/config`, makes a choice too, if Claude Code uses another model or effort after it. For
  `/model NAME` that is the name, as Claude Code only tells the ID of the model that runs. A choice counts once Claude
  Code has taken it, and the last taken goes to the next run (`agent_choices`). So a `/model` that waited for the turn's
  end wins over what the app asked for meanwhile.
  - **Before a message goes,** the hub has asked what the agent uses, if that is due. Claude Code answers before it reads
    on. So the hub also sees what a start's own message changes, and the second of two commands.
  - **Limits:** a choice is lost if the agent ends in the few milliseconds before Claude Code has said what it uses. A
    `/model` that names the model in use in another way is no choice: `opusplan` while its everyday model runs already.
    If a `/model` and an `/effort` both wait in Claude Code for the same turn's end, only the model is a choice.
- **Names.** Claude Code calls an entry "Big" and begins its description with "Big 1.0 · ". Then the hub takes that as the
  name, and the rest as the description.
- **The record's `model`** is a name of the model that runs, never "Default": that of the first other entry for the same model,
  otherwise the model's ID. The hub asks for it when a run is ready, after a change that the app asked for, and after each
  message that was a command. A run from before an update of the hub is asked once, too.
- **Saved** in `agent_models`, one row for each agent, in the step that saves Claude Code's answer. So a hub restart asks
  nothing again.

**Commands.** A message that begins with "/name" runs the harness's command of that name, or a skill. Which ones an agent
takes is Claude Code's to say, for each agent: they depend on its folder, its version and the user's own files.

- **`agent.commands`** gets what Claude Code said last, from the hub's records, whatever state the agent is in. An entry
  is `{name, hint?, description?, aliases?, own?, files?, bare?, alone?, gone?}`, in Claude Code's order: the user's and the project's own first. What
  an entry lacks is left out, and one without a usable `name` isn't listed. A `name` can have a space: an MCP server's
  prompt is "server:prompt (MCP)", and a message begins with all of that (**measured** with 2.1.358).
- **When to ask:** each time the list is to be shown, for instance as the user types "/". There is no event for a change,
  and the answer takes one read of the records. The last answer can be shown meanwhile. A hub from before this answers
  `bad_request`.
- **`own: true`** is one that isn't Claude Code's: of the user's, the project's, a plugin's ("plugin:name") or an MCP
  server's. One of the first two takes the place of Claude Code's own
  with the same name, `clear` too (measured with 2.1.332 and 2.1.358). Then what the app says of `/clear` doesn't hold.
- **What else an entry says:** `files`: the draft's files and comments go with it, though it isn't the user's own.
  `bare`: it takes no words, and the hub refuses a message that has some, `takes_no_words`. `alone`: it has a turn of its
  own, after the open one, and that takes no message: the agent has `turnAlone` meanwhile. `gone`: a skill that the agent
  had and hasn't any more. It isn't for the menu: the hub refuses a message that begins with it, `skill_gone`,
  also if there was no room to list it. Only Codex's entries have any of these.
- **Codex** has no commands in its protocol: the hub makes them, `compact` and `review`, and lists each of its skills
  ([adapter](adapter-codex.md), "Commands").
- **In the conversation** the message has its `text` as typed, "/name words", with one space between the two. An MCP
  server's prompt has its long name there, "/mcp__server__prompt", as Claude Code files no other, and a command
  that Claude Code runs itself the name that it goes by: "/usage" for "/cost". Only these have the `source` `command`.
- **`description`** is one line: what Claude Code wrote for its own menu, otherwise the first line of the description. It
  and `hint` have no control characters.
  Many of those are written for the model and are long. Up to 2.1.332 (what's between isn't measured) it ends with
  " (user)" or " (project)" for one of their own.
- **From where:** Claude Code's answer to `initialize` has the list, and `commands_changed` the whole new one, within
  seconds after a file of a command or skill came or went, also while the agent is idle. Where there was no folder for
  them yet as the agent started, it comes with one of the next turns (**measured** with both). `/clear` changes
  nothing. Both are saved in `agent_commands` (Codex's in `codex_lists`), one row for each agent, in the step that saves the frame
  (`internal/hub/boxes/commands.go`). An agent that runs since before an update of the hub that brought this has its
  commands' names alone, without `own`, until its list changes or its next run.
- **Not all are of use in the app.** Claude Code also lists some that change only its own screen, such as `color` and
  `focus`. The hub passes on what Claude Code says: which to show is the app's choice.

**Another program in the session.** The user can open a running host agent's session in a terminal
(`claude --resume ID`). Two programs in one session don't hear each other, and Claude Code later goes on with only one
side ([adapter](adapter-claude.md), "While a host agent runs"). So the agent's `elsewhere` says so, and the hub writes
the agent no message meanwhile. It never ends the other program, nor the agent.

- **`state: "open"`:** the program has the session now. `pid` is its process, `terminal: true` says that it's in a
  terminal, and `since` is when the hub noticed, about 1 s after it came; left out if it was there when the hub
  opened the host's box, as after a hub restart. Nothing is lost by opening the session, only once both sides write. A
  turn that runs already, and work in the background, go on: the hub can't hold those back. An open conversation shows
  what is said there too: the hub reads the file again when it has grown. It does so also for an agent that has ended,
  whose `elsewhere` tells nothing of a terminal: it looks every 2 s while the conversation is open, as it is opened, and
  at a Resume.
  `both: true` says that the agent works now, or went on since the program came. What is said there won't reach it, so
  the app can warn beforehand.
- **Once the program is gone** and nothing was said there, `elsewhere` goes, and the messages are written, oldest first.
- **`state: "written"`:** the program is gone, and only it wrote: the agent was at rest all the time. Its next message
  would cut what was said there out of the conversation. So the messages stay held until the user stops the agent. A
  Resume then knows both sides. If the agent goes on by itself before that, it becomes `both`.
- **`state: "both"`:** the program is gone, and the agent went on meanwhile: it was working, or began to by itself. What was
  said there it doesn't know, and no Resume brings that back. Nothing is held for it. It stays while the agent is
  stopped, over a Resume and a hub restart and on every device, until the user dismisses it. While another program has the
  session again, `open` stands in its place. It also goes if a Resume does take those words in, as it can after a crash.
  - **`elsewhere.fetch{box, agent, said}`** gets the words from the session's file, as `elsewhere.words{said, words, cut?}`:
    what the user wrote there and the texts that answered it, oldest first, without tools and their results. At most
    48 KiB; the oldest answers are left out first. The hub saves where they stand, not the words. If the file is gone or
    has no text there, the error is `internal`.
  - **`elsewhere.dismiss{box, agent, said}`** gets `ok`, also a second time. The app sends it for × and once the user has
    sent the words to the agent. If more was said since, `said` is another one, and the old one gets `not_found`, so
    nobody dismisses what they haven't seen.
- **The hub can tell only for a terminal,** not for another `claude -p`, which looks like the agent itself in the file.
- **What is held** stays `queued`: the user's messages, those of other agents and noclip's notices. An answer, an
  Interrupt and `agent.stop` go through, as they belong to the turn that runs. A message is accepted as always.
- **At a Stop, or when the agent ends,** each held message is dropped, as after any Stop. A message of the user's becomes
  `done`, refused · `agent_gone`, under its `rid`: nothing of it was written. The hub no longer has its text. The app
  does, so it shows the message as not sent with **Send again**, which takes the new run after a Resume ("Keeping the
  text"). An agent whose message was dropped gets a notice (agent-messages.md, `undelivered`).
- **Resume** while a program has the session is refused `session_held`, as before.
- **Not covered: the agent's own work can be lost too.** If both wrote and the agent is the first to end, by a Stop while the
  terminal is still open or by a crash, a Resume goes on from the terminal's side, without what the agent did meanwhile.
  The page still shows it.
- The hub doesn't tell agents any of this, the `pid` least of all.
- **Next step, not built:** one "Continue" for `written`, a single request that stops the run, resumes the session when its
  process is gone, and writes what was held to the new run, so that nothing has to be sent again. It needs the held
  messages moved from one run to the next, with their versions, and one saved request that survives a hub restart
  between its two halves. A guess: 150 lines in the hub and 50 in the app, and no change of the box program.

**Questions.** `questions` lists the open ones, oldest first, several at once, each with an `id` the hub minted and
`since`, when it was asked, or 0 where the hub doesn't know: after a restart it is the time of the call that asks, in
the session's file, once that is read. One asked while no hub ran can instead have the time the new hub first saw it.
Their words are the harness's, with control characters and direction marks made visible. The harness's word that it
took an answer or withdrew the question removes one; the turn's result, or the end of the run, removes them all. They
never appear as `ask`, which has the fields a terminal answer is aimed with. `kind` says what one takes: an `ask` is answered
with `box.send{kind: "ask"}`, above, and a `plan` approved or sent back with it. One without a `kind`, something else
that waits for the user, can't be answered: the user interrupts, and then writes to the agent.

`clipped` says that something of a question was left out to fit, if only an option's description or its `preview`, which
the list never has. `ask.fetch{box, agent, dialog}`, with the question's `id` as `dialog`, gets the whole while it's
open, a plan's text too: an `ask.detail` as for a terminal's, with an empty `input` and `inputSha`, at most 64 KiB, cut
as those are and then marked `truncated`. It's `not_found` once the question is gone.

**Permission requests** are not passed on yet. The hub refuses each at once, so the turn goes on and nothing waits for
the user: no question, no `blocked`, no push. The conversation shows the step as failed with the hub's words and Claude
Code's reason ([adapter](adapter-claude.md), "Refusing").

**Files on Host and in boxes.** `welcome.boxes.attach` is what a message can take: `imageBytes` and `textBytes` a
file, `messageBytes` a message, `storeBytes` in all, and `perMessage` files. Without it the hub takes none.

- A file is uploaded before its message, by `blob.begin` and `PUT /v1/blob/<id>` ([channel-v2](channel-v2.md), "Device
  upload"). A full store refuses it `storage_full`; nothing sent is evicted to make room. A finished upload that isn't
  sent is kept 7 days, an unfinished one an hour.
- `blob.query{id, blobs:[…]}`, at most 20, answers `blob.states{blobs:[{blob, state, name, media, bytes, width?,
  height?, url?}]}`, `state` `ready`, `pending` or `gone`. A sent file answers any paired device, an unsent one only
  its uploader. It is how the app renews a `url` that ran out on an open page.
- `box.send` takes `payload.blocks: [{blob}]` beside `payload.text`, which may then be empty. The blobs must be ready
  and this device's: else `file_gone`, or `too_large` past the limits. A harness without `files: true` refuses them `not_supported`.
  On hubs from before that report, only Host takes them. A file send has one 30-second deadline across all files.
  The hub keeps reading the connection and continues the send if the device disconnects. While it runs, another
  file send from the same device with that `rid` gets `err{code: outcome_unknown, retry: true}`. Once saved,
  a repeat is answered as before, even if the upload is gone.
- `agent.start` takes them for an agent's first message, `message: {rid, text, blocks?: [{blob}]}`, where
  `welcome.boxes.attach` is there; `text` may then be empty. The limits, the blobs' refusals and what the agent and
  the conversation get are as for `box.send`. A refusal saves no agent, so the app keeps its draft and may try again under the same `key`. A saved
  start's message is the one `box.send` would save under the `rid`, so a repeat of either, with the same blocks in
  the same JSON, is answered from it; other blocks are `rid_conflict`. If the agent then fails to start, its message
  is discarded with its files as any waiting one; the uploads stay, and the same device can send them again.
  `agent.start` takes no `comments` (`bad_request`).
- The agent gets one text: the user's words, then noclip's note with a path per file and "Read them first". The paths
  are copies where the agent runs. Agents can change them. The conversation always shows the original.
- A running box with an open router reports `filesIn: true` when its program can take files. Without it, stop and
  start that box once its agents are done (`old_box`). Stopped boxes can keep files in drafts. A full disk
  gives `no_room`, other copy errors `copy_failed`. These refuse the whole message.
- A box advertising `attach` runs a short `/bin/sh` script in its home over a separate,
  instance-checked connection. The script reads the exact byte count into a private temporary file,
  checks the length, syncs the file, replaces `$HOME/.noclip-attached/<blob>/<clean basename>`
  and syncs its directories before replying `ok`. A hard stop can leave a temporary file.
  The next attachment with no other copy in progress removes such files across all uploads
  in that box. The script uses `flock` on the attachment directory and `find` without following links.
  A fresh send replaces a changed copy with the original. If copying takes too long the whole
  message is refused with `copy_timeout`, leaving time to record that answer.
- Before copying, the hub checks the uploads and the request. It checks again when recording the message.
  The box keeps any files already given even if the second check refuses the message. Until the save,
  retrying a lost request copies to the same names. After it, a repeat uses the recorded result.
  Deleting a box removes the originals still held only for its messages. A draft reusing one then gets
  `file_gone`. Startup finishes interrupted cleanup, including after deletion by an older hub.
- In a conversation the message is the user's words alone, and its event has `files: [{blob, name, media, bytes,
  width?, height?, url}]`. `images` stays for pictures that didn't come through noclip. The hub's records say
  which files a message had: one that they don't know keeps the note, as anybody can write one or copy it.
- A `url` of a blob is good for 12 to 24 hours and stays the same within each 12, and what it serves never changes
  (`Cache-Control: private, immutable`), so the app need not fetch a picture twice.

**Comments on lines.** The user writes comments on a file and they go with the next message.
`welcome.boxes.comments: {bytes, count}` allows comments on Host, and with `filesOut` also in boxes. Without it the app offers no
way to write one.

- `box.send` takes `payload.comments` beside `payload.text` and `blocks`; the text may then be empty. Each is
  `{path, line, endLine?, lines, more?, seenAt, text}`: `path` absolute, `line` and `endLine` as the file had them
  (`endLine` only when past `line`), `lines` what the user saw there, at least 1 and at most 10, each at most 500 code
  points (the app cuts a longer one and ends it "…"), `more` how many lines of the range `lines` leaves out, `seenAt`
  in Unix ms when the file was read, `text` the comment, never empty. `text` has the control characters a `box.send` text may have, `lines` a tab besides none, `path` none; else
  `bad_request`.
- A comment on selected text has also `selection: {from, to, text, nth?, of?, shown?}`, where
  `welcome.boxes.comments.selection` is true. A hub without it takes the comment and ignores `selection` without a word,
  so the app looks when it sends. `from` is the first character's place in the first line (`line`), from 0 in code points,
  and `to` the place after the last one in the last line (`endLine`, or `line`). `text` is the selected text, at most 500
  code points (the app cuts a longer one in the middle), with newlines and tabs but no other control character. `nth` and
  `of`, both or neither, say which of the places in `lines` that have `text` it is. With `shown`, `text`, `from` and `to`
  are of what Markdown shows, without its markup, and `nth` and `of` count the places there. Checked, else `bad_request`: `from` at least 0, `to` at least 1, `from`
  below `to` where there's no `endLine` and no `shown`, `nth` from 1 to `of`, `of` at least 2. None of it is held against
  `lines`, which are cut.
- With `shown`, `selection` may have `source: {from: [line, character], to?: [line, character]}`: where that is in the
  file's markup, lines counted from 0 at the comment's `line` and characters from 0 in code points, `to` the place after
  the last one, and left out where only the first character's place is certain. Checked, else `bad_request`: only with `shown`, numbers
  from 0 on, lines within the comment's, `to` after `from` and its character at least 1: the place after a last
  character is that character's plus one, never the next line's start. The agent then gets the source's lines and characters. A hub that
  doesn't know it ignores it, and it isn't part of what makes two posts of a `rid` the same message.
- Limits: at most `count` comments, and at most `bytes` of UTF-8 counted as the payload's `text` plus every comment's
  `path`, `lines`, `text` and `selection.text`; past either, `too_large`. They're 30 and 16384: comments are never cut or previewed, so
  they must fit a client message and a page of the conversation. What the hub writes around them isn't counted, so the app can
  count the same. `agent.start` takes no comments.
- A message that is a command of the agent's carries no `comments` and no `blocks`: the agent would read them as part
  of it. The app sends the command alone and keeps them for the next message. Nor does it answer an open question or plan: it
  goes as a message and waits like one. Until the hub lists an agent's commands,
  the app takes for commands, at the very start of the text, the words the report of its harness names (`commands`);
  where it names none, none is one.
- The agent gets one text: the user's words, then the comments written out, then the files' note. The hub writes:

      2 comments on files. The quoted lines are the files' text as the user saw it, not the user's words.

      1. /home/u/website/src/serve.go, lines 42-43 (seen at 14:20):
      ~~~
      case "file.open":
      	go h.openFile(ctx, c, m)
      ~~~
      Comment: Answer 400 when the path is empty.

  With `selection`, between the quote and `Comment:`, the selected text under its own line, counting from 1 with the
  last character included: `Selected in line 42, characters 5-10 (2nd of 3 there):`, or `Selected, from line 42,
  character 5, to line 44, character 12:`, or with `shown` `Selected, as shown without the markup:`.
  "line 7" for one line; `(12 more lines)` under the quote where `more` is; the fence is longer than any run of `~`
  in the quoted lines or the selected text; the time is in the hub's zone, which is the agent's.
- In a conversation the event's `text` is the user's words alone, and it has `comments: [...]`, the same records as
  sent. As with files: where the hub can't tell that it wrote the message, it keeps the whole text.
- A repeat of a `rid` with other comments is `rid_conflict`: they're part of what's compared. A message the app takes
  back while the hub can't have it gives its comments back to the agent, as it does files.

**Host folders and files.** With `welcome.boxes.folders: true` the following requests are available on Host.
Without it, keep the typed path. A box gets `not_supported`, unless the next paragraph applies.

- `folder.list {box:"host", folder, hidden?, after?}` reads one directory. Empty or `~` means Home.
  Otherwise use a path relative to Home or an absolute path. `folder.listed {folder, from?, rows,
  total?, hidden, left, next?, cut?}` names the real directory, with Home written as `~`.
  `from` is the requested name if a link led elsewhere. Each row has `name` and, for a link to a
  directory, `to` with its destination. Names sort by bytes with decimal runs compared by value.
  Files and special entries are omitted. `left` counts folders omitted for unreadable names
  (invalid UTF-8 or control characters) and links skipped after one second of link lookups.
  While a lookup is stuck, later listings of that directory skip links and creation still works.
  `hidden` counts dot folders withheld unless `hidden:true`.
  `total` counts the rows across all pages. The hub examines up to 20,000 entries before filtering.
  If there are more, it sends `cut:true` and omits `total`. Each page has up to 200 rows within
  256 KiB of row data. Send `next` back as `after` with the same folder and hidden setting.
  Each request reads the directory anew.
- With `welcome.boxes.browse: true`, send the same `folder.list` with `files:true` to browse files.
  The reply adds `path`, the real absolute directory. Folder rows come first, followed by files
  and dead links in the same number-aware order. Files have `{name, file:true, size?, modified?}` in bytes
  and Unix milliseconds, including zero. File links add `to` and report the target's metadata.
  Links and ordinary file metadata share a one-second limit. On timeout ordinary files still
  appear with `file:true`, without either metadata field, and do not count toward `left`.
  Dead links have `{name, dead:true}`. The counts cover both groups. Special entries, failed
  metadata checks, magic links and file links into private directories count toward `left`. Keep `files:true`
  when paging and treat `next` as opaque. Even an empty page can have `next` if files vanished.
  Open via `file.open` with `m:"box:host"` and the
  absolute `path` joined with the row's `name`, even for a link. Use exactly one slash between them
  (`"/" + name` at the root). Opening checks the file anew.
- `folder.create {box:"host", folder, name}` makes a single directory with mode 0777 subject to the hub’s umask.
  `folder.created {folder}` names it. Nothing is replaced. With no answer or a timeout, list the
  parent again and keep the name in the field. Never resend the creation automatically.
- Both operations work on the directory they opened. Neither lists or creates in a box's home
  or journals, or in noclip's data, state or settings directories, including through links.
  These picker restrictions leave the rules for typed starts unchanged.
  Refusals use `bad_request` with the folder detail of a start. Additional reasons are
  `noclip_home`, `busy` (one read per folder, four active workers, eight including stuck workers,
  separate from file opens),
  `slow` (three seconds), `exists`, `bad_name` (empty, over 255 bytes, `.`, `..`, slash or
  control character), `full` and `failed` (see hub log).

**A box's folders.** With `welcome.boxes.boxFolders: true`, `folder.list {box:"<id>", folder, files?, hidden?, after?}`
lists a folder of a running box, with the same reply and paging as Host's. The box does it: `~` is the box's home,
links lead where they lead in the box, and nothing is kept out of the listing, as the box has no more than its own. So
what it answers is the box's word: show it, and send it back only with the same `box`. A row's file opens with
`file.open` and `m:"box:<id>"`. There is no `folder.create` for a box. A listing never starts a box. One that isn't
running is `box_unavailable` with its status, one still starting up again `recovering`, and one from an older hub
`restart`. A folder that can't be listed is refused as Host's is, `why` `missing`, `not_folder`, `no_access`, `slow`
(ten seconds) or `failed`.

**Presented changes.** An agent, on Host or in a box, presents a diff with a title; the conversation
shows a card, the app opens the change beside it, and comments on its lines go with the next message.
`welcome.boxes.changes: true` says that the hub does this; without it the app offers none of it. With
`welcome.boxes.boxChanges: true` it does so in every box too, by the same messages, with the box they name. Without
that, only Host has changes. Types are in `web/shared/protocol.ts`.

- A change is its box's: an agent revises and a comment names only a change of that box. The hub opens nothing of a
  box's for any of this. What a box sends is bytes it keeps and shows, with the limits below; each box, and Host,
  has its own 100 MiB.

- A change has an ID, unique in its box (`c1`, `c2`, …), and revisions from 1. A revision never changes. The diff is the
  agent's text: shown as text, never as HTML. Line endings are normalized for display. If a change only
  replaces CRLF with LF, the removed and added lines look identical. The stored bytes retain the original endings.
- A tool result has `presented: {change, revision, title, at, files, added, removed}` where that call presented it. The
  card stands below the step. Match the printed change and revision within the box. Leave out the card on ambiguous
  or redirected output. After deletion only `{change, revision, deleted:true}` remains on the step.
  The card says “Change c7 · Deleted” without a title or link.
- `change.list {box, agent}` gets `change.listed`: the changes that this agent presented and those presented in its
  conversation, the newest first, as many as fit one message, with `more` for the rest; each with the `bytes` of its
  diffs, including any left out, and `used` and `limit` in bytes for that box, or Host. If the first change alone
  is too large, include its newest revisions that fit. Use `revisions[0].revision` as its total when deleting.
  Each revision has the `agent` that presented it, as an agent may go on with another's change.
  `more` counts omitted changes only. A box, or Host, keeps up to 100 MiB of changes: each revision counts its raw
  diff, title and jj IDs, and at least 4 KiB.
  A presentation that would exceed it fails. Only the owner deletes changes.
- `change.open {box, change, revision}` gets `change.content` with `latest` (the newest revision number)
  and two addresses on the hub, good as long as a file's. Open the requested revision even if a newer one exists.
  `content` serves `{title, at, agent, files}`, `files` as a tool step's `diff` has them, at most 500 files and 20,000 lines.
  `comments` serves the comments sent on any revision of the change, without those of messages that were cancelled or
  refused, oldest first. In this trial comments stay on their original revision. Neither GET is cached.
  Both return 200 JSON, 403 for an expired ticket, 404 for missing data, 422 for unreadable data or 503 when busy.
  Renew a ticket by opening the same revision again.
- `change.delete {box, change}` removes a change with all its revisions and gets `ok`.
  Every other open connection that was offered Changes gets `change.deleted {box, change}` without `re`,
  including other tabs of the same device. Close that viewer, refresh the list and mark the cards deleted.
  Keep drafts on the other devices. This notice is live only. Recheck on reconnect.
  Opening a deleted change returns `not_found`. Sent comments stay in the conversation, and a comment sent
  later is taken as it is. The ID isn't used again. Only the number and deleted mark stay in the box's
  change records. Deletion doesn't reach update backups, quoted comments or the agent's transcript.
- Errors: `not_found` for a change or revision that isn't there, `not_supported` where there are no changes.
- A comment of `box.send` on a change has `change: {id, revision, marks, old?, endOld?}`, and its `path` is the diff's,
  which may be absolute, as given to `present`; no control character. It names a file in the diff, not one on the
  computer: the hub never opens it, and the app shows such a comment on the change only. `marks` is one of space, `+`
  and `-` for each of `lines`, which are without it. `old` says that `line` counts in the old file, as a removed
  line's does, `endOld` the same of `endLine`; where the sides differ, `endLine` is given even if it isn't past
  `line`. A hub without `changes` refuses such a message, so the app keeps its text. The agent gets these under the
  same heading as comments on files, each with its path, line, change and revision. Mark removed lines as old. Use
  `moveTo` when present, otherwise `path`.

**Files a host agent names.** The hub reads the host's files itself; no coordinator is needed.

- A finished `text` event of a host agent has `links: [{target, path, line?, column?, endLine?, heading?}]`, in every
  page and update. `target` is what the text has: a Markdown link's destination, or a code span's content. `path` is
  absolute; relative ones count from the agent's folder. A Markdown link to a path is always listed, a code span
  (`path`, `path:line`, `path:line:column`, `path:line-line`) only if a regular file is there. Code blocks and the
  user's messages have none. At most 100 links and 8 KiB of them a text, the team's proposal.
- The looks for those files have 4 places of their own, none of the file view's, 500 ms and 500 paths a page, or a
  reading of new entries; past that a code span stays code. A past page's row that is over 40 KiB with its links goes
  without them, so that they never push out its text.
- `file.open`, `file.ticket` and `GET /v1/file` take `m: "box:host"` while host agents are on, as for a machine
  ([File links](file-view.md)). Text up to 1 MiB is in `data`; a picture up to 10 MiB is `kind: "image"`, loaded from
  the download URL. Besides the errors of a machine's file there are `folder` and `denied`. A `file.open` may be answered
  after later messages; with 8 under way on a connection the next is answered `busy`.

**Files in a box.** With `welcome.boxes.filesOut`, these requests also take `m: "box:<id>"` for a listed box.
A finished text carries its links as `boxLinks`, with the same fields and limits as Host's `links` except for
`seen`. It never has `links`, because older tabs would ask Host for those paths. A box resolves each code
span or picture size on the page's own connection, from the agent's start folder and the box's home.
When those checks cannot run, Markdown links still open the file view. A Read step can show the picture
from the file on disk. Nothing is fetched from a box session for it.
Only a running, ready box can read a file. It resolves the path inside the box, including links
([box protocol](boxes.md#protocol)). A request never starts the box or goes to a coordinator.
A preview has five seconds. A growing text gets one more read, cut at its original size.
A reported size of zero allows up to 1 MiB, then `unknown_large` without Download.
Pictures must also have known dimensions of at most 50 million pixels within the first 256 KiB.
For a GIF, the first frame must fit the stated screen and its descriptor must be in that header.
A download with a reported size streams to that size on one revision, with one hour in all, including
for a picture download. Downloads take at most one of each box's two transfer places and three of
the hub's four. After three seconds waiting, HTTP 503 says which download limit was reached.
The hub holds up to eight pictures and fetched texts in all, four per box, from before the read
until the last write or disconnect. After three seconds waiting for space it returns HTTP 503.
The hub reads a picture up to 10 MiB or fetches text up to 1 MiB within 30 seconds, releases the box
connection, then sends the bytes in pieces. Each write has 30 seconds, including for compressed text.
A broken transfer aborts the response.
A picture's version and the version on a fetched text's `content` include the instance and file revision.
A growing text can still serve the unchanged prefix. Only signed text versions allow `view=1`.
Renew a picture download with its `v` in `file.ticket`. A changed version gives 409.
Errors also include `special`, `changed`, `timeout`, `box_reply`, `box_old` and `box_offline` (see the box's status
or `reason` when boxes are off).

**Past and subagent conversations** that the hub reads itself (`m: "local"`, no coordinator linked, host agents on)
have the same `links`, relative ones from the folder their own file started in, and `file.open`, `file.ticket` and
`GET /v1/file` take `m: "local"` for them. Their tool results have no pictures' `url`, and links no `seen`. A host
agent's messages have the same `files`, `comments` and `from` there as on its own page, and an event for each prompt
("Conversations", below), in every page, update and fetched text. On a page that a coordinator reads they have none of
these: an agent's message stands there with noclip's line above it. A subagent's messages have no `from`.

**Long texts and pictures from disk.**

- `file.open` with `fetch: true`: where `file.data` would be over 32 KiB it is left out, and for a text the reply has
  `content`, a `/v1/file?…&view=1` address that serves the same bytes (at most 1 MiB) as `text/plain`, gzip'd if
  accepted. 413 past 1 MiB, 404 gone, 403 expired, 503 busy or offline.
- A picture's `download` carries the file's version (`v`), stays the same for 12 hours while the file is unchanged, is
  valid 12 to 24, and may be kept by the browser. 409 once the file has changed: ask `file.open` again.

**Pictures of a host agent's** (nothing is copied or stored).

- A tool result's `images[]` has `url`, `width` and `height` once its row is in Claude Code's session file. The hub
  serves `GET /v1/picture?…&t=…` from that row, one at a time: the picture as the model got it (Claude Code shrinks a long side to
  2000 px). PNG, JPEG, GIF and WebP by content. The address is one device's, stays the same for 30 days and is
  valid for 30 to 60, as older pages aren't asked for again. A live result has none; the event is sent again with
  it.
- A link whose path ends as a picture's has `width` and `height` of the file now, and `seen: {url, width, height,
  media, bytes}` if the agent Read that path in the same turn, before the text. Only texts within 16 MiB of
  the newest of a reading have it: one further back gets none. An app shows the file unless it has
  changed since the message or is gone, and then `seen`. At most 10 such links a text.
- Host agents are told to Read a picture before they show it. One already running isn't, until it's started again.

**Conversations** (13c). `conv.open`, `conv.before`, `conv.fetch` and `conv.close` with the box's address as `m` serve
what the hub makes of the agent's live output and its session file. `key` is the agent's own `conv.key`: the hub finds
the agent in its own list, never by what a box says. `conv.more`, and a `parent`, are `not_supported` for now.

- **One ID from the first letter to the row.** Within a `stream.gen` an event's ID never stands for two things, and the
  order of the IDs is the order shown. A text that grows is the same event again, longer, and so is the row the harness
  files for it. So `conv.events` repeats IDs, and the later event replaces the earlier one.
- **A whole page** is a `conv.page` with `reset`, and replaces what the app has. Every `conv.open` gets one, reason
  `opened`. Later ones, reason `replaced`, come when something shown is withdrawn or changes places, and when a slow
  connection has missed messages that the hub no longer holds. The other IDs stay. With `reset.joins: true` nothing has
  changed before the page's `start`: the app keeps what it has there, with its own `start` and `fromStart`, and replaces
  only the rest. So a change at the end doesn't cost the earlier pages. An app that doesn't know the mark replaces all, and
  can go on with that page's `start`. A `gen` is new when the hub has built the conversation anew: 30 s after the last
  look at it, after a hub restart, or when the file was cut or replaced.
- **`uid`** names an event for good, in every `gen`. The app finds the reader's place and the opened groups by it, and
  never merges by it. It is a hash, and an event without one goes by its ID.
- **Earlier messages** come by `conv.before`, back to the first one of the file, `fromStart: true`. Each request brings one
  page of up to 64 KiB, full unless the conversation starts there or reading takes over a second. It is empty, with
  `fromStart: true`, if only rows that show nothing were left. The hub holds about the last 1 MiB of the file and reads
  the rest again for each page, so an answer can take a moment: a tenth of a second for most, at most 10 s. Updates of
  the same conversation wait for it.
  - **A refusal** is `box_unavailable` or `box_failed`, as for `conv.open`, and `conv.fetch` has the same two. The page the
    app has stays, and the same request can be sent again.
- **A cut text** has `more`. While `more.writing` is true the text still grows, and its rest is there once it's finished.
  - **A text over 1 MiB** in the session file is kept only so far, for the hub's memory, and so is all of a diff. Its
    last line says that the rest is only in Claude Code's own file, and `conv.fetch` ends there. A message still shown
    from the live output may be longer, and gets this end when the file's row takes its place.
- **`liveness`** has state `none` while there is nothing yet, else `live`, and reason `limited` while the agent prints
  too much to show live: until its turn ends, only what the file has is shown. Whether the agent still runs is in the
  list only, as its `conv.liveness`.
- **A subagent's own conversation** is read from its file, as an old conversation is: `conv.open` with `m` `local` and the
  key `claude/<session>/<agent id>`, for a host agent too. The ID is a task's `id` in `background`, or `agentId` of the
  result of the step that started it. The result of one that was interrupted doesn't name it in Claude Code's file, so for a
  host agent the hub adds that from the file beside the subagent's (`toolUseId`). It follows the file while the subagent writes. A page of its end, and
  `conv.events` with what it wrote since, have `subagent: {type?, desc?, nested?}`, from the file beside it that says
  what it was started as; `nested` if another subagent started it. Without a file the page is empty and its `stream.gen`
  is `""`: it's about to be written, or gone.
  Its first `user` event is the task, and every other is the agent's, too, never the user's.
- **An old conversation of Antigravity's** (`m` is `local`, the key `agy/<session>`) comes in this way too, as it's a
  database and no file of rows. The hub reads it itself, with `local` linked or not, and looks for changes once a
  second. `liveness` is `none` with the reason `unwatched`. If it can't be read the refusal is `coordinator`, as for others
  of this computer's, and the page still comes once it can. A step that wasn't finished shows as running while a terminal
  has the conversation open, and also after one that was killed.
- **Only for the conversation this connection has open:** a `conv.before` or `conv.fetch` for another one, or for a page
  that was replaced, is `not_found`.
- **Refusals of `conv.open`:** `not_found`; `queue_full` when eight conversations are being read; `box_unavailable` with
  the box's status as `detail.reason`; `box_failed` with reason `unread` when the file can't be read. After the last two
  the conversation stays open, and its page comes, without `re`, as soon as the hub can read it.
  `not_found`, `queue_full` and `rate_limited` can pass by themselves: while the conversation is on screen the app
  asks again, after 1 s, then twice as long each time, up to 30 s. The others it doesn't repeat.
- **No agent messages (`channel`, `peerChat`, `chat.peerRefs`).** The box writes its own transcript, so an ID in it proves
  nothing.
- **`mid?: true`** on a `user` event: the harness took the message while a turn ran, so it starts no turn. Claude Code's
  file says so (a `queued_command` attachment). Codex's rows don't, and Antigravity takes a message only between turns,
  so neither marks any. Without it the message counts as one that starts a turn.
- **`from` says a message isn't all the user's:** `from?: { agent?: string; name?: string; event?: string; mixed?: true }` on a `user` event. What one
  agent sends another, or starts one with, is a prompt like the user's own in Claude Code's file. noclip puts a line above
  it that begins `[noclip] ` and says that the message is every line that starts with `>`, and marks every line of the
  agent's text with `> `, so that nothing in it reads as noclip's or the user's. The hub marks the event from its records
  of who sent each prompt. A text with a line that begins `[noclip] ` it marks whatever the records say, unless it is
  exactly what the user sent. `agent` and `name` are there when the whole row is one agent's: `name` is what noclip's line called the agent
  when it was said, so a later rename leaves it, and `text` is what the agent wrote, without that line and the marks. It is empty on a row the hub can't tell about, and has `mixed` where that row stands for several prompts. Without `from` the message is the user's.
  - **With `event` the row is noclip's notice** about `agent`, which this one started: `ended`, `interrupted`, `error`,
    `stopped`, `cut_off` (it stopped in the middle of its work), `failed` (it didn't start) or `unknown` (nobody can tell
    whether it did). `text` is what that agent said, without noclip's line and marks: its last message, its error, or what
    a failed start printed. It is empty when there's nothing of that. See agent-messages.md, "The notice".
    `undelivered` says that a message this agent sent to `agent`, which may also be its starter, wasn't delivered. `text`
    is the start of that message.
  - **Antigravity's file doesn't say which rows noclip sent.** The hub finds a message's row by the first step or tool
    call that the process tells of after the write, or finds it when the turn ends. If a turn ended without any, as at
    an error, the row is the only one that came between this write and the next, with the words that were sent. Until
    then `from` is empty, and it stays so on a row that a terminal wrote. The `uid` changes to `promptUid` with it.
    The app folds the first such row after a message of its own that it still shows a copy of, and only that long.
- **One event for each prompt.** Claude Code joins the prompts that wait when a turn ends into one row. The hub gives
  each an event of its own, in the order sent, with its own `text`, `more` and `from`. Their `id`s are the row's first
  number and then 0, 1, 2 and so on. Each has the `uid` that it would have in a row of its own, so the one that
  `promptUid` names, live and from the file. If another event has that `uid` already, it has none: no `uid` is there
  twice.
  - The hub does this if its records know every prompt of the row, the row has exactly one text for each, and there are at
    most 48. Otherwise the row is one event with every line and the last prompt's `uid`, and a `from` with
    only `mixed` if any of it may not be the user's. A row with Claude Code's tags for a paste in it stays whole too, and so does one of more than
    1 MiB. Nothing else that the texts say changes where it is split or whom a part is from.
  - Only a new page (`reset`) ever has fewer events for a row. While the records can't be read, a row that was split
    stays split.
  - A hub from before this rule gave one event for such a row. A new hub's page has another `gen`, so it replaces the old
    one, and the two never stand side by side.
- **After a `/clear`** the agent has another `conv.key`, by `agents.delta`. No page or change of one conversation comes
  under the other's key: until the hub reads the new one it sends nothing, and answers `conv.before` and the like with
  `not_found`. The app opens the new key.
  - **`cleared: {at, before?}`** is on every whole page of a conversation that an agent began with a `/clear`, also on one
    read as an old conversation: when, in ms, and the key of the conversation before it, to be opened with `m` `local`.
    `before` is missing for a box's agent, whose files the hub can't read, and where the `/clear` was the first
    message, which leaves no file. The page's first event is the command itself, a `user` event with `source: "command"`.
  - **A subagent that runs over a `/clear`** goes on under the new session's key, and Claude Code writes the rest of its
    file there, from its next step on. Until then the hub answers for the new key with the part before. Then it sends a
    `conv.page` without `re` and with another `gen`, which has only the new part. Its `cleared.before` is the key of the
    part before. A subagent that began after the `/clear` has no `cleared`.
- History ends at a refused session move, and a reconnect gets the same end. The hub never sends `conv.moved` on a box's
  word; the move shows as `driver.reason: "session_moved"`.

**Budgets.** Sizes are of the whole frame as the hub encodes it (`web/shared/box-budget.ts`): Go's encoder spends six
bytes on `<`, `>`, `&` and two line separators, and text limits count that. §2.8's 250 B an agent and 400 B a delta
don't fit a box agent, whose real IDs alone come to more; these figures are this section's own.

**Hard limits.** The hub never passes one:

| What | Limit |
|---|---|
| `label`, `folder`, `model` and `effort`, `name` | 64, 256, 128, 64 B; no control character (Unicode's Cc); a longer one is refused. A folder's leading `/host` doesn't count |
| The list of `agent.models` | 32 KiB; a `value` or an effort 128 B, a `name` 64 B, a `description` 256 B; what doesn't fit is left out |
| The list of `agent.commands` | 64 KiB; a `name` or alias 256 B, 8 aliases, a `hint` 128 B, a `description` 200 B; entries that don't fit are left out from the end. Of Codex's list first the skills that have gone, the longest gone first; then skills lose their `description`; `compact` and `review` stay |
| One item of `questions`, its header and options included | 1,024 B. Over that, the options' descriptions go first, then the questions' text, the longest first; headers and labels stay while they fit. Where those of all don't, questions are left out from the end, counted in `moreParts`. Marked `clipped` |
| `questions` of one agent | 3,072 B; the rest are only counted in `moreQuestions` |
| `background.tasks` of one agent | 3,072 B; one that Claude Code lists is then only counted in `agents` or `commands`, and a subagent that the turn waits for not at all, which `unlisted` says |
| One `box.send.state` | 400 B |
| `driver.error` and `driver.original` | 512 B each |
| One `agents.snapshot`, `agents.page` or `agents.delta` | 65,536 B, half of what closes the socket (`internal/hub/api/outbound.go:45–89`) |

The hub bounds every other string of a record too, so one record never fills a page.

**Targets**, measured with IDs of real length, and gated by the load tests as §2.8's are:

| What | Target |
|---|---|
| A box in a snapshot; a delta of one box | ≤ 250 B; ≤ 400 B |
| A box agent | ≤ 600 B, or ≤ 1,536 B with the longest folder, name and `line2`, a starter and a loss |
| A delta of one box agent | ≤ 4.5 KiB with questions, and up to 3 KiB more with `background.tasks` |
| `presence` naming a box agent | ≤ 160 B (two IDs of this length don't fit §2.8's 120 B) |

**The whole list, in pages.** Every agent in every box is listed, ended ones included, until its box is deleted
(`docs/decisions.md`: "Every agent in every box, showing which ones need the user"). So the list has no fixed size, and
from protocol 3 any snapshot can come in pages, terminal agents and machines included:

- The first page is `agents.snapshot`, each later one `agents.page{epoch,v,machines?,boxes?,agents?,more?}`. Every page
  but the last has `more: true`. All carry one `epoch` and `v`: together they are the state at `v`.
- The hub copies that state at once, under its state lock, and sends the connection no `agents.delta` until the last page
  is queued; the deltas after `v` follow. Pages count against the 4 MiB outbound queue (§2.1), so a long list is queued
  as the socket drains.
- Pages take whole records: machines and boxes first, then agents whose run hasn't ended or whose turn is unknown, then
  ended ones. A record too big for a page is alone on one.
- Boxes are listed oldest first, by creation time and then ID, so a new one goes last and none moves.
- The app collects the pages aside, and replaces its lists and saves `(epoch, v)` when the page without `more` arrives. A
  closed socket or a new `agents.snapshot` drops what it collected.
- A change too big for one delta, or more than 1 MiB of deltas owed, sends the list instead, in pages: a client that
  stays connected holds what a new one gets.

- **Catching up** sends a snapshot instead of deltas once the deltas owed are bigger than it, and than 65,536 B.
- Status and question changes go out at once, as §2.8 has for an Ask; other changes are coalesced to one delta a second
  per agent.

**Deletion.** Where `welcome.boxes.delete` is true, the app asks before sending `box.delete{box}` over a live
connection. Host cannot be deleted. `ok` means the hub recorded `deleting` or finished deleting the box
while this request waited. Its agents disappear as soon as deletion starts.
The hub removes settings, proves unit exit, removes output, journals, runtime and home, then deletes the records
in one transaction. It resumes after restart. A failure keeps the phase and reports `deletion{why,left}`
with the reason and paths that may remain. Retry with the same request. Only after `delete_files` can the user
choose `leave:true` to leave those folders after a fresh stop check. The other reasons are `delete_stop` and
`delete_records`. Success sends `boxRemove:[id]` in the agents delta. A later send is refused with `not_found`.
This leaves system logs, old database copies (`hub.db.pre-N`), snoozed summaries and already delivered copies.

**Not here, and how each is added:**
- **Discarding output** (after the trial): each of `loss.stdout` and `loss.stderr` is the span of bytes given up, from
  `from` to `to` as decimal strings, `to` null when the end is unknown, and whether the stream is damaged. `loss.id` binds
  those exact spans, so a changed span needs a new consent, even for an equal count. A repeat of a recorded discard gets
  `ok`, after a replacement too. It works while the box is recovering.
- **Approvals from a box:** the hub refuses each request for permission (above).

## 3. Pairing and auth

### 3.1 Pairing

1. **Mint a code.** `noclip pair` asks `serve` over the admin socket.
   - `serve` mints an 8-character code from `23456789ABCDEFGHJKMNPQRSTWXYZ` (ux §4.4).
   - It replaces any pending row with `{code_mac, expires_at: now+10 min, tries_left: 5}`.
   - It returns the code. The CLI prints it with a QR of the public URL; the QR holds no secret.
2. **Make a key.** The client calls
   `crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"}, false, ["sign"])` and keeps the
   `CryptoKeyPair` in IndexedDB `cred`. It exports only the public key, as SPKI.
3. **Claim.** `POST /v1/pair`, with `Content-Type: application/json` and
   `{"code":"K7QF-3MZD","name":"Sam's iPhone","publicKey":"<b64url SPKI>"}`.
4. **Check,** in one transaction:
   1. Normalise the code: upper-case it and keep only alphabet characters. Not exactly 8 characters
      → `400 {code:"bad_code"}`, costing no try.
   2. No row, or past `expires_at` → `410 {code:"expired"}`.
   3. MAC mismatch (constant-time compare) → decrement `tries_left`. While tries remain, reply
      `401 {code:"wrong_code"}`. At 0, delete the row and reply `429 {code:"exhausted"}`.
   4. Match → delete the row; require a P-256 SPKI; sanitise the name (1–64 chars, no control,
      format or line-separator characters); insert `devices` and `notify_rules`.
   5. Reply `200 {deviceId, hubId, vapidKey}`.
5. **Rate limit.** At most 10 `POST /v1/pair` per minute, hub-wide.

### 3.2 WebSocket authentication

The client must authenticate within 10 s of `hello`. The hub sends an explicit 4400
(`auth timeout`) close before terminating a silent connection, so the client retries;
only an unknown device or an invalid signature sends it to Pairing with 4401.

**What is signed.** The client signs with `{name:"ECDSA",hash:"SHA-256"}` over the UTF-8 of
`"hub-ws-auth-v1\n" + hubId + "\n" + origin + "\n" + nonce + "\n" + deviceId`:
- **`origin`:** `location.origin` on the client. The hub uses the request's `Origin` header, which
  has already passed §3.3, so dev loopback works too.
- **`nonce`:** the base64url string from `hello`, fresh per connection and held only by it.
- **Signature format:** WebCrypto returns IEEE P1363 `r||s`, 64 bytes, **not DER**. The hub rejects
  any other length, splits it into two 32-byte big-endian integers, and calls
  `ecdsa.Verify(pub, sha256(msg), r, s)`.

`hello` is written straight after the 101 response, in the same flight, so the challenge costs no
extra round trip.

**Why a keypair:**
- **A bearer token** leaks to any XSS or storage copy, and then works from anywhere on the tailnet.
- **WebAuthn** needs a user-verification prompt per reconnect, which breaks background resume on
  iOS. Synced passkeys also blur what "this device" means.
- **A WebCrypto key** needs no gesture and no extra round trip. Even XSS can only *use* it while the
  page runs, never export it.

**Binding and revocation.** The socket is the session; nothing outlives it.
- **On auth,** the hub verifies the signature against `devices`: a missing device or a bad
  signature closes with 4401, a revoked device with 4403. It then registers the socket **under the
  revocation mutex** and re-checks `revoked_at` after registering, so a revocation can't slip in
  between. `last_seen_at` is updated at most every 5 min.
- **Revocation** (`devices.revoke` or the admin socket) holds the same mutex:
  1. one transaction sets `revoked_at` and deletes the device's subscriptions;
  2. every registered socket of that device closes with 4403.

### 3.3 Host, Origin, CSRF, headers

- **`Host`:** must be the host of `noclip.toml public_url` (e.g. `<name>.<tailnet>.ts.net`) or a loopback
  form. Anything else gets 421 before routing, which defeats DNS rebinding.
- **`Origin`:** on `GET /v1/ws` and `POST /v1/pair` it must equal `public_url`'s origin, else 403.
  Loopback origins are allowed only with `dev = true`. This stops cross-site WebSocket hijacking,
  and a forged page also lacks the key.
- **CSRF:** there is no ambient credential (no cookies, no basic auth), so a cross-site request
  carries nothing. `/v1/pair` also requires the JSON content type, which forces a preflight that is
  never answered with CORS.
- **Headers on every response:**
  - `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'`;
  - `X-Content-Type-Options: nosniff`;
  - `Referrer-Policy: no-referrer`;
  - `Cache-Control: no-store` on `/v1/*`.

### 3.4 What Tailscale serve gives, and what we still own

| Tailscale serve provides | We still need |
|---|---|
| TLS with a valid `*.ts.net` certificate | A device credential: tailnet membership is not authorization (shared nodes, other users, a compromised peer) |
| Only tailnet peers reach the HTTPS name | A 0600 Unix socket in a parent that is not group- or world-writable, preventing other local accounts connecting directly |
| Stripped client-supplied `Tailscale-User-*` headers; verified identity on remote untagged devices | A non-empty `tailscale_logins` allowlist on every request; Unix listen and an `https://` public URL are required at startup |
| — | Host and Origin checks, pairing limits, the 0600 secrets file, CSP, an admin socket checked with `SO_PEERCRED` |
| — | Funnel must stay off. The hub can't detect it, though device auth still holds if it is on. |

Serve sends `Host: localhost`, which passes the existing loopback Host check, and
`X-Forwarded-Host`/`X-Forwarded-Proto`/`X-Forwarded-For` describe the public name,
HTTPS and client tailnet IP. The browser's Origin remains the public HTTPS origin.
Identity headers are absent for same-machine requests (all local accounts) and tagged
devices, which therefore receive the login-check 403. See [deployment](../build.md#deploy-behind-tailscale-serve)
for the measured 1.104.5 behavior and configuration. The Lit app checks secure context
before opening storage, transport or a service worker, including in mock mode.

## 4. Web Push

### 4.1 VAPID, encryption, delivery

**VAPID.**
- **Key:** an ES256 key from the secrets file.
- **JWT:** `{aud: <push service origin>, exp: now+12h, sub: noclip.toml push_subject}`. `sub` must be a
  real `mailto:` or `https:` value, because Apple rejects placeholders; the hub warns at start if it
  is unset. The JWT is cached per `aud` for 11 h.
- **Header:** `Authorization: vapid t=<jwt>, k=<vapidKey>`.

**Encryption.** RFC 8291 `aes128gcm`, on the standard library (`crypto/ecdh` P-256, `crypto/hkdf`,
AES-GCM): `rs = 4096`, one record, delimiter `0x02`. The RFC 8291 Appendix A vector must reproduce
byte for byte.

**Headers.**

| Header | Value |
|---|---|
| `TTL` | 21600 (6 h); 3600 for `finished` |
| `Urgency` | `high` for needs_you, reminder and summary (Android defers anything lower); `normal` for finished |
| `Topic` | `base64url(sha256("agent:"+m+":"+term))[:24]`; `summary` uses `"summary"` |

`Topic` is the push service's collapse key: an undelivered older push for the agent is replaced.
Apple requires a length ≤ 32 that isn't ≡ 1 mod 4; 24 qualifies.

**Responses.**

| Response | Action |
|---|---|
| 201 | set `last_ok_at`, reset `fail_count` |
| 404, 410 | delete the subscription |
| 413 | resend once without `ask` |
| 429, 5xx | one retry after `Retry-After` (default 30 s, max 2 min), then `fail_count++` |
| other 4xx | `fail_count++` |

**Pruning.**
- **On failures:** a subscription is deleted at `fail_count ≥ 5`, but only if another subscription
  on the same push-service origin got a 201 in that round. A provider outage then deletes nothing.
- **Superseded endpoints:** `replaces` names the endpoint the device used before, and the hub drops
  it (collie issue #104). The SW's `pushsubscriptionchange` stores the new subscription in
  IndexedDB, and the app sends it on its next connect.
- **Old VAPID keys:** at load, subscriptions whose `vapid_sha` isn't current are deleted.

### 4.2 Payload

Plaintext JSON, ≤ 3,800 bytes. The 4096-byte record leaves 3,993 bytes after the 86-byte header,
the 16-byte tag and the delimiter.

```json
{"v":1,"type":"needs_you","tag":"agent:devbox:t7","title":"api-refactor needs approval",
 "body":"Bash: rm -rf build/ && make · devbox","url":"/a/devbox/t7?s=claude%2F0b5f…&d=dlg_7kq2…",
 "agent":{"m":"devbox","term":"t7","key":"claude/0b5f…"},
 "ask":{"id":"dlg_7kq2…","hash":"9f1c…","kind":"permission","title":"Bash command","subject":"rm -rf build/ && make",
        "question":"Do you want to proceed?","options":[{"n":"1","label":"Yes","role":"approve","def":true},…],"asOf":…},
 "badge":2,"resolved":["agent:devbox:t3"],"ts":…}
```

**Fields.**
- **`type`:** `needs_you | reminder | finished | error | unreachable | summary`.
- **`title` and `body`:** use the ux §9 wording. The body is at most 120 characters.
- **`badge`:** the *Needs you* count.
- **`resolved`:** up to 20 tags of agents whose latest push asked for you (`needs_you`, `reminder`,
  `chat_question`) and who no longer need you, the newest first; the SW closes their notifications.
  A `finished` or `error` notification stays until it is opened or dismissed.

**`ask`.**
- **Budget:** at most 2,048 bytes, filled in priority order:
  1. ids, hash, kind and options;
  2. `title`;
  3. `question`;
  4. `subject`, cut with `…`.
- **If it doesn't fit:** drop `ask` and set `askDropped:true`; the card waits for the hub (ux
  §4.6).
- **With `show_text` off:** no `ask`, the body is only "devbox · Claude Code", and the title reads
  "‹name› needs you".

**No silent "clear" pushes:** iOS must show every push, so clearing rides on `resolved` and on app
open.

### 4.3 When to push, dedup, presence

| Kind | Episode | Fires when |
|---|---|---|
| `needs_you` | `b<block_seq>`: one per blocked period, across dialog-id changes | still blocked with the same `block_seq` 20 s after entering it |
| `reminder` | the same `b<block_seq>` | still blocked 15 min after the `needs_you` decision; ignores presence |
| `finished` | `c<completionSeq>`, or `s<state_change_seq>` when null | a turn that began ≥ 60 s before it settled (`turnStartedAt` seen by this hub process) is still idle or done 20 s later |
| `unreachable` | `u<down_since>` | a machine has been `down` for 5 min |
| errors | — | nothing on herdr 0.9.5, which has no `error` status |

**Box and host agents** are pushed from the hub's records. One that another agent started
(`startedBy`) gets no push, though the badge counts it as the app's *Needs you* does, and one the hub doesn't see now waits. `needs_you`:
status `blocked` for 20 s; the episode is the question that began the blocked period, which lasts while
a question seen in it is still open, and is kept in `notify_questions` so that a restart of the hub
neither repeats it nor loses one that was never pushed. The body is the box and the harness, or with
message text shown the question's first 120 characters; the tap opens the conversation.

`finished`: the completion count went up, no turn is open, no subagent runs and 20 s have passed;
a command still running is named in the body. Turns under 1 min send none; one that no look saw open
counts from the look before. A turn that took in a message of the user's is pushed 20 s after it
ends, also while turns that others started follow it; another message of the user's holds it until
that turn ends. One that only an agent's message or a background task started waits while any agent
this one started, directly or further down, works, and one push covers all that waited; an agent
that waits for an answer doesn't hold it. An Interrupt or Stop sends none, also for what was still
waiting, and nor does a box that stops while a push is held back. Nor does a turn that ends with a
question, also not once it's answered: that one's push is `needs_you`.
`error`, under the Errors setting: an error result, or a run that ended inside a turn while its box
kept running. The first reads "‹name› hit an error", as the agent still takes messages; one whose
process has ended reads "‹name› stopped with an error". It doesn't wait for turns that others start.
After one, an error result is silent until a turn succeeds or the user writes. `notify_turns` keeps
what was dealt with: an agent met for the first time is taken as it stands, and a turn that ended
while the hub was off sends one push. Turns of an earlier run aren't read.

A box or the host that stops without a Stop, with agents in the middle of a turn, is one `error` push,
"Host stopped" or "Box web stopped", "3 agents were working", and none per agent: 20 s after its run
ended as `exited` or `replacement`, unless the user has stopped the box or started or resumed an agent
there since. A hub restart alone sends nothing; a reboot sends one once the hub has found the box gone,
however long the computer was off. The push is given up an hour after that finding, so that an old
record is never pushed: at an upgrade, or once its row in `notifications` is deleted. A turn that began
and was cut while the hub was off isn't counted.

**At fire time:**
1. **Transaction 1** does `INSERT OR IGNORE` with `result='pending'`. If nothing was inserted, the
   episode was already decided (even before a restart), so stop.
2. **Presence.** If any connection has non-stale `visible && active` presence on this agent, set
   `suppressed` and stop. When that presence later ends (route change, hidden, inactive, stale or
   disconnect) while the same episode is still blocked, the row moves to `pending` and steps 3–5
   run. Reminders skip this step.
3. **Per device:** skip it if its rule for this kind is off. If it is snoozed, increment
   `snoozed_n` and add the name. Otherwise queue a push to each of its subscriptions.
4. **Transaction 2** commits those counters, **then** the pushes are sent. A crash in between loses
   them, which is the right side of at-most-once here.
5. **Transaction 3** records `sent`, `snoozed`, `disabled` or `failed`, and `pushed`.

**Summary.**
- **Bursts:** per device, when a third push would go within 10 s of the first, it and any later ones
  in that window become one `summary`, sent when the window closes. It reads "3 agents need you",
  or "3 agents have news" if one of them isn't a question, the body lists the names, and `resolved` lists the tags it covers.
- **Snooze:** a snooze that ends with `snoozed_n > 0` sends one summary and resets the counters.

## 5. Hub ↔ coordinator protocol 3

**Wire format.** Newline-delimited `proto.Request` and `proto.Frame`, concurrent requests,
`stream`, `seq` and `done`, cancellation, and an 8 MiB `MaxFrame`. Both sides share typed
parameters and results in `internal/coordapi`.

### 5.1 Versioning and process rules

**`proto.Version` is 3.** The hub sends `hello` with `{"protocols":[3]}`; a coordinator that
speaks none of the offered versions answers `incompatible_protocol`. `hello` returns:

```json
{"build_id":"…","protocol":3,"herdr":{…},"parsers":{"claude":"…","codex":"…"},"profiles":"…","arch":"linux/amd64"}
```

**Version checks.**
- **Build:** the hub embeds linux/amd64 and linux/arm64 coordinators built from its own commit.
  Content addressing makes an equal `build_id` imply matching parsers and profiles.
- **Protocol:** the hub also refuses `protocol ≠ 3`, and treats an `incompatible_protocol` answer
  the same way: the machine is `incompatible` and is never marked up. Version 3 relays agent text
  attachments chunk by chunk, so a hub and coordinator from either side of that change refuse each
  other, including with a single coordinator override whose hash the transport accepts.
- **herdr:** a herdr `protocol ≠ 22` marks the machine `incompatible`.
- **Bootstrap:** accepts `Linux x86_64` and `Linux aarch64`.

**Process rules.**
- **Signals:** the coordinator ignores `SIGPIPE` and `SIGHUP`, so an `input.send` already typing
  can finish after the channel drops.
- **Local close:** for `local`, `transport.Close` closes stdin, waits up to 12 s, and only then
  SIGKILLs the group.
- **Hub shutdown:** waits up to 12 s for lanes in `sending`.

### 5.2 Methods

| Method | v1 | current (3) |
|---|---|---|
| `hello`, `cancel` | ✓ | `hello` extended |
| `herdr.call`, `herdr.watch`, `file.tail` | ✓ | **only with `--debug`**, which the hub passes only in tests; otherwise `forbidden`. They expose raw herdr output and can mutate. |
| `agents.watch`, `agents.check_screen`, `agents.process` | — | §5.3 |
| `screen.read`, `screen.watch` | — | §5.4 |
| `input.send`, `input.verify` | — | §5.5 |
| `transcript.open` | — | `te §4.4`, but takes `{terminal?, agent?, key?, parent?}`: `terminal` is resolved to a pane for discovery. The hub passes `terminal` when `Agent.conv.key == key`, else just `key` (an ended sighting). |
| `transcript.read`, `.fetch`, `.watch` | — | exactly `te §4.4` |
| `transcript.summaries` | — | §5.6 |

**Addressing by terminal.**
- **Coordinator methods take `terminal`,** never `pane_id`, which moves.
- **Resolution:** the coordinator maps terminal → pane through `agent.list` at the start of each
  operation. An unknown terminal is `terminal_not_found`.
- **No lasting state:** in-process maps tied to a running stream are allowed; nothing outlives the
  channel.

### 5.3 `agents.watch` and Ask detection

**Stream.** First `{"type":"snapshot","agents":[CAgent…]}`. Then
`{"type":"agent","agent":CAgent}`, the full record on any change, and
`{"type":"gone","terminal":"t7"}`.

```json
CAgent = {"terminal":"t7","pane":"w1:p3","agent":"claude","label":"api-refactor","title":"Fix flaky auth test",
  "cwd":"/home/u/src/api","status":"blocked","stateSeq":41,"completionSeq":12,"ready":true,"scrolled":false,
  "conv":{"key":"claude/0b5f…","liveness":"live","pid":12345},"dialog":Dialog|null,"line2":{"text":"…","src":"step"}|null}
```

**Field sources.**

| Field | herdr source |
|---|---|
| `stateSeq` | `AgentInfo.state_change_seq` |
| `completionSeq` | `AgentInfo.completion_seq` |
| `title` | `terminal_title_stripped`, else `title` |
| `label` | `PaneInfo.label`, else `AgentInfo.name` |
| `ready` | `interactive_ready` |
| `scrolled` | `PaneInfo.scroll.offset_from_bottom > 0` |

**Subscriptions and reconciliation.**
- **Lifecycle events:** `pane.created`, `pane.closed`, `pane.moved`, `pane.updated` and
  `pane.agent_detected`. On `pane.moved` the pane id changes, so the status subscription is redone
  at once.
- **Status:** one `pane.agent_status_changed` subscription per pane.
- **Enrichment:** status events carry no sequence numbers, so each one triggers an `agent.list`.
- **Reconciliation:** a full `agent.list` and `pane.list` every 10 s catches missed events.

**Discovery and `line2`.**
- **Discovery** (`te §3.6`, `pane.process_info`) runs when an agent appears, on every status change,
  and every 5 s. It fills `conv`. A new key is just a changed `conv.key`, which the hub treats as a
  move.
- The watch can also carry `process{boot,pid,start}`, even before `conv` is available. This
  identifies the foreground process using the same selection as hook attribution.
  `agents.process{terminal}` reads that identity again before the hub writes an override.
  The hub compares the result with the watch and applies overrides only to that process.
- **`line2`** is the newest `call` title while working, else the first line of the newest `text`.
  It is read on status change, and every 2 s while working if the file grew. It is cut
  to 120 characters.

**Ask detection** runs on the coordinator: it already reads the screen for `input.send`, screen text
stays on the machine unless viewed.
- **When:** on a change into `blocked`, the coordinator reads the screen (§5.4) and runs the profile,
  retrying up to 3 times in 1 s if the read fails.
- **While blocked:** it re-reads every 1 s and emits when `dialog.hash` or `dialog.exact` changes.
- When a hold ends, `agents.check_screen{terminal,id}` asks the running watch to publish a fresh
  read even if the screen is unchanged. The watch echoes the hold ID in `screenCheck`.
  It sets `screenClear` when the live, unscrolled screen shows a composer with no dialog and
  herdr reports a non-blocked running or idle agent. Reads continue until that evidence arrives.
- **`dialog` is never null while blocked:**

  | Situation | `dialog` |
  |---|---|
  | no dialog region found | `{Parsed:false, Hash: Analysis.Stable, Exact: full-screen hash}` |
  | the screen is unreadable | `{Parsed:false, Hash:"", Exact:""}` |
  | not blocked | `null` |

- **`callId`:** the newest `call` in the live stream without a `result`, when exactly one exists.

**Episode minting** happens on the hub, in one function: `state.ObserveDialog(m, term, status,
stateSeq, dialog)`. It is called for every `agent` frame and for every `input.send` reply that
carries `next`.
- **Not blocked, or `gone`:** close every open ask of the agent.
- **Blocked:** find the open ask with `(stateSeq, dialog.Hash)`, or insert a new `dlg_`, and close
  every other open ask of the agent.
- **Closed or spent ids** are never reopened. A recurring `(stateSeq, hash)` gets a new id, which
  the partial unique index allows.
- **`Agent.ask`** always shows the result.

**Profiles** live in `internal/screen/profile`: pure functions, one per kind (`claude`, `codex`,
`generic`).

```go
type Profile interface {
	Name() string
	Analyze(s screen.Text) Analysis           // s: live rows
	PasteMatches(text string, p Paste) bool   // §5.5 read-back
	PasteMode() (bracketed bool, threshold int)
}
type Analysis struct {
	Stable string; Volatile []int // stable hash = rows with Volatile rows replaced by ""
	Dialog *Dialog; Input Input
}
type Dialog struct {
	Parsed bool; Kind, Title, Subject, Question string
	Options []Option; FooterKeys []string; Multi *[2]int
	Hash  string // dialog rows with the pointer column blanked: pointer moves don't change it
	Exact string // dialog rows as shown
	Rows  [2]int; Walk, Enter bool // Walk: no keys, answer by arrows; Enter: a digit selects, Enter commits
}
type Option struct{ N, Key, Label, Hint, Role string; Def, NeedsText, Pointer bool }
type Input struct{ Found, Empty bool; Text string; Rows [2]int; Paste *Paste } // Text never leaves the machine
type Paste struct{ Lines, Chars int } // a placeholder in the input box
```

**Volatile rows** are ignored by the stable hash; a test asserts that no dialog row is ever
volatile:
- **Claude:** the spinner and status row (`^[✻✶✳✢·*] \S+… \(`), the footer under the input box, and
  the input box rows.
- **Codex:** the `Working (…s • esc to interrupt)` row, the footer and status line, and the composer
  rows.
- **generic:** none.

**Hashes** cover the screen text and never leave the machine as text.

**Fixtures.**
- **Format:** `testdata/collie/<agent>/<case>.txt` (screen captures adapted from Collie, MIT,
  see [fixture credits](../../testdata/collie/README.md)) plus an `.analysis.json` golden.
- **Cases:** every row of ux §6.2; a spinner tick; a moved pointer; empty, drafted and
  paste-placeholder input boxes.
- **Versioning:** any profile change bumps `profiles`.

### 5.4 Screen reads

**Methods.**
- **`screen.read{terminal}`** returns a `CFrame`.
- **`screen.watch{terminal, intervalMs ≥ 250}`** streams a `CFrame` whenever the full-screen hash
  changes.

**The live-screen read** is used by every method, `input.send` included:
1. Call `pane.get` and check `scroll`. This is cached for at most 1 s within one stream.
2. **Pane at the bottom** (`offset_from_bottom == 0`): read
   `pane.read{source:"visible", format:"ansi", strip_ansi:false}`.
3. **Pane scrolled:** read with `source:"recent"` and `lines = viewport_rows`, **never more**.
   `visible` follows the operator's scroll, while `recent` ends at the live screen (collie
   `HERDR_API.md`). Profiles tolerate one extra scrollback row on top.

Integration tests cover a scrolled shell pane, and SGR escapes coming back.

**From the read to a frame.**
- **Hashes and runs come from that one read,** with the text derived by stripping escapes.
- **ANSI parsing:** the parser keeps SGR (16, 256 and truecolor; bold, dim, italic, underline,
  reverse, strike) and drops all other CSI, OSC and DCS sequences. Widths come from an embedded East
  Asian Width table.
- **Runs:** after `Analyze`, each row is split back into runs, so columns hold.

```json
CFrame = {"terminal":"t7","hash":"…","stable":"…","dialogExact":"…"|"","scrolled":false,"at":…,"styles":[…],
  "lines":[[["text",0]]],"rowHashes":["…"],"analysis":{"dialog":Dialog|null,"input":{"found":true,"empty":true}}}
```

**Where each step runs.**
- **Conversion runs on the coordinator.** It is simple on run text but fragile on ANSI bytes, and
  the profile needs the same read.
- **Diffing runs on the hub** (§2.4), using `rowHashes` (16 hex characters each). The hub strips
  `rowHashes` and `analysis` before sending to clients.

### 5.5 `input.send` and `input.verify`: atomic on the machine

```json
{"terminal":"t7","sendId":"s4411","op":"text"|"ask"|"keys"|"raw"|"interrupt","agent":"claude",
 "conv":{"key":"claude/0b5f…","after":"18734:0"|null,
         "receipts":[{"id":"19200:0","sha":"<textSha hex>","own":true},…],
         "allow":[{"after":"18734:0"|null,"sha":"<textSha hex>"},…]},
 "dialog":{"blockSeq":41,"hash":"…"},"exact":"…","stable":"…",
 "text":"…","confirmMoved":true,"submit":true,"keys":["Down"],"count":3,"option":"2"}
```

The fields present depend on `op`, as in §2.5. The hub translates a dialog id into `blockSeq` and
`hash` through the `asks` row. The coordinator re-validates the characters (§2.5).

**The lock.** The coordinator takes a **machine-wide lock per terminal**:
- **Lock file:** `flock(LOCK_EX)` on
  `$XDG_RUNTIME_DIR/noclip/locks/term-<hex(sha256(socket path + terminal))[:16]>.lock`, falling back to
  `~/.cache/noclip/locks`.
- **Acquiring:** polled with `LOCK_NB` every 50 ms for up to 3 s, else `failed/lock_timeout`.
- **Holding:** from step 1 until the reply.

So a coordinator still finishing after its channel dropped, its replacement, and one started by a
stale hub can't interleave typing.

1. **Resolve** terminal → pane, then call `agent.list`:
   - the terminal is missing → `refused/agent_gone`;
   - `agent` differs from the pane's → `refused/session_changed`.
2. **Read** the live screen once (§5.4) and run `Analyze`.
3. **Check the aim.** Nothing has been typed yet. Steps 1–3 share a 5 s budget; past it the result is
   `failed/timeout_before_typing`. Cancellation is checked again immediately before the first byte.

   | op | Checks in order → refusal |
   |---|---|
   | `text` | `conv.key` ≠ the live discovered key → `session_changed`. `status == working` → **`busy`**, with `completionSeq`. A dialog on screen → `dialog_open`. No input box → `screen_changed`; a non-empty one → `input_busy`. A missing anchor, more than 16 prompts after `conv.after`, or a later prompt left unmatched by `receipts` and `allow` (§2.6) → `conversation_moved`. When available, details include the offending prompts and the latest prompt ID. A confirmed retry skips this check and still uses the pre-send prompts to distinguish an echo from an older prompt. |
   | `ask` | no dialog → `dialog_gone`. `stateSeq ≠ blockSeq` or `Dialog.Hash ≠ hash` → `dialog_changed`. Option `n` absent → `dialog_changed`. `NeedsText` requires text, Claude and a parsed single-choice question; all other field kinds → `not_supported`. Text on an ordinary option → `not_supported`. |
   | `keys` | with `exact`: no dialog, or `Dialog.Exact ≠ exact` → `screen_changed`. With `stable`: a dialog → `dialog_open`; `Analysis.Stable ≠ stable` → `screen_changed`. |
   | `raw` | a dialog → `dialog_open`. `Analysis.Stable ≠ stable` → `screen_changed`. |
   | `interrupt` | `conv.key` given and ≠ the live key → `session_changed` |

4. **Act.** From the first byte written, the operation **runs to completion under its own 10 s
   deadline**, ignoring cancellation and a closed stdin. Stopping halfway would strand text in the
   box.
   - **`text`:**
     1. **Type.** If `PasteMode` is bracketed and the text contains `\n` or exceeds the threshold
        (Claude: 800 bytes), send `ESC[200~` + text + `ESC[201~` in one `pane.send_text`.
        Otherwise send it bare. Never chunk (collie ADR 0010).
     2. **Read back** every 50 ms for up to 1.5 s. Accept when the input box text (whitespace
        normalised, wrapped rows joined) equals ours, or when `PasteMatches(text, Input.Paste)`.
        - Claude's `[Pasted text #N( +M lines)?]` matches when M equals `count("\n")` (no suffix
          means 0) and any literal fragment beside it occurs in our text.
        - Codex's `[Pasted Content N chars]` matches when N equals `utf8.RuneCountInString(text)`.

        If neither holds, the result is `unconfirmed/not_echoed`, **and Enter is not sent**.
     3. **Submit** with `send_keys ["Enter"]`.
     4. **Confirm** every 100 ms for up to 3 s. The box must be empty, **and** the status must be
        `working` or `PromptShas` must show a new prompt with our sha. That gives `delivered`
        (with `promptId` if seen); otherwise `unconfirmed/not_submitted`.
   - **Typed `ask`** (Collie ADR 0113 / ASK_FIELD_NOTES.md, MIT):
     1. Bind the initial field value to the phone's dialog id, block sequence and hash. Refuse
        clipped desk values. Receipt identity retains the question, ordinary options and footer,
        excluding field contents and the editor hint; recheck pane, agent and sequence on each read.
     2. Empty, unmarked field: send its digit once. Filled or empty marked (`✔`) field: one verified arrow per fresh read toward
        the field, at most 12; never send its digit. Verify pointer/focus and unchanged desk text.
     3. Clear only that exact seen value: `ctrl+u ctrl+k`, read each round, require deletion-only
        progress, at most 26 rounds. Re-read to prove focus and emptiness before typing.
     4. Paste once. Re-read to prove exact reconstructed text (no whitespace normalization or paste
        summaries), then read again and verify focus/text/identity before the committing Enter.
        Refuse ambiguous whitespace/placeholders, over-wide tokens, grammar-like fragments and
        answers over 20 conservative visual rows before any byte. After every key/paste, require
        two consecutive matching reads (at most 1.5 s). A partial paste prefix may keep drawing.
     5. Use the ordinary Ask close/next-dialog receipt below. Every failed check stops immediately.
        These reasons are `refused` only before any byte; after arrows/clear/type they are
        `unconfirmed`, and the episode is spent. No automatic retry.
   - **Ordinary `ask`:**
     1. **If the option prints a key:** `send_keys [Key]`, plus `"Enter"` if `Dialog.Enter`.
     2. **If `Walk`:** send `Up` or `Down` × the distance in one call, then read back. The pointer
        must be on the target with `Hash` unchanged, else the result is `mismatch`. Then send
        `Enter`.
     3. **Wait** up to 3 s for the dialog to close or its hash to change: `delivered{next?: Dialog,
        stateSeq}`, else `unconfirmed`.
   - **`keys`:** `send_keys` with the key repeated `count` times. After 150 ms, read the screen; the
     reply carries the `CFrame`.
   - **`raw`:** `send_text` with the line, then `["Enter"]` if `submit`. The reply carries the
     `CFrame`.
   - **`interrupt`:** `send_keys [key]`.
5. **Reply**
   `{"outcome":"delivered"|"refused"|"busy"|"mismatch"|"unconfirmed"|"failed","reason"?,"detail"?,"completionSeq"?,"next"?,"frame"?}`.
   A herdr error before the first byte is `failed/herdr_error`; after it, `unconfirmed`.

**Paste details.** The Codex placeholder wording and threshold, and Claude's 800-byte threshold,
are pinned by profile fixtures captured from the real agents.

**`PromptShas`** lives in `internal/transcript/conv`: `PromptShas(stream, after) → []{ID, Sha}`.
- **What it reads:** rows decoded in full, classified as in `te §2` (including paste
  unwrapping). It keeps only `user{source:"prompt"}` events after `after`.
- **What it returns:** `Sha = sha256(coordapi.Normalize(text))`, never the text.
- **Goldens:** multi-line and pasted prompts for both agents, each asserting the sha equals the sha
  of the string we sent.

**`input.verify`** takes `{terminal, conv:{key, after}, sha, exclude:[promptIds]}` and returns
`{found, promptId?}`. In `exclude` the hub passes the `prompt_id`s already recorded for this
conversation. It is used in §7.2.

### 5.6 `transcript.summaries`

- **Request:** `{keys:[…]}`, at most 32 keys.
- **Reply:** `{items:[{key, firstPrompt, prompts, lastTs, state:"ok"|"missing"}]}`.
- **`firstPrompt`:** the first `user{prompt}`, cut to 160 characters.
- **`prompts`:** the number of `user{prompt}` events; a file over 64 MiB gives `-1`.
- **Path rules:** keys resolve through the containment rules of `transcript.open{key}`
  (`te §3.6`).

### 5.7 Turn end

**The signal.** A turn ends when an `agent` frame's `status` leaves `working` for `idle` or `done`.
The frame carries `completionSeq`, read with `agent.list` right after the status event; herdr
documents it as "the current idle transition completed work".

**Queue release** (§2.6, step 5) happens:
- **at once** when `completionSeq` has passed `queued_completion`;
- **otherwise** after the 2 s idle timer;
- **never** while the lane is `awaitWorking` or the status is `working`, `blocked` or `unknown`.

The Finished push (§4.3) uses the same frame.

## 6. Go packages

| Package | Side | Contents |
|---|---|---|
| `cmd/noclip` | hub | `serve` and the admin clients `pair`, `devices list\|revoke`, `secrets rotate-vapid`, `doctor`. The admin clients require a running `serve` process. |
| `cmd/coord` | coord | handlers delegate to the packages below |
| `internal/proto` | both | framing and `Version = 3` |
| `internal/coordapi` | both | typed params and results (`CAgent`, `CFrame`, `SendParams`, `SendResult`, …), `Normalize`, JSON goldens |
| `internal/transport` | hub | arm64 bootstrap, the `local` prefix (`sh -c`) with graceful close, and a capped stderr writer |
| `internal/herdrsock` | coord | herdr socket client with typed `AgentList`, `PaneGet`, `PaneRead`, `SendText`, `SendKeys`, `ProcessInfo`. It is the only package that knows herdr's wire. |
| `internal/transcript/...` | coord | `te §4.3`, `te §6`, plus `PromptShas` |
| `internal/screen`, `internal/screen/profile` | coord | the live-screen read, ANSI → runs, widths, row hashes; profiles and fixtures |
| `internal/input` | coord | `input.send`, `input.verify`, flock-based terminal locks; herdr calls injected |
| `internal/agentswatch` | coord | `agents.watch` |
| `internal/hub/store` | hub | migrations, pragmas, typed queries, retention |
| `internal/hub/secrets` | hub | load, generate, permission check |
| `internal/hub/admin` | hub | the admin socket: `SO_PEERCRED` same-uid check, one JSON line per request |
| `internal/hub/machines` | hub | the merged machine list (`herdr machine list --json` every 60 s, `noclip.toml` profiles, and `local`); a `transport.Client` per machine; backoff from 1 s to 30 s; the embedded coordinators (`//go:embed`) |
| `internal/hub/state` | hub | the agent registry, the `(epoch, v)` journal, `ObserveDialog`, the sightings writer, frames in memory |
| `internal/hub/sendq` | hub | §2.6 lanes and transitions, release timers, §7 reconciliation |
| `internal/hub/notify` | hub | §4.3 timers, presence, dedup, summaries, snooze |
| `internal/hub/webpush` | hub | VAPID, RFC 8291, delivery, pruning |
| `internal/hub/auth` | hub | pairing, the signature check, the revocation mutex |
| `internal/hub/api` | hub | HTTP; Host and Origin checks; headers; WebSocket handshake; priority queue; per-viewer diffs; `send.state` publisher; presence |
| `web/` | client | PWA source. `noclip serve --assets <dir>` serves the built `web/lit/dist` |

**Dependency direction.**
- `api` depends on `sendq`, `state`, `notify` and `auth`, which depend on `store`. `machines`
  depends on `transport` and `coordapi`.
- Coordinator packages never import `internal/hub/...`.
- The hub never imports `herdrsock`. All herdr access goes through a coordinator, the local one
  included. The `herdr machine list` CLI call is the only exception.

**Tests.**
- `sendq` runs against an in-process fake `coordapi` server.
- `input` runs against a real herdr in an isolated `HOME`, under the herdr isolation rules in [integrations.md](integrations.md#real-agent-test-harness).

## 7. Failure cases

### 7.1 The hub restarts with sends in the queue

1. **On start,** the hub loads every row with `state <> 'done'`:
   - **Expiry first:** rows queued over 24 h (configurable), and held asks over 5 min, expire.
   - **`queued` rows** rebuild the queue FIFOs in `(accepted_at, id)` order.
   - **`accepted` rows** re-enter their run FIFOs as if new; their aims protect them.
   - **`sending` rows** become `done/unknown` (`hub_restart`). Text sends among them are scheduled
     for `input.verify` (§7.2).
2. **No lane runs** until its machine's first `agents.watch` snapshot arrives, or until the machine
   has been down for 30 s.
   - **Agent missing from a successful snapshot:** its `accepted` and `queued` sends become
     `refused/agent_gone`.
   - **Machine down:** its sends wait, and expire on schedule.
3. **Release.** `queued_completion` survives the restart, so a turn that ended while the hub was
   down releases at once. Otherwise the 2 s timer applies. `awaitWorking` starts false.
4. **Clients** see a new `epoch` and take an agents snapshot. `sends` resumes by `version`.

### 7.2 The coordinator disconnects mid-send

1. **`transport` returns `ErrDisconnected`** to the pending `input.send`. The row is already
   `sending`.
2. **No automatic retry.** The hub can't know how far the coordinator got. It writes `done/unknown`
   (`coordinator_lost`) and frees the lane. The old coordinator, if it is still alive, finishes under
   its flock, so a new coordinator's operation waits for it (§5.5).
3. **Text sends are reconciled.** On reconnect, within 10 min, the hub calls
   `input.verify{conv:{key, after}, sha, exclude}`.
   - **Found:** the row moves to `delivered` with `promptId`, and `version` is bumped. The client
     turns "No proof it went" into "✓ Sent".
   - **Not found:** the row stays `unknown`. The client offers Check screen and Send again, which
     uses a new rid.
4. **Asks** stay `unknown` and spent. The agent snapshot shows whether the dialog is still open, and
   the card shows "No proof the answer went. [Show screen]" (ux §6.4).
5. **Keys and interrupts** stay `unknown`; the next aim check catches any change.
6. **Queued sends** on that machine stay queued, because turn end can't be observed. They release
   after the reconnect, or expire.

### 7.3 The phone retries a send whose outcome it never saw

1. **The outbox entry is resent unchanged:** same `rid`, aim and payload.
2. **If the row exists,** the hub returns its current `send.state`, and later changes follow.
   Nothing runs twice.
3. **If there is no row** (the first attempt never arrived), the send runs now. Its aim is checked
   against the current state, so a stale retry is refused, never misdelivered.
4. **The insert is durable before any typing,** thanks to `synchronous=FULL`.
5. **A different message under the same `rid`** gets `rid_conflict` and never runs.

### 7.4 Two devices answer the same Ask

1. **Both sends enter the agent's run FIFO,** which runs one at a time.
2. **The first** passes its aim check and sends the key. Its outcome and `asks.spent_by` are
   committed together.
3. **The second** reaches the head and finds `spent_by` set, or finds its dialog id no longer
   current (`ObserveDialog` closed it). It gets `refused/dialog_gone{by:"Sam's iPhone"}` with no
   coordinator call, and `Agent.answered` tells every device.
4. **If the first ended `refused` or `mismatch`** (no commit key was sent), the dialog stays unspent,
   and the second runs its own aim check on the coordinator. The terminal flock keeps the two
   coordinator operations sequential, even across processes.

### 7.5 The agent pane closes while a send is queued

1. **`agents.watch` emits `gone`.** A fresh snapshot without the terminal counts the same.
2. **One transaction under the lane lock:**
   - `accepted` and `queued` sends become `refused/agent_gone`, with `text = NULL`;
   - the open asks close;
   - the sighting gets `ended_at`.

   A `sending` row is left alone. It waits for its coordinator reply, which will be `agent_gone` or
   an outcome.
3. **The device** shows "Not sent: the agent ended" with Copy and Discard; it still has the text in
   its `sends` store. The agents stream emits `remove`.
4. **A new session in the same pane** (a changed `conv.key`) is different: the queued text stays
   queued. At release, the aim check refuses it with `session_changed{key}`, and the UX offers
   "Send to the new session".

## 8. Future work

| Later | Why |
|---|---|
| Multi-select, plan feedback, permission amend notes, Codex free-text rows | different or unmeasured field/commit semantics; use Screen |
| herdr-core backend (`error` status, `msg`, `progress`, revisions) | the current backend is herdr 0.9.5; `herdrsock` stays the seam |
| Native output-change events | herdr doesn't implement `pane_output_changed`; replace the polling when it does |
| Screen cursor position | `pane.read` doesn't return it |
| `POST /v1/send` for notification action buttons (Android) | iOS has none |
| Hub-owned read markers; full-text history search | docs/working-decisions.md, UX decisions 5 and 7 |
| Image fetch through `conv.fetch` | `te §7` |
| Session tickets; WebAuthn as a second factor | K2 needs neither |
| Several hubs per device; send-log export | single operator |
