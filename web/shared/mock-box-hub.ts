import { boxMachine, isBoxRid } from "./box-address.ts";
import { boxStatus, startsItself } from "./box-status.ts";
import { boxLimits, encodedBytes, shownQuestions } from "./box-budget.ts";
import type {
  Agent, AgentCommand, AskQuestion, Box, BoxHarness, BoxQuestion, BoxReason, ClientMessage, ElsewhereWords, ErrorCode, HubMessage, ModelChoice, Reason,
  BoxSend,
} from "./protocol.ts";
import { shownFolder } from "./mock-folders.ts";

/** The mock hub's box messages (docs/design/api.md §2.9). Nothing here runs. */
export type BoxReply =
  | Omit<Extract<HubMessage, { t: "ok" }>, "re">
  | Omit<Extract<HubMessage, { t: "err" }>, "re">;
export type BoxFailure =
  | "incomplete" | "pending_install" | "no_login" | "start_failed" | "start_unconfirmed"
  | "stop_unconfirmed" | "session_held" | "scan_incomplete" | "stop_lost" | "box_unavailable" | "session_taken" | "mode_unknown"
  | "init_failed" | "init_silent" | "scan_failed" | "not_folder" | "no_access" | "box_home"
  | "setup" | "partial_login" | "check_failed" | "unit_active" | "settings_changed" | "incompatible" | "cancelled" | "folder" | "start_unknown"
  | "busy" | "unacknowledged" | "write_unknown" | "not_written" | "harness_refused" | "waiting" | "turn_ending"
  // An answer's refusals: `answered_elsewhere` names the device that was first.
  | "question_gone" | "question_answered" | "answered_elsewhere" | "agent_gone" | "run_changed"
  // Of agent.models: none told, or no answer, the first also of models.ask. Of agent.configure: refused, or done and not answered.
  | "no_models" | "models_unanswered" | "change_refused" | "change_unanswered";
export interface BoxHost {
  agents(): Agent[];
  now(): number;
  /** Adds an agent with an empty conversation. */
  add(agent: Agent): void;
  changed(agent: Agent): void;
  boxChanged(box: Box): void;
  resumed(agent: Agent): void;
}
type Request = Extract<ClientMessage,
  { t: "box.create" | "box.start" | "box.stop" | "box.bindMounts.add" | "box.bindMounts.remove" | "agent.start" | "agent.stop" | "agent.resume" | "agent.models" | "agent.commands" | "agent.configure" | "agent.rename" | "agent.remove" | "models.ask" }>;
/** `undated`: the agent carries no times. */
type Scene = { box: Pick<Box, "phase" | "router" | "reason" | "agent">; agent?: Partial<Agent>; undated?: boolean };

const running = { phase: "running", filesIn: true } as const;
const driver = (state: NonNullable<Agent["driver"]>["state"], more: Partial<NonNullable<Agent["driver"]>> = {}) =>
  ({ driver: { state, run: "j-scenario", ...more } });
/** `?mock=1&scenario=box-<name>`: one box, and for `agent-` names one agent in it. */
export const boxScenarios = {
  preparing: { box: { phase: "creating" } },
  incomplete: { box: { phase: "creating", reason: "incomplete" } },
  pending: { box: { phase: "stopped", reason: "pending_install" } },
  stopped: { box: { phase: "stopped" } },
  failed: { box: { phase: "stopped", reason: "start_failed" } },
  exited: { box: { phase: "stopped", reason: "exited" } },
  starting: { box: { phase: "starting" } },
  "start-unconfirmed": { box: { phase: "starting", reason: "start_unconfirmed" } },
  running: { box: running },
  recovering: { box: { ...running, router: "recovering" } },
  stalled: { box: { ...running, router: "recovering", reason: "stalled", agent: "a-scenario" } },
  "recovery-failed": { box: { ...running, router: "recovering", reason: "recovery_failed" } },
  restart: { box: { ...running, router: "restart" } },
  stopping: { box: { phase: "stopping" } },
  "stop-unconfirmed": { box: { phase: "stopping", reason: "stop_unconfirmed" } },
  "unit-active": { box: { phase: "stopped", reason: "unit_active" } },
  "settings-changed": { box: { ...running, reason: "settings_changed" } },
  "check-failed": { box: { ...running, router: "recovering", reason: "check_failed" } },
  incompatible: { box: { phase: "starting", reason: "incompatible" } },
  "agent-question": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario",
    questions: ["Which generator?", "Which theme?"].map((question, i) =>
      ({ id: `q-scenario-${i}`, kind: "ask" as const, since: 0,
        parts: [{ question, options: [{ label: "One" }, { label: "Two" }] }] })) } },
  // One question of two parts, cut to fit: `ask.fetch` has the whole (wholeQuestions).
  "agent-question-long": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario",
    questions: [{ id: "q-long", kind: "ask" as const, since: 0, clipped: true as const, parts: [
      { header: "Generator", question: "Which generator should write the docs site?", options: [
        { label: "mdbook", description: "Small and fast, one binary…" }, { label: "Docusaurus", description: "React…" }] },
      { header: "Theme", question: "Which colours should it have?", multiple: true, options: [
        { label: "Light" }, { label: "Dark" }] }] }] } },
  "agent-plan": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario", mode: "plan" as const,
    questions: [{ id: "q-plan", kind: "plan" as const, since: 0, parts: [{ header: "Plan",
      question: "# Add a dark theme\n\n1. Read the colours from style.css.\n2. Add a second set for dark.\n3. Check contrast." }] }] } },
  "agent-plan-untold": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario", mode: "plan" as const,
    questions: [{ id: "q-plan", kind: "plan" as const, since: 0, parts: [{ header: "Plan", question: "" }] }] } },
  // Plans cut to fit: `ask.fetch` has the whole, and of the second one not even all.
  "agent-plan-long": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario", mode: "plan" as const,
    questions: [{ id: "q-plan-long", kind: "plan" as const, since: 0, clipped: true as const, parts: [{ header: "Plan",
      question: "# Add a dark theme\n\n1. Read the colours from style.css.…" }] }] } },
  "agent-plan-endless": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario", mode: "plan" as const,
    questions: [{ id: "q-plan-endless", kind: "plan" as const, since: 0, clipped: true as const, parts: [{ header: "Plan",
      question: "# Add a dark theme\n\n1. Read the colours from style.css.…" }] }] } },
  // Something that waits and can't be answered here: no kind.
  "agent-waiting": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario",
    questions: [{ id: "q-wait", since: 0, parts: [
      { question: "The agent is waiting for something that can't be answered here yet." }] }] } },
  "agent-starting": { box: running, agent: driver("starting") },
  "agent-initializing": { box: running, agent: driver("initializing") },
  "agent-init-failed": { box: running, agent: driver("failed", { reason: "init_failed" }) },
  "agent-resuming": { box: running, agent: { ...driver("starting"), outcome: "unknown" } },
  "agent-resume-failed": { box: running,
    agent: { ...driver("failed", { reason: "start_failed", resume: true }), outcome: "unknown" } },
  "agent-working": { box: running, agent: { ...driver("live"), status: "working", turn: "t-scenario" } },
  // Left by a later version of the hub: this one can't start its harness.
  "agent-later": { box: running, agent: { ...driver("live"), status: "working", turn: "t-scenario", kind: "codex",
    harnessName: "Codex", transcript: false } },
  // Its model and effort can be changed.
  "agent-models": { box: running, agent: { ...driver("live"), status: "idle", model: "Large 2.0", effort: "medium" } },
  // As the real hub lists a box's agent: with no `since` and no `asOf`.
  "agent-undated": { box: running, undated: true, agent: { ...driver("live"), status: "working", turn: "t-scenario" } },
  "agent-suspended": { box: running,
    agent: { turn: "t-scenario", outcome: "unknown", ...driver("live", { reason: "output_unusable" }) } },
  // Lost before it was ready.
  "agent-suspended-starting": { box: running,
    agent: { outcome: "unknown", ...driver("initializing", { reason: "output_unusable" }) } },
  "agent-failed": { box: running, agent: driver("failed", { reason: "init_failed",
    error: "Error: no API key found\n    at Session.start" }) },
  // Resumed while a terminal, or what it left behind, still has the conversation.
  "agent-open-elsewhere": { box: running, agent: { kind: "codex", harnessName: "Codex", ...driver("failed", { reason: "init_failed", resume: true,
    error: "Codex still has this conversation open. If you've closed its terminal, try again in a minute.",
    original: "thread 01a2b449-7cd8-7030-95c3-734008e06a2d already has an active writer" }) } },
  "agent-background": { box: running, agent: { ...driver("live"), status: "idle", background: { agents: 1, commands: 1 } } },
  "agent-unconfirmed": { box: running, agent: driver("unconfirmed", { reason: "start_unconfirmed" }) },
  "agent-exit-unknown": { box: running, agent: driver("unconfirmed", { reason: "exit_unknown" }) },
  "agent-stopping": { box: running, agent: driver("stopping") },
  "agent-ended": { box: running, agent: driver("stopped", { resume: true }) },
  "agent-ended-stopped-box": { box: { phase: "stopped" }, agent: driver("stopped", { resume: true }) },
  "agent-ended-for-good": { box: running, agent: driver("stopped") },
  "agent-outcome-unknown": { box: running, agent: { ...driver("stopped", { resume: true }), outcome: "unknown" } },
  "agent-session-moved": { box: running, agent: { outcome: "unknown", ...driver("live", { reason: "session_moved" }) } },
  "agent-stalled": { box: running, agent: { outcome: "unknown", ...driver("live", { reason: "stalled" }) } },
  "agent-loss": { box: running, agent: driver("stopping", { loss: { id: "l-scenario", stdout: { from: "4096", to: "8192", damaged: true },
    stderr: { from: "0", to: null, damaged: false } } }) },
} satisfies Record<string, Scene>;

