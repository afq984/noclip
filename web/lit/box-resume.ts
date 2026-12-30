import { Signal } from "signal-polyfill";
import type { Agent, HubMessage } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { notReady } from "./box-asks.ts";
import { pressLimit } from "./storage.ts";
import { shownFolder } from "./agent-start.ts";

/** A Resume with no answer is asked again unasked for this long, as a start is. */
const persist = 120_000;
/** How long the list may take to show what an answer meant. */
const listed = 30_000;

/** A tap on Resume, and what has become of it. Saved, so that it's always asked with one key. */
export type Resume = {
  key: string;
  box: string;
  agent: string;
  /** The ended run it goes on from. A new run makes the whole record history. */
  run: string;
  pressed: number;
  accept?: true | undefined;
  waiting: boolean;
  trouble?: { code: string; text: string } | undefined;
};

/** What's told of a folder that a Resume or a "Continue here" can't start in. */
export function folderTrouble(
  what: "resume" | "continue",
  why: string,
  folder: string,
  box?: string,
) {
  const at = shownFolder(folder);
  // A box has its own folders, so it's named, and the path comes last.
  const inBox =
    box === undefined
      ? undefined
      : {
          missing: `no such folder in box ${box}: ${at}`,
          not_folder: `not a folder in box ${box}: ${at}`,
          no_access: `no access in box ${box}: ${at}`,
        }[why as "missing"];
  if (inBox) return `Can’t ${what}: ${inBox}`;
  const said = {
    missing: `the folder ${at} is gone`,
    not_folder: `${at} is no longer a folder`,
    no_access: `noclip has no access to ${at}`,
    box_home: `${at} is now in a box’s home`,
  }[why as "missing"];
  return `Can’t ${what}: ${said}.`;
}

/** Why the hub refused, as the sentence goes on after "Can’t resume: " or "Not sent: ". */
function reason(
  model: HubStore,
  { box, agent }: { box: string; agent: string },
  reply: Extract<HubMessage, { t: "err" }>,
) {
  const { why, folder } = reply.detail ?? {};
  const held = model.agents.find(
    (a) => a.box?.box === box && a.box.agent === agent,
  );
  // One the list knows of is refused as any that can't be resumed (`agent_state`).
  if (reply.code === "record_missing" || held?.driver?.missingRecord)
    return "the agent's own record of this conversation is gone. Start a new agent instead.";
  // Any live process of the harness on it, which may be the user's own: none in the list.
  if (reply.code === "session_held")
    return `this conversation is open in another ${held?.harnessName ?? "program"}, perhaps in a terminal. Close it there first.`;
  if (reply.code === "agent_state" && reply.detail?.reason === "session_move") {
    const other = model.agents.find(
      (a) => a.box?.box === box && a.driver?.reason === "session_moved",
    );
    return `${other?.label || other?.name || "another agent"} may have moved to another session. Stop it first.`;
  }
  if (reply.code === "scan_failed")
    return "noclip couldn’t check what else uses this session.";
  if (reply.code === "mode_unknown")
    return "a newer version of noclip set this agent’s permissions, and this version doesn’t know them. Update noclip first.";
  if (reply.code === "box_unavailable") {
    const host = model.boxes.find((b) => b.box === box)?.kind === "host";
    return afterColon(notReady("resume", host ? "host" : "box", reply));
  }
  if (why && folder) {
    const at = model.boxes.find((b) => b.box === box);
    return afterColon(
      folderTrouble(
        "resume",
        why,
        folder,
        at && at.kind !== "host" ? at.label : undefined,
      ),
    );
  }
}
const afterColon = (said: string) => said.slice(said.indexOf(": ") + 2);

const unchecked =
  "noclip couldn’t check every program. If this conversation is still open somewhere, messages can get lost.";
const unknown = "The hub’s log says why.";

/** What's told of a Resume that was refused. */
function refusal(
  model: HubStore,
  resume: Resume,
  reply: Extract<HubMessage, { t: "err" }>,
) {
  if (reply.code === "scan_incomplete") return unchecked;
  const why = reason(model, resume, reply);
  return why ? `Can’t resume: ${why}` : `Couldn’t resume. ${unknown}`;
}
/** The same under a message that was to resume its agent (box-send.ts). */
export function resumeRefused(
  model: HubStore,
  at: { box: string; agent: string },
  reply: Extract<HubMessage, { t: "err" }>,
) {
  if (reply.code === "scan_incomplete") return `Not sent yet: ${unchecked}`;
  const why = reason(model, at, reply);
  return why
    ? `Not sent: ${why}`
    : `Not sent: couldn’t resume the agent. ${unknown}`;
}

/** Resume of a box agent's session with no message (api.md §2.9, agent.resume), as "Stop and
 * resume" asks it (catch-up.ts). A message to an ended agent asks by itself (box-send.ts). */
export class BoxResumes {
  private list = new Signal.State(new Map<string, Resume>());
  /** The latest send of each agent's Resume: an earlier one's answer and retries are dropped. */
  private sent = new Map<string, number>();
  /** Presses being saved, by agent. Every save has them; nothing shows them yet. */
  private saving = new Map<string, Resume>();

  /** What has become of Resume for the run the agent has now. */
  of(a: Agent) {
    const resume = this.list.get().get(`${a.box?.box}/${a.box?.agent}`);
    return resume && resume.run === a.driver?.run ? resume : undefined;
  }
  restore(model: HubStore, saved: Resume[] | undefined) {
    this.list.set(new Map(saved?.map((r) => [`${r.box}/${r.agent}`, r])));
  }
  reset() {
    this.list.set(new Map());
    this.saving.clear();
  }
  private save(model: HubStore, limit?: number) {
    const rows = new Map([...this.list.get(), ...this.saving]);
    return model.storage.set("agentResume", [...rows.values()], limit);
  }
  private put(model: HubStore, resume: Resume) {
    this.list.set(
      new Map(this.list.get()).set(`${resume.box}/${resume.agent}`, resume),
    );
    return this.save(model);
  }
  async press(model: HubStore, a: Agent) {
    const last = this.of(a);
    if (!a.box || !a.driver || last?.waiting) return;
    const id = `${a.box.box}/${a.box.agent}`;
    if (this.saving.has(id)) return;
    const resume: Resume = {
      // The same key until the run changes: a lost answer can't start a second one.
      key: last?.key ?? crypto.randomUUID(),
      box: a.box.box,
      agent: a.box.agent,
      run: a.driver.run,
      pressed: Date.now(),
      accept:
        last?.trouble?.code === "scan_incomplete" || last?.accept || undefined,
      waiting: true,
    };
    // Saved before it shows as under way or is sent: a reload then loses nothing the app has
    // said it's doing.
    this.saving.set(id, resume);
    await this.save(model, pressLimit);
    // The pairing ended while it was saved.
    if (this.saving.get(id) !== resume) return;
    this.saving.delete(id);
    this.list.set(new Map(this.list.get()).set(id, resume));
    await this.send(model, resume);
  }
  /** A new connection: what has no answer is asked again. */
  welcome(model: HubStore) {
    for (const resume of this.list.get().values())
      if (resume.waiting) void this.send(model, resume);
  }
  private current(resume: Resume) {
    return this.list.get().get(`${resume.box}/${resume.agent}`) === resume;
  }
  private async send(model: HubStore, resume: Resume) {
    const id = `${resume.box}/${resume.agent}`;
    const mine = (this.sent.get(id) ?? 0) + 1;
    this.sent.set(id, mine);
    const latest = () => this.sent.get(id) === mine && this.current(resume);
    const end = (trouble?: Resume["trouble"]) => {
      if (latest())
        void this.put(model, { ...resume, waiting: false, trouble });
    };
    const late = () =>
      end({
        code: "",
        text: "Can’t tell if the agent started again. Send a message to try again.",
      });
    if (Date.now() - resume.pressed > persist) return late();
    if (!model.online || !latest()) return;
    const reply = await model.askRequest({
      t: "agent.resume",
      id: model.id(),
      key: resume.key,
      box: { box: resume.box, agent: resume.agent },
      run: resume.run,
      ...(resume.accept ? { acceptIncompleteScan: true } : {}),
    });
    if (!latest()) return;
    if (!reply || (reply.t === "err" && reply.code === "outcome_unknown")) {
      setTimeout(() => {
        if (latest()) void this.send(model, resume);
      }, 2000);
      return;
    }
    // Saved, or overtaken by a crash or another tap: the list will show it.
    if (
      reply.t !== "err" ||
      (reply.code === "agent_state" && reply.detail?.reason !== "session_move")
    )
      setTimeout(end, listed);
    else end({ code: reply.code, text: refusal(model, resume, reply) });
  }
}