const efforts = ["low", "medium", "high"];
/** What the mock's Claude Code offers. "default" stands for the large one. */
const models: ModelChoice[] = [
  { value: "default", name: "Default (recommended)", description: "Use the default model (currently Large 2.0)", efforts },
  { value: "large", name: "Large 2.0", description: "For complex work", efforts: [...efforts, "max"] },
  { value: "medium", name: "Medium 2.0", description: "For everyday tasks", efforts },
  { value: "small", name: "Small 1.5", description: "The fastest for quick answers" },
];

/** What each harness lists. Codex's has no entry for its settings' own. */
const listed: Record<string, ModelChoice[]> = {
  claude: models,
  codex: [
    { value: "vast-3", name: "Vast 3.0", description: "For the hardest work", efforts: [...efforts, "xhigh", "max"], defaultEffort: "low" },
    { value: "swift-3", name: "Swift 3.0", description: "For everyday work", efforts: [...efforts, "xhigh"], defaultEffort: "medium" },
    { value: "swift-2", name: "Swift 2.0", efforts, defaultEffort: "medium" },
  ],
};

/** What its agents take as commands, some of the user's own first. */
const commands: AgentCommand[] = [
  { name: "ship", hint: "[where] [when]", description: "Ship it, my way", own: true },
  { name: "web:check", description: "Check the web app.", own: true },
  { name: "tidy", own: true },
  { name: "compact", hint: "<optional custom summarization instructions>", description: "Free up context by summarizing the conversation so far" },
  { name: "clear", hint: "[name]", description: "Start a new session with empty context", aliases: ["reset", "new"] },
  { name: "context", description: "Show current context usage" },
  { name: "loop", hint: "[interval] [prompt]", description: "Run a prompt or slash command on a recurring interval", aliases: ["proactive"] },
  { name: "model", hint: "<model>", description: "Set the AI model" },
  { name: "color", hint: "[red|blue|default]", description: "Set the prompt bar color for this session" },
  { name: "usage", description: "Show session cost, plan usage, and what's contributing to your limits", aliases: ["cost", "stats"] },
];

const codexCommands: AgentCommand[] = [
  { name: "tidy", description: "Tidy the folder you name, and say what moved.", own: true, files: true },
  { name: "release-notes", description: "Write release notes from the commits since the last tag.", own: true, files: true },
  { name: "compact", description: "Shorten the conversation so far, to free up context.", bare: true, alone: true },
  { name: "review", hint: "[what to look at]", description: "Review the uncommitted changes, or what you name.", alone: true },
  { name: "imagegen", description: "Generate or edit images for websites, games, and more", files: true },
  { name: "skill-creator", description: "Create or update a skill", files: true },
  { name: "sweep", gone: true, own: true, files: true },
];

/** What `ask.fetch` has of the questions that the list cuts. */
const longPlan = [{ header: "Plan", multiSelect: false, options: [], question: ["# Add a dark theme", "",
  "1. Read the colours from style.css.",
  ...Array.from({ length: 40 }, (_, i) => `${i + 2}. Give screen ${i + 1} its dark colours and check their contrast.`),
].join("\n") }];
const wholeQuestions: Record<string, AskQuestion[]> = {
  "q-preview": [
    { question: "Which generator?", multiSelect: false, options: [
      { label: "Astro", preview: "astro.config.mjs" }, { label: "Hugo", preview: "hugo.toml" }] },
    { question: "Which features?", multiSelect: true, options: [{ label: "Search" }, { label: "Dark mode" }] },
  ],
  "q-plan-long": longPlan,
  "q-plan-endless": longPlan,
  "q-long": [
    { header: "Generator", question: "Which generator should write the docs site?", multiSelect: false, options: [
      { label: "mdbook", description: "Small and fast, one binary, and nothing else to install." },
      { label: "Docusaurus", description: "React components in pages, and a heavier build." }] },
    { header: "Theme", question: "Which colours should it have?", multiSelect: true, options: [
      { label: "Light" }, { label: "Dark" }] },
  ],
};

type BindMounts = NonNullable<Box["bindMounts"]>;
/** Where the mock host keeps login keys. */
const keyPlaces = ["~/.ssh", "~/.claude"];
function keysIn(path: string) {
  const inside = keyPlaces.filter((place) => path === "~" || place.startsWith(`${path}/`));
  if (inside.length) return inside;
  return keyPlaces.filter((place) => path === place || path.startsWith(`${place}/`));
}
/** Whether one of two folders, the home as `~`, lies in the other. */
const nests = (a: string, b: string) => a !== b && (a.startsWith(`${b}/`) || b.startsWith(`${a}/`));
const mounted = (asked: string, write?: true): BindMounts[number] => {
  const path = shownFolder(asked);
  const keys = keysIn(path);
  // The mock host's home is /home/me.
  const at = `/host${path.startsWith("~") ? `/home/me${path.slice(1)}` : path}`;
  return { path, at, ...(write ? { write } : {}), ...(keys.length ? { keys } : {}) };
};

const fail = (code: ErrorCode, detail?: Extract<BoxReply, { t: "err" }>["detail"]): BoxReply =>
  ({ t: "err", code, msg: code, ...(detail ? { detail } : {}) });
const ok = (result: Omit<Extract<HubMessage, { t: "ok" }>, "re" | "t"> = {}): BoxReply => ({ t: "ok", ...result });

/** A start's refused folder, each way it can be (start-contract.md row 4). */
const folderWhy = { folder: "missing", not_folder: "not_folder", no_access: "no_access", box_home: "box_home" } as const;
/** The host's entry among the boxes. */
const hostBox: Box = { box: "host", label: "Host", kind: "host", harnesses: ["claude"], phase: "running" };

/** A string's size on the wire, without its quotes. */
const size = (v: string) => encodedBytes(v) - 2;
const control = /\p{Cc}/u;
// The hub's rule: something to see, nothing that hides, reorders or breaks the line. Joiners and
// variation selectors may follow something visible.
const shaping = /[\p{Join_Control}\p{Variation_Selector}]/u;
const hidden = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Default_Ignorable_Code_Point}\u2800]/u;
function validName(name: string): boolean {
  let seen = false;
  for (const c of name) {
    if (shaping.test(c)) {
      if (!seen) return false;
    } else if (hidden.test(c)) return false;
    else seen ||= /[\p{L}\p{N}\p{P}\p{S}]/u.test(c);
  }
  return seen;
}

/** A first message is refused as a box.send's text is, before anything is saved. */
const badMessage = (m: { rid: string; text: string; blocks?: unknown[] }) => {
  const { rid, text, blocks } = m;
  return "comments" in m || blocks?.length === 0 || !isBoxRid(rid) || (!text && !blocks) || /[\x00-\x08\x0b-\x1f\x7f]/.test(text) || new TextEncoder().encode(text).length > 16384;
};
/** The start choices the hub would refuse, whatever the box's state. */
function badChoices(q: Extract<Request, { t: "agent.start" }>): BoxReply | undefined {
  const { folder, model, effort, name } = q;
  // Any folder the box can use. The mock doesn't know the mounts, so it checks only the path's form.
  if (folder !== undefined && folder !== "/" && (size(folder.replace(/^\/host(?=\/)/, "")) > boxLimits.folder || control.test(folder)
    || folder.replace(/^\//, "").split("/").some((part) => !part || part === "." || part === ".."))) return fail("bad_request");
  for (const word of [model, effort])
    if (word !== undefined && (!word || size(word) > boxLimits.model || word.startsWith("-") || control.test(word)))
      return fail("bad_request");
  if (name !== undefined && (size(name) > boxLimits.name || !validName(name))) return fail("bad_request");
  return;
}

/** An earlier hub says with `agents` alone that it starts a harness's agents, in any place. */
const startsIn = (h: BoxHarness, place: "host" | "box") => h.places ? h.places.includes(place) : h.agents;

export class MockBoxes {
  boxes: Box[];
  /** Undefined is a hub without box support. */
  harnesses: BoxHarness[] | undefined = [
    {
      kind: "claude", name: "Claude Code", agents: true, modes: ["bypassPermissions"], places: ["host", "box"],
      models: true, rereadsLogin: true, midTurn: true, files: true, commands: ["clear", "new", "reset", "compact", "model", "effort"],
      terminal: ["claude", "--resume"], folderPrograms: true, continues: true,
    },
    { kind: "codex", name: "Codex", agents: false, places: ["host", "box"], models: true, rereadsLogin: true, modelNextTurn: true, asSet: true, midTurn: true, files: true,
      commands: ["compact", "review"], bare: ["compact"], alone: ["compact", "review"], terminalOnly: ["clear", "diff", "goal", "init", "new", "status"], terminal: ["codex", "resume"], folderPrograms: true },
  ];
  private host: BoxHost;
  private keys = new Map<string, { sig: string; box: string; agent?: string; run?: string }>();
  /** The run each resume made, by the agent and the run it resumed. */
  private successors = new Map<string, string>();
  /** Agents with an attempt that was once ready, so Resume has a target. */
  private ready = new Set<string>();
  /** Agents that may be on another session, kept once their shown reason changes. */
  private moved = new Set<string>();
  /** Each agent's open questions, those a record has no room for included. */
  private asked = new Map<string, BoxQuestion[]>();
  /** What each agent was told to use, kept for its next run. */
  private chosen = new Map<string, { value: string; effort: string }>();
  /** What agent.commands tells of each agent that was once ready. */
  commands = commands;
  private failure: BoxFailure | undefined;
  private n = 0;
  constructor(host: BoxHost, boxes: Box[]) {
    this.host = host;
    this.boxes = boxes;
  }
  /** Whether the next welcome says that a prompt can ask for its agent to be resumed. */
  sendResumes = true;
  /** Whether the next welcome says that the hub takes `agent.remove`. */
  removes = true;
  /** Whether the next welcome says that the hub takes `models.ask`. */
  asksModels = true;
  /** Each box as the app was told of it last, also by a test. */
  readonly told = new Map<string, Box>();
  /** Makes the next box request that can end this way do so. */
  failNext(failure: BoxFailure) {
    this.failure = failure;
  }
  /** A hub restart forgets the last attempt's reason, and has to reconnect each running box. "exited" is saved. */
  restart() {
    const remembered: (BoxReason | undefined)[] = ["start_failed", "check_failed", "settings_changed", "unit_active"];
    for (const box of this.boxes) {
      if (remembered.includes(box.reason)) delete box.reason;
      if (box.phase === "running" && box.router !== "restart") box.router = "recovering";
      // No preparer is left to finish it.
      if (box.phase === "creating") box.reason ??= "incomplete";
      if (box.phase === "starting") box.reason ??= "start_unconfirmed";
      if (box.phase === "stopping") box.reason ??= "stop_unconfirmed";
    }
  }
  /** The hub has caught up: recovering boxes take work again. */
  recover() {
    for (const box of this.boxes)
      if (box.router === "recovering" && !["stalled", "recovery_failed"].includes(box.reason!))
        this.set(box, box.phase);
  }
  private take<F extends BoxFailure>(...wanted: F[]): F | undefined {
    const failure = wanted.find((f) => f === this.failure);
    if (failure) this.failure = undefined;
    return failure;
  }
  /** The key of every agent.stop asked, in order. */
  readonly stopKeys: string[] = [];
  /** Why boxes are off, when they are. */
  off?: string;
  /** Whether the hub offers bind mounts. */
  binds = false;
  /** Folders added to a running box, which it doesn't have before it starts again. */
  private notYet = new WeakSet<NonNullable<Box["bindMounts"]>[number]>();
  private mountRefusals: NonNullable<Extract<BoxReply, { t: "err" }>["detail"]>[] = [];
  offerBindMounts(offered: boolean) {
    this.binds = offered;
    for (const box of this.boxes) {
      if (box.kind === "host") continue;
      if (offered) box.bindMounts ??= [];
      else delete box.bindMounts;
      this.host.boxChanged(box);
    }
  }
  /** The next request that names a folder to mount is refused with this. */
  refuseMount(why: Omit<NonNullable<Extract<BoxReply, { t: "err" }>["detail"]>, "reason">) {
    this.mountRefusals.push({ reason: "folder", ...why });
  }
  private bindMount(q: Extract<Request, { t: "box.bindMounts.add" | "box.bindMounts.remove" }>): BoxReply {
    if (!this.binds) return fail("not_supported");
    if (q.t === "box.bindMounts.add") {
      const refused = this.mountRefusals.shift();
      if (refused) return fail("bad_request", { folder: shownFolder(q.path), ...refused });
    }
    // Without a box the folder is only looked at.
    if (q.t === "box.bindMounts.add" && q.box === undefined) {
      const { path, keys } = mounted(q.path);
      return ok({ path, ...(keys ? { keys } : {}) });
    }
    const box = this.boxes.find((b) => b.box === q.box);
    if (!box?.bindMounts) return fail("not_found");
    const path = shownFolder(q.path);
    const up = box.phase === "running";
    const old = box.bindMounts.find((m) => m.path === path);
    let mounts = box.bindMounts;
    const other = q.t === "box.bindMounts.add" && mounts.find((m) => m.state !== "removed" && nests(m.path, path));
    if (other) return fail("bad_request", { reason: "folder", why: "nested", folder: path, what: other.path });
    if (q.t === "box.bindMounts.remove") {
      // What a running box has stays until it stops.
      mounts = up && old && !this.notYet.has(old) && old.state !== "out"
        ? mounts.map((m) => (m === old ? { ...m, state: "removed" as const } : m))
        : mounts.filter((m) => m !== old);
    } else {
      const next: BindMounts[number] = mounted(q.path, q.write);
      const kept = old?.state === "removed" && !!old.write === !!q.write;
      if (up && !kept) next.state = "next";
      if (up && (!old || this.notYet.has(old))) this.notYet.add(next);
      mounts = old ? mounts.map((m) => (m === old ? next : m)) : [...mounts, next];
    }
    box.bindMounts = mounts;
    this.host.boxChanged(box);
    return q.t === "box.bindMounts.add" ? ok({ path }) : ok();
  }
  load(
    name:
      | keyof typeof boxScenarios
      | "old-hub"
      | "off"
      | "off-recorded"
      | "host"
      | "host-failed"
      | "host-mixed"
      | "host-managed",
  ) {
    // The host's agents with both user-started and managed (startedBy) agents across live,
    // working, blocked, failed, and stopped states.
    if (name === "host-managed") {
      this.boxes.push({ ...hostBox });
      this.host.boxChanged(this.boxes.at(-1)!);
      const run = "j-scenario";
      const parent = "a-6-working";
      const all: [string, Partial<Agent>][] = [
        ["a-1-stopped", { driver: { state: "stopped", run, resume: true } }],
        ["a-2-idle", { driver: { state: "live", run }, status: "idle", completionSeq: 3 }],
        ["a-6-working", { driver: { state: "live", run }, status: "working" }],
        ["a-m1-stopped", { startedBy: parent, driver: { state: "stopped", run, resume: true } }],
        ["a-m2-idle", { startedBy: parent, driver: { state: "live", run }, status: "idle", completionSeq: 4 }],
        ["a-m3-working", { startedBy: parent, driver: { state: "live", run }, status: "working" }],
        [
          "a-m4-bg",
          {
            startedBy: parent,
            driver: { state: "live", run },
            status: "idle",
            background: { agents: 1 },
          },
        ],
        [
          "a-m5-failed",
          {
            startedBy: parent,
            driver: { state: "failed", run, reason: "init_failed" },
          },
        ],
        [
          "a-m6-blocked",
          {
            startedBy: parent,
            driver: { state: "live", run },
            status: "blocked",
            questions: [
              {
                id: "q-m6",
                kind: "ask",
                parts: [
                  {
                    question: "Approve managed step?",
                    options: [{ label: "Yes" }, { label: "No" }],
                  },
                ],
                since: this.host.now(),
              },
            ],
          },
        ],
      ];
      for (const [term, change] of all) {
        this.ready.add(term);
        this.host.add({
          ...this.agent("host", term, "claude"),
          sessionId: term,
          ...change,
        });
      }
      return;
    }
    // The host's agents in the order they were started: at work, and ended in each way.
    if (name === "host-mixed") {
      this.boxes.push({ ...hostBox });
      this.host.boxChanged(this.boxes.at(-1)!);
      const run = "j-scenario";
      const all: [string, Partial<Agent>][] = [
        ["a-1-stopped", { driver: { state: "stopped", run, resume: true } }],
        ["a-2-idle", { driver: { state: "live", run }, status: "idle", completionSeq: 3 }],
        ["a-3-failed", { driver: { state: "failed", run, reason: "init_failed" } }],
        ["a-4-stopped", { driver: { state: "stopped", run, resume: true } }],
        ["a-5-unknown", { driver: { state: "stopped", run, resume: true }, outcome: "unknown" }],
        ["a-6-working", { driver: { state: "live", run }, status: "working" }],
      ];
      for (const [term, change] of all) {
        this.ready.add(term);
        this.host.add({ ...this.agent("host", term, "claude"), sessionId: term, ...change });
      }
      return;
    }
    // The host's program has died: two agents of it, ended and to be resumed.
    if (name === "host-failed") {
      const box: Box = { ...hostBox, phase: "stopped", reason: "exited" };
      this.boxes.push(box);
      this.host.boxChanged(box);
      for (const term of ["a-scenario", "a-second"]) {
        this.ready.add(term);
        this.host.add({ ...this.agent(box.box, term, "claude"), sessionId: term, driver: { state: "stopped", run: `j-${term}`, resume: true } });
      }
      return;
    }
    if (name === "host") {
      this.boxes.push({ ...hostBox });
      return this.host.boxChanged(this.boxes.at(-1)!);
    }
    if (name === "off") return void (this.off = "The hub listens on TCP.");
    if (name === "off-recorded") {
      // What a hub with boxes off lists of the boxes it recorded (boxes/list.go).
      this.off = 'boxes need the hub to listen on a unix: socket, not "127.0.0.1:8787"';
      const recorded: Pick<Box, "phase" | "router" | "reason">[] = [
        { phase: "running", router: "recovering" },
        { phase: "starting", reason: "start_unconfirmed" },
        { phase: "stopped" },
      ];
      for (const [i, state] of recorded.entries()) {
        const box: Box = { box: `b-off-${i}`, label: ["api", "web", "data"][i]!, harnesses: ["claude"], ...state };
        this.boxes.push(box);
        this.host.boxChanged(box);
      }
      return;
    }
    if (name === "old-hub") {
      this.harnesses = undefined;
      return;
    }
    const scene: Scene = boxScenarios[name];
    const box: Box = { box: "b-scenario", label: name, harnesses: ["claude"], ...scene.box };
    this.boxes.push(box);
    this.host.boxChanged(box);
    if (!scene.agent) return;
    const driver = scene.agent.driver;
    if (driver?.state === "live" || driver?.state === "stopping" || driver?.reason === "exit_unknown")
      this.ready.add("a-scenario");
    const listed: Agent = { ...this.agent(box.box, "a-scenario", "claude"), sessionId: "a-scenario", ...scene.agent };
    if (listed.questions) listed.questions = listed.questions.map((q) => ({ ...q, since: this.host.now() }));
    if (scene.undated) {
      delete listed.since;
      delete listed.asOf;
    }
    this.host.add(listed);
  }
  private agent(box: string, term: string, kind: string): Agent {
    const now = this.host.now();
    return {
      m: boxMachine(box), term, box: { box, agent: term }, kind, name: term,
      harnessName: this.harnesses?.find((h) => h.kind === kind)?.name ?? kind,
      conv: { key: `${kind}/${term}`, liveness: "live" },
      status: "unknown", since: now, completionSeq: 0, queued: 0, stale: false, asOf: now,
    };
  }
  /** The hub starts a stopped host for a start or a resume on it. */
  private wake(box: Box) {
    if (startsItself(box)) this.set(box, "running");
  }
  private set(box: Box, phase: Box["phase"], reason?: BoxReason) {
    // A start mounts what's listed, and a stop ends what was.
    if (box.bindMounts && box.phase !== phase && (phase === "running" || phase === "stopped"))
      box.bindMounts = box.bindMounts
        .filter((m) => m.state !== "removed")
        .map(({ state, why, ...m }) => (state === "out" ? { ...m, state, ...(why ? { why } : {}) } : m));
    if (box.kind !== "host" && box.phase !== phase) {
      if (phase === "running") box.filesIn = true;
      else delete box.filesIn;
    }
    box.phase = phase;
    delete box.router;
    delete box.why;
    if (reason) box.reason = reason;
    else delete box.reason;
    this.host.boxChanged(box);
  }
  /** A handle of the hub's own, new for every turn: never one the box or the app chose. The turn
   * begins with what was picked for it. */
  openTurn(a: Agent) {
    if (a.nextModel) {
      delete a.effort;
      Object.assign(a, a.nextModel);
      delete a.nextModel;
    }
    return `t-mock${++this.n}`;
  }
  /** The harness asks in an open turn, or withdraws an open question. */
  question(term: string, change: { ask: string } | { withdraw: string }) {
    const a = this.host.agents().find((a) => a.box?.agent === term);
    if (!a?.turn) throw Error("No open turn");
    const open = a.questions ? this.asked.get(term) ?? a.questions : [];
    const questions = "ask" in change
      ? [...open, { id: `q-mock${++this.n}`, kind: "ask" as const, since: this.host.now(), parts: [{ question: change.ask }] }]
      : open.filter((q) => q.id !== change.withdraw);
    this.asked.set(term, questions);
    const { shown, more } = shownQuestions(questions);
    if (shown.length) a.questions = shown;
    else delete a.questions;
    if (more) a.moreQuestions = more;
    else delete a.moreQuestions;
    a.status = questions.length ? "blocked" : "working";
    this.host.changed(a);
  }
  private openQuestions(a: Agent) {
    return a.questions ? this.asked.get(a.term) ?? a.questions : [];
  }
  /** Why an answer isn't taken, if it isn't: the first one has the question (api.md §2.9). */
  answer(a: Agent, id: string): { reason: Reason; by?: string } | undefined {
    const asked = this.openQuestions(a).find((q) => q.id === id);
    const failure = this.take("question_gone", "question_answered", "answered_elsewhere", "agent_gone", "run_changed");
    if (failure === "agent_gone") this.end(a);
    else if (failure === "run_changed") this.scene(a.term, { driver: { ...a.driver!, run: "j-next" } });
    else if (failure) this.answered(a, id);
    if (failure)
      return failure === "answered_elsewhere" ? { reason: "question_answered", by: "Work laptop" } : { reason: failure };
    if (!asked) return { reason: "question_gone" };
    if (!asked.kind) return { reason: "not_supported" };
    return;
  }
  /** The question has had its answer. */
  answered(a: Agent, id: string) {
    if (a.turn && this.openQuestions(a).some((q) => q.id === id)) this.question(a.term, { withdraw: id });
    else if (a.questions) this.scene(a.term, { questions: a.questions.filter((q) => q.id !== id) });
  }
  /** The whole of an open question, for `ask.fetch`. */
  whole(a: Agent, id: string): AskQuestion[] | undefined {
    const q = this.openQuestions(a).find((q) => q.id === id);
    // Parts that the list left out aren't made up: such a fetch fails.
    if (q?.moreParts && !wholeQuestions[id]) return;
    return q && (wholeQuestions[id] ?? q.parts.map((part) => ({ ...(part.header ? { header: part.header } : {}),
      question: part.question, multiSelect: !!part.multiple, options: part.options ?? [] })));
  }
  /** Changes a box agent as the hub would on seeing something, for tests. */
  scene(term: string, change: Partial<Agent>) {
    const a = this.host.agents().find((a) => a.box?.agent === term)!;
    Object.assign(a, change);
    this.host.changed(a);
  }
  /** What was said in the terminal, or null where the hub can't give it. */
  said: Pick<ElsewhereWords, "words" | "cut"> | null = { words: [
    { by: "user", text: "also handle an empty list" },
    { by: "agent", text: "Done: an empty list now returns early." },
  ] };
  private dismissed = new Set<string>();
  /** `elsewhere.fetch` and `elsewhere.dismiss`. */
  elsewhere(q: Extract<ClientMessage, { t: "elsewhere.fetch" | "elsewhere.dismiss" }>) {
    if (q.t === "elsewhere.dismiss" && this.dismissed.has(q.said)) return ok();
    const a = this.host.agents().find((a) => a.box?.box === q.box && a.box.agent === q.agent);
    if (a?.elsewhere?.state !== "both" || a.elsewhere.said !== q.said) return fail("not_found");
    if (q.t === "elsewhere.fetch")
      return this.said ? { t: "elsewhere.words" as const, said: q.said, ...this.said } : fail("internal");
    this.dismissed.add(q.said);
    delete a.elsewhere;
    this.host.changed(a);
    return ok();
  }
  /** A run ends. An open turn gets no result. `byUser`: a Stop of the agent or its box ended it. */
  private end(a: Agent, byUser = false) {
    // Only an attempt that became ready leaves Resume a target; how the run ended says nothing.
    const resumable = (this.ready.has(a.term) || !!a.driver?.resume) && a.transcript !== false;
    this.moved.delete(a.term);
    if (a.turn || a.status === "working" || a.status === "blocked") a.outcome = "unknown";
    delete a.turn;
    delete a.questions;
    delete a.moreQuestions;
    // What a terminal said and the agent doesn't know stays until it's dismissed.
    if (a.elsewhere?.state !== "both") delete a.elsewhere;
    delete a.model;
    delete a.effort;
    delete a.nextModel;
    a.status = "unknown";
    a.driver = { state: "stopped", run: a.driver?.run ?? `j-${a.term}`, ...(resumable ? { resume: true } : {}),
      ...(byUser ? { userStopped: true } : {}) };
    this.host.changed(a);
  }
  /** A box.send that asks for its agent to be resumed (api.md §2.9): the run that takes it, or
   * why none does. Undefined where the run it names takes it, or refuses it, as it is. */
  resumeFor(device: string, q: Extract<ClientMessage, { t: "box.send"; kind: "text" }>): { run: string } | BoxReply | undefined {
    const a = this.host.agents().find((a) => a.box?.box === q.box && a.box.agent === q.agent);
    // Nothing is resumed for a message that's refused whatever the run.
    if (!a || q.heldMs > 30 * 60000) return;
    if (a.driver?.run !== q.aim.run) {
      // Resumed since the app saw it, and that run is still the agent's last.
      const run = this.successors.get(`${q.box}/${q.agent}/${q.aim.run}`);
      return run && run === a.driver?.run ? { run } : undefined;
    }
    if (a.driver.state !== "stopped" && a.driver.state !== "failed") return;
    const reply = this.act(device, { t: "agent.resume", id: q.id, key: `send-${q.rid}`, box: { box: q.box, agent: q.agent },
      run: q.aim.run, ...(q.acceptIncompleteScan ? { acceptIncompleteScan: true } : {}) });
    if (reply.t === "ok") return { run: reply.run! };
    if (reply.t !== "err") return;
    const passing = reply.code === "outcome_unknown"
      || reply.code === "box_unavailable" && ["recovering", "starting"].includes(reply.detail?.reason as string);
    return { ...reply, ...(passing ? { retry: true } : {}) };
  }
  /** Why a box agent can't take this input, for good or for now. */
  refusal(a: Agent, q: BoxSend): Reason | undefined {
    const box = this.boxes.find((b) => b.box === a.box?.box);
    const state = a.driver?.state ?? "live";
    if (state !== "live" && state !== "initializing" && state !== "starting") return "agent_gone";
    if ((q.aim as { run?: string }).run !== a.driver?.run) return "run_changed";
    if (box?.phase !== "running" || box.router) return "box_unavailable";
    // A message is held for a run that has no process yet, and goes in with it.
    if (state === "starting" && q.kind !== "text") return "agent_starting";
    if (a.driver?.reason) return "agent_suspended";
    if (a.transcript === false) return "not_supported";
    if (q.kind === "interrupt" && (!a.turn || (q.aim as { turn?: string }).turn !== a.turn)) return "turn_changed";
    return;
  }
  /** The passing refusals: nothing is saved for these. */
  notNow(a: Agent | undefined, q: BoxSend, full: boolean): ErrorCode | undefined {
    const why = a && this.refusal(a, q);
    if (why === "box_unavailable" || why === "agent_starting") return why;
    if (why) return;
    return full ? "queue_full" : this.take("busy") && "busy";
  }
  /** How a staged write ends, when it isn't acknowledged. */
  fate() {
    return this.take("unacknowledged", "write_unknown", "not_written", "harness_refused", "waiting", "turn_ending");
  }
  handle(device: string, q: ClientMessage): BoxReply | undefined {
    if (!/^(box\.(create|start|stop|delete|bindMounts\.add|bindMounts\.remove)|agent\.(start|stop|resume|discard|models|commands|configure|rename|remove)|models\.ask)$/.test(q.t)) return;
    // An older hub doesn't know the message.
    if (!this.harnesses) return fail("bad_request");
    // After the first trial.
    if (q.t === "box.delete" || q.t === "agent.discard") return fail("not_supported");
    if (this.off) return fail("box_unavailable", { reason: "failed" });
    const r = q as Request;
    if ("key" in r && r.key !== undefined && !/^[\w-]{1,64}$/.test(r.key)) return fail("bad_request");
    switch (r.t) {
      case "box.create": return this.create(device, r);
      case "box.start":
      case "box.stop": return this.power(r.box, r.t === "box.start");
      case "box.bindMounts.add":
      case "box.bindMounts.remove": return this.bindMount(r);
      case "agent.start": return this.start(device, r);
      case "agent.commands": {
        const a = this.host.agents().find((a) => a.box?.box === r.box.box && a.box.agent === r.box.agent);
        if (!a) return fail("not_found");
        const report = this.harnesses?.find((h) => h.kind === a.kind);
        // A harness that reports no commands has none to list.
        const takes = (!report || report.commands) && (this.ready.has(a.term) || a.driver?.state === "live");
        return ok({ commands: !takes ? [] : a.kind === "codex" ? codexCommands : this.commands });
      }
      case "models.ask": return this.askModels(r.harness);
      case "agent.models":
      case "agent.configure": return this.models(device, r);
      case "agent.rename": return this.rename(r);
      case "agent.remove": return this.remove(r);
      default: return this.act(device, r);
    }
  }
  private create(device: string, q: Extract<Request, { t: "box.create" }>): BoxReply {
    const harnesses = [...new Set(q.harnesses)].sort();
    if (!q.label || size(q.label) > boxLimits.label || control.test(q.label) || !harnesses.every((h) => this.harnesses!.some((known) => known.kind === h)))
      return fail("bad_request");
    const key = `${device}/create/${q.key}`;
    const sig = JSON.stringify([q.label, harnesses, q.bindMounts ?? []]);
    const old = this.keys.get(key);
    if (old && old.sig !== sig) return fail("rid_conflict");
    let box = this.boxes.find((b) => b.box === old?.box);
    let failure: BoxFailure | undefined;
    // Before the box's row exists there is no box to name.
    if (!box) {
      const unsupported = this.harnesses!.find((h) => harnesses.includes(h.kind) && !startsIn(h, "box"));
      if (unsupported) return { t: "err", code: "box_failed", msg: `the hub can't start ${unsupported.name} in a box`, detail: { reason: "setup" } };
      if (this.take("setup")) return fail("box_failed", { reason: "setup" });
      // A refused folder makes no box.
      const paths = (q.bindMounts ?? []).map((m) => shownFolder(m.path));
      const inner = paths.findIndex((a, i) => paths.slice(0, i).some((b) => nests(a, b)));
      const refused = q.bindMounts?.length
        ? (this.mountRefusals.shift() ?? (inner < 0 ? undefined : { reason: "folder", why: "nested" as const,
            folder: paths[inner]!, what: paths.slice(0, inner).find((b) => nests(paths[inner]!, b))! }))
        : undefined;
      if (refused) return fail("bad_request", refused);
      box = { box: `b-mock${++this.n}`, label: q.label, harnesses, phase: "creating",
        ...(this.binds ? { bindMounts: (q.bindMounts ?? []).map((m) => mounted(m.path, m.write)) } : {}) };
      this.keys.set(key, { sig, box: box.box });
      this.boxes.push(box);
      this.host.boxChanged(box);
      failure = this.take("incomplete", "partial_login", "pending_install", "no_login");
      if (failure === "incomplete" || failure === "partial_login") this.set(box, "creating", "incomplete");
      else this.set(box, "stopped", failure === "pending_install" ? "pending_install" : undefined);
    } else if (box.reason === "pending_install" && !this.take("pending_install")) this.set(box, "stopped");
    if (box.reason === "incomplete" || box.reason === "pending_install")
      return fail("box_failed", { box: box.box, reason: box.reason,
        ...(failure === "partial_login" ? { file: ".claude/.credentials.json" } : {}) });
    return ok({ box: box.box, ...(failure === "no_login" ? { noLogin: ["claude"] } : {}) });
  }
  private power(id: string, on: boolean): BoxReply {
    const box = this.boxes.find((b) => b.box === id);
    if (!box) return fail("not_found");
    // A Stop goes through for a closed box: it stops the unit and the box stays closed.
    if (box.reason === "closed" && !on) return this.take("stop_unconfirmed") ? fail("outcome_unknown") : ok();
    if (box.phase === "creating" || box.phase === "deleting" || box.reason === "closed")
      return fail("box_unavailable", { reason: boxStatus(box).status });
    const failed = (reason: string) => fail("box_failed", { box: id, reason });
    if (this.take("setup")) return failed("setup");
    if (on && (box.reason === "unit_active" || this.take("unit_active"))) {
      if (box.reason !== "unit_active") this.set(box, box.phase, "unit_active");
      return failed("unit_active");
    }
    if (box.reason === "unit_active") this.set(box, box.phase); // the Stop ends it
    return on ? this.turnOn(box, failed) : this.turnOff(box);
  }
  private checkFailed(box: Box): BoxReply {
    if (box.reason !== "pending_install") box.reason = "check_failed";
    this.host.boxChanged(box);
    return fail("box_failed", { box: box.box, reason: "check_failed" });
  }
  private turnOn(box: Box, failed: (reason: string) => BoxReply): BoxReply {
    if (box.router === "restart" || box.reason === "incompatible") return failed("incompatible");
    // A box that is up is checked again. What that finds doesn't change whether it takes work.
    if (this.take("check_failed")) return this.checkFailed(box);
    const up = box.phase === "running";
    const found = !up && box.phase !== "starting" ? undefined : this.take("settings_changed") ? "settings_changed"
      : this.take("incompatible") ? "incompatible" : undefined;
    if (found) {
      if (found === "incompatible" && up) box.router = "restart";
      else box.reason = found;
      this.host.boxChanged(box);
      return failed(found);
    }
    if (up) {
      if (box.reason === "check_failed" || box.reason === "settings_changed") this.set(box, "running");
      return ok();
    }
    if (box.phase === "stopping") {
      // Never a second writer: the old run has to be gone before a new one starts.
      if (this.take("stop_unconfirmed")) {
        if (box.reason !== "stop_unconfirmed") this.set(box, "stopping", "stop_unconfirmed");
        return failed("stop_unconfirmed");
      }
      this.endAll(box);
    }
    if (box.reason === "pending_install" && this.take("pending_install")) return failed("pending_install");
    this.set(box, "starting");
    const failure = this.take("start_failed", "start_unconfirmed", "incompatible", "cancelled");
    if (failure === "start_unconfirmed") {
      this.set(box, "starting", "start_unconfirmed");
      return fail("outcome_unknown");
    }
    if (failure === "incompatible") this.set(box, "starting", "incompatible");
    else if (failure) this.set(box, "stopped", failure === "start_failed" ? "start_failed" : undefined);
    else this.set(box, "running");
    return failure ? failed(failure) : ok();
  }
  private turnOff(box: Box): BoxReply {
    // Nothing was launched, but the hub still looks for a process. A failed look doesn't stop a Stop: only a unit
    // that can't be proved gone (stop_unconfirmed here) fails the check.
    if (box.phase === "stopped") {
      this.take("check_failed");
      if (this.take("stop_unconfirmed")) return this.checkFailed(box);
      if (box.reason === "check_failed" || box.reason === "exited") this.set(box, "stopped");
      return ok();
    }
    this.set(box, "stopping");
    if (this.take("stop_unconfirmed")) {
      this.set(box, "stopping", "stop_unconfirmed");
      return fail("outcome_unknown");
    }
    this.endAll(box, true);
    return ok();
  }
  /** The box is confirmed gone, with every run in it. */
  private endAll(box: Box, byUser = false) {
    for (const a of this.host.agents())
      if (a.box?.box === box.box && a.driver?.state !== "stopped" && a.driver?.state !== "failed") this.end(a, byUser);
    this.set(box, "stopped");
  }
  /** The rids of starts' first messages. */
  private firsts = new Set<string>();
  /** Why a first message's files can't be taken, as the hub finds it: set by the whole mock,
   * which holds the uploads. */
  refusedFiles: (blocks: { blob: string }[]) => "not_supported" | "file_gone" | "too_large" | undefined =
    () => "not_supported";
  /** Why a message a start brought is refused when the start failed: it never reached the agent. */
  unwritten(a: Agent, q: BoxSend) {
    return a.driver?.state === "failed" && this.firsts.has(q.rid);
  }
  private refusedFolder(folder = ""): BoxReply | undefined {
    const wanted = this.take("folder", "not_folder", "no_access", "box_home");
    if (!wanted) return;
    const shown = folder.startsWith("/") ? folder : folder ? `~/${folder}` : "~";
    const box = this.boxes.find((b) => !b.kind);
    return fail("bad_request", { reason: "folder", why: folderWhy[wanted], folder: shown,
      ...(wanted === "box_home" ? { ...(box ? { box: box.box } : {}), boxFolder: "~/src/web" } : {}) });
  }
  private start(device: string, q: Extract<Request, { t: "agent.start" }>): BoxReply {
    const box = this.boxes.find((b) => b.box === q.box);
    if (!box) return fail("not_found");
    const bad = badChoices(q) ?? (q.message && badMessage(q.message) ? fail("bad_request") : undefined)
      // Going on with a conversation takes neither (api.md §2.9).
      ?? (q.session && (q.folder !== undefined || q.message) ? fail("bad_request") : undefined)
      ?? this.refusedFolder(q.folder);
    if (bad) return bad;
    const key = `${device}/start/${q.box}/${q.key}`;
    const sig = JSON.stringify([q.t, q.harness, q.folder, q.mode, q.model, q.effort, q.name, q.message?.rid, q.message?.text, q.message?.blocks, q.session]);
    const old = this.keys.get(key);
    if (old) return old.sig === sig ? ok({ box: old.box, agent: old.agent!, run: old.run! }) : fail("rid_conflict");
    this.wake(box);
    if (box.phase !== "running" || box.router)
      return fail("box_unavailable", { reason: boxStatus(box).status });
    const refused = q.message?.blocks && (box.kind === "host" || box.filesIn ? this.refusedFiles(q.message.blocks) : "old_box");
    if (refused) return fail(refused);
    const h = this.harnesses!.find((h) => h.kind === q.harness && startsIn(h, box.kind === "host" ? "host" : "box"));
    const model = box.modelsOf?.[q.harness]?.find((m) => m.value === (q.model ?? "default"));
    // The harness judges a model that isn't in the list, and its effort.
    const judges = h?.models && q.model !== undefined && !model;
    if (!h || !box.harnesses.includes(q.harness) || q.mode !== undefined && !h.modes!.includes(q.mode)
      || q.model !== undefined && !h.models || q.effort !== undefined && !judges && !model?.efforts?.includes(q.effort)) return fail("not_supported");
    if (q.session) {
      if (q.harness !== "claude" || box.kind !== "host") return fail("not_supported");
      const failure = this.take("session_held", "scan_failed")
        ?? (q.acceptIncompleteScan ? undefined : this.take("scan_incomplete"));
      if (failure) return fail(failure);
      // Another tap or device was first: an agent has the session.
      const taken = this.host.agents().find((a) => a.conv?.key === q.session && a.box?.box === q.box);
      if (this.take("session_taken") || taken) {
        const agent = taken?.term ?? this.host.agents().find((a) => a.box?.box === q.box)!.term;
        return fail("session_taken", { box: q.box, agent });
      }
    }
    // Padded, so that the IDs sort in the order they were made.
    const term = `a-mock${String(++this.n).padStart(4, "0")}`;
    const a: Agent = { ...this.agent(q.box, term, q.harness), ...(q.folder ? { cwd: q.folder } : {}),
      // Started without a name, an agent has none: the app shows its folder's.
      name: q.name ?? "" };
    if (q.session) {
      a.conv = { key: q.session, liveness: "live" };
      a.sessionId = q.session.slice(q.session.indexOf("/") + 1);
    }
    a.driver = { state: "starting", run: `j-mock${this.n}` };
    const { run } = a.driver;
    this.keys.set(key, { sig, box: q.box, agent: term, run });
    if (q.message) this.firsts.add(q.message.rid);
    // The hub names a session once something was said in it: a start's message is.
    if (q.message) a.sessionId ??= term;
    if (q.model || q.effort) this.chosen.set(term, { value: q.model ?? "default", effort: q.effort ?? model?.defaultEffort ?? "medium" });
    this.host.add(a);
    this.launch(a);
    // Saved, and the hub can't say so: the same key gets the agent.
    if (this.take("start_unknown")) return fail("outcome_unknown");
    return ok({ box: q.box, agent: term, run });
  }
  /** A new attempt goes from reserved to ready at once, unless a failure is staged. */
  private launch(a: Agent) {
    const failure = this.take("start_failed", "init_failed", "start_unconfirmed", "init_silent");
    const { run } = a.driver!;
    // A failed or unfinished attempt leaves any earlier Resume target and unknown turn as they were.
    const target = this.ready.has(a.term) ? { resume: true as const } : {};
    if (failure === "init_silent") a.driver = { state: "initializing", run };
    else if (failure === "start_unconfirmed") a.driver = { state: "unconfirmed", run, reason: failure };
    // A start that failed had no process to print anything; an init that failed may have.
    else if (failure) a.driver = { state: "failed", run, reason: failure, ...target,
      ...(failure === "init_failed" ? { error: "Error: no API key found\n    at Session.start" } : {}) };
    else {
      this.ready.add(a.term);
      a.driver = { state: "live", run };
      a.status = "idle";
      delete a.outcome;
      if (this.harnesses?.find((h) => h.kind === a.kind)?.models) {
        if (this.nextTurn(a)) {
          const chosen = this.chosen.get(a.term) ?? { value: listed[a.kind]![1]!.value, effort: "medium" };
          a.model = listed[a.kind]!.find((m) => m.value === chosen.value)?.name ?? chosen.value;
          a.effort = chosen.effort;
        } else this.uses(a);
        const box = this.boxes.find((b) => b.box === a.box!.box)!;
        this.host.boxChanged(Object.assign(box, { modelsOf: { ...box.modelsOf, [a.kind]: listed[a.kind]! } }));
      }
    }
    this.host.changed(a);
  }
  /** Puts what a live agent uses in its record, and tells it as an answer does. */
  private uses(a: Agent) {
    const { value, effort } = this.chosen.get(a.term) ?? { value: "default", effort: "medium" };
    const m: ModelChoice = models.find((m) => m.value === (value === "default" ? "large" : value)) ?? { value, name: value };
    a.model = m.name;
    if (m.efforts) a.effort = effort;
    else delete a.effort;
    return { value, ...(m.efforts ? { effort } : {}) };
  }
  /** Whether its harness takes another model only with the next turn. The record says it all then. */
  private nextTurn(a: Agent) {
    return !!this.harnesses?.find((h) => h.kind === a.kind)?.modelNextTurn;
  }
  private nextUses(a: Agent) {
    const { model, effort } = a.nextModel ?? a, value = listed[a.kind]!.find((m) => m.name === model)?.value;
    return { ...(value ? { value } : {}), ...(effort ? { effort } : {}) };
  }
  private pickForTurn(a: Agent, q: { model?: string; effort?: string }): BoxReply {
    const from = a.nextModel ?? a;
    // Also one that the harness doesn't list.
    if (q.model === a.model && q.effort === undefined) {
      delete a.nextModel;
      this.host.changed(a);
      return ok(this.nextUses(a));
    }
    const model = listed[a.kind]!.find((m) => q.model === undefined ? m.name === from.model : m.value === q.model);
    const effort = q.effort ?? (model?.name === a.model ? a.effort : model?.defaultEffort ?? from.effort);
    if (!model || (model.efforts || q.effort !== undefined) && !model.efforts?.includes(effort ?? "")) return fail("not_supported");
    const next = { model: model.name, ...(model.efforts ? { effort: effort! } : {}) };
    if (next.model === a.model && next.effort === a.effort) delete a.nextModel;
    else a.nextModel = next;
    this.host.changed(a);
    return ok(this.nextUses(a));
  }
  /** Places without the harness's list get what it always offers here. The others keep theirs, as
   * from a harness that offers nothing new. */
  private askModels(harness: string): BoxReply {
    if (!this.harnesses?.some((h) => h.kind === harness && h.models)) return fail("not_supported");
    if (this.take("no_models")) return fail("not_found");
    for (const box of new Map([...this.boxes.map((b) => [b.box, b] as const), ...this.told]).values()) {
      if (!box.harnesses.includes(harness) || box.modelsOf?.[harness] || !listed[harness]) continue;
      const modelsOf = { ...box.modelsOf, [harness]: listed[harness] };
      const own = this.boxes.find((b) => b.box === box.box);
      if (own) own.modelsOf = modelsOf;
      this.host.boxChanged({ ...box, modelsOf });
    }
    return ok();
  }
  private models(device: string, q: Extract<Request, { t: "agent.models" | "agent.configure" }>): BoxReply {
    const a = this.host.agents().find((a) => a.box?.box === q.box.box && a.box.agent === q.box.agent);
    if (!a) return fail("not_found");
    if (q.t === "agent.configure" && (!q.key || !q.run || q.model === undefined && q.effort === undefined)) return fail("bad_request");
    const { state, reason, run } = a.driver ?? { state: "live" as const, run: undefined, reason: undefined };
    if (state !== "live" || reason) return fail("agent_state", { reason: reason ?? state });
    if (q.t === "agent.models") {
      if (this.take("models_unanswered")) return fail("outcome_unknown");
      if (this.take("no_models")) return fail("not_supported");
      if (this.nextTurn(a)) return ok({ models: listed[a.kind]!, ...this.nextUses(a) });
      return !a.model ? fail("not_supported") : ok({ models, ...this.uses(a) });
    }
    if (q.run !== run) return fail("agent_state", { reason: "run_changed" });
    if (this.nextTurn(a)) return this.pickForTurn(a, q);
    if (!a.model) return fail("not_supported");
    const key = `${device}/configure/${q.box.box}/${q.key}`, sig = JSON.stringify([q.box.agent, q.model, q.effort]);
    const old = this.keys.get(key);
    if (old) return old.sig === sig ? ok(this.uses(a)) : fail("rid_conflict");
    const now = this.uses(a);
    const model = models.find((m) => m.value === (q.model ?? now.value));
    if (!model || q.effort !== undefined && !model.efforts?.includes(q.effort)) return fail("not_supported");
    if (this.take("change_refused"))
      return { t: "err", code: "harness_refused", msg: "Your organization doesn't allow this model." };
    this.keys.set(key, { sig, box: q.box.box });
    this.chosen.set(a.term, { value: model.value, effort: q.effort ?? now.effort ?? "medium" });
    const uses = this.uses(a);
    this.host.changed(a);
    return this.take("change_unanswered") ? fail("outcome_unknown") : ok(uses);
  }
  private remove(q: Extract<Request, { t: "agent.remove" }>): BoxReply {
    const a = this.host.agents().find((a) => a.box?.box === q.box.box && a.box.agent === q.box.agent);
    if (!a) return fail("not_found");
    const state = a.driver?.state;
    if (a.driver?.run !== q.run) return fail("agent_state", { reason: "run_changed" });
    if (state !== "stopped" && state !== "failed") return fail("agent_state", { reason: state! });
    if (this.take("box_unavailable")) return fail("box_unavailable", { reason: "failed" });
    if (q.removed) a.removed = true;
    else delete a.removed;
    this.host.changed(a);
    return ok();
  }
  private rename(q: Extract<Request, { t: "agent.rename" }>): BoxReply {
    const a = this.host.agents().find((a) => a.box?.box === q.box.box && a.box.agent === q.box.agent);
    if (!a) return fail("not_found");
    if (typeof q.name !== "string" || q.name && (size(q.name) > 64 || !validName(q.name))) return fail("bad_request");
    if (this.take("box_unavailable")) return fail("box_unavailable", { reason: "failed" });
    const was = a.renamed?.was ?? a.name;
    if (q.name) {
      a.name = q.name;
      a.renamed = { by: "user", was };
    } else if (a.renamed) {
      a.name = was;
      delete a.renamed;
    }
    this.host.changed(a);
    return ok();
  }
  private act(device: string, q: Extract<Request, { t: "agent.stop" | "agent.resume" }>): BoxReply {
    const { box: id, agent } = q.box;
    const a = this.host.agents().find((a) => a.box?.box === id && a.box.agent === agent);
    const box = this.boxes.find((b) => b.box === id);
    if (!a || !box) return fail("not_found");
    // Resume shares the start keys; stop is an input to the run.
    const key = "key" in q && q.key !== undefined
      ? `${device}/${q.t === "agent.stop" ? "stop" : "start"}/${id}/${q.key}` : undefined;
    const sig = JSON.stringify([q.t, agent, ...(q.t === "agent.resume" ? [q.run, q.acceptIncompleteScan] : [])]);
    const old = key ? this.keys.get(key) : undefined;
    if (old) return old.sig === sig ? ok(q.t === "agent.resume" ? { run: old.run! } : {}) : fail("rid_conflict");
    // The hub needs both. The preview app's Resume has neither yet, and its older box agents have no run to name.
    const bare = q.t === "agent.resume" && !q.run && !q.key;
    if (a.driver && !bare && (!q.run || !q.key)) return fail("bad_request");
    if (q.t === "agent.resume" && a.driver?.resume) this.wake(box);
    // Stop stays open while the box is recovering.
    if (box.phase !== "running" || q.t === "agent.resume" && box.router)
      return fail("box_unavailable", { reason: boxStatus(box).status });
    const state = a.driver?.state ?? "live";
    const refused = () => fail("agent_state", { reason: state });
    if (q.t === "agent.stop") {
      this.stopKeys.push(q.key);
      // Unanswered and undone, so that it's asked again.
      if (this.take("stop_lost")) return fail("outcome_unknown");
      if (this.take("box_unavailable")) return fail("box_unavailable", { reason: boxStatus(box).status });
      if (q.run !== a.driver?.run) return fail("agent_state", { reason: "run_changed" });
      // With no process yet there is no input to close: stopping the box is the way.
      if (state !== "live" && state !== "initializing") return refused();
      this.keys.set(key!, { sig, box: id });
      if (a.driver?.reason === "session_moved") this.moved.add(a.term);
      // One set aside is listed as stopping with no outcome, and ends with what wasn't read
      // of it given up.
      const aside = a.driver?.reason;
      if (aside) delete a.outcome;
      a.driver = { state: "stopping", run: a.driver?.run ?? `j-${a.term}` };
      this.host.changed(a);
      if (this.take("stop_unconfirmed")) {
        a.driver = { ...a.driver, state: "unconfirmed", reason: "exit_unknown" };
        this.host.changed(a);
      } else {
        const ready = this.ready.has(a.term);
        this.end(a, true);
        if (aside) {
          const { run } = a.driver!;
          a.driver = ready
            ? { ...a.driver!, reason: aside === "session_moved" ? aside : "output_lost" }
            : { state: "failed", run, reason: "init_failed", userStopped: true };
          this.host.changed(a);
        }
      }
      return ok();
    }
    if (q.run !== undefined && q.run !== a.driver?.run) return fail("agent_state", { reason: "run_changed" });
    if (!a.driver?.resume) return refused();
    // A driver that may be on another session blocks every Resume in its box.
    if (this.host.agents().some((other) => other.box?.box === id && other.driver?.state !== "stopped"
      && (this.moved.has(other.term) || other.driver?.reason === "session_moved"))) return fail("agent_state", { reason: "session_move" });
    // The folder is checked again, and then the session (api.md §2.9).
    const folder = this.refusedFolder(a.cwd);
    if (folder) return folder;
    const failure = this.take("session_held", "scan_failed", "mode_unknown")
      ?? (q.acceptIncompleteScan ? undefined : this.take("scan_incomplete"));
    if (failure) return fail(failure);
    const run = `j-mock${++this.n}`;
    if (key) this.keys.set(key, { sig, box: id, run });
    this.successors.set(`${id}/${agent}/${a.driver.run}`, run);
    this.ready.add(a.term);
    a.driver = { state: "starting", run };
    // The user's removal was of the run they saw: this one stands in the list.
    delete a.removed;
    this.launch(a);
    if (a.driver.state === "live") this.host.resumed(a);
    // Saved, and the hub can't say so: the same key gets the run.
    if (this.take("start_unknown")) return fail("outcome_unknown");
    return ok({ run });
  }
}
