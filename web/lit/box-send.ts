import { Signal } from "signal-polyfill";
import { boxMachine, boxRid } from "../shared/box-address.ts";
import { boxRetryMs } from "../shared/recovery.ts";
import type {
  Agent,
  BoxSendState,
  EventID,
  HubMessage,
  SentFile,
  TranscriptEvent,
} from "../shared/protocol.ts";
import { resumeRefused } from "./box-resume.ts";
import { commandOf } from "./commands.ts";
import {
  changeRefused,
  putBackComments,
  toWire,
  type Comment,
} from "./comments.ts";
import type { HubStore } from "./model.ts";
import { notSent } from "./storage.ts";
import { hasWords } from "./terminal-words.ts";

/** The text as a box's hub takes it: CR LF and CR are newlines, and the other control
 * characters it refuses, all of 0 to 31 and 127 but newline and tab, are left out. */
export const boxText = (text: string) =>
  text.replace(/\r\n?/g, "\n").replace(/(?![\n\t\u0080-\u009f])\p{Cc}/gu, "");

/** A message to a box's agent, kept from the tap until its agent has started on it or the user
 * lets it go (api.md §2.9). */
export type BoxMessage = {
  rid: string;
  box: string;
  agent: string;
  /** The agent's run at the tap. A message never moves to a later one. */
  run: string;
  /** The agent's completionSeq at the tap, which tells the hub what question it can answer. */
  seen?: number;
  /** The turn that was open at the tap. */
  turn?: string;
  text: string;
  /** The pictures and files the hub keeps for this message. */
  files?: SentFile[];
  /** The comments on lines sent with this message. */
  comments?: Comment[];
  createdAt: number;
  /** The last event that its conversation showed at the tap. Without one it wasn't on screen. */
  after?: EventID;
  /** Posted at least once, so the hub may have it. */
  posted?: true;
  /** What the hub last said of it. */
  state?: BoxSendState;
  /** It went inside `agent.start`, which saves it: it's asked about and never posted. */
  first?: true;
  /** To be tried again: the hub said "not now", or no answer told what became of it. */
  notNow?: { tries: number; at: number; due: number };
  /** It was sent to an ended agent, which it asks the hub to resume: `run` is the ended one until
   * the hub names the run that holds it. `anyway` is the user's yes after `scan_incomplete`. */
  resumes?: { anyway?: true } | undefined;
  /** That resume was refused, so it wasn't sent: the sentence under it. */
  notResumed?: { text: string; anyway?: true } | undefined;
  /** Every attempt so far had an answer that saved nothing, so it can still be cancelled. */
  unsaved?: boolean;
  /** The hub rejected the request with this code, and saved nothing. */
  rejected?: string;
  /** The user's own Stop ended the run it was for. */
  ownStop?: true;
  /** Written by the device this phone was before it paired again. This one neither posts it nor
   * asks about it: the hub would answer "none" and get it a second time. */
  elsewhere?: true;
};
export type SavedBoxSends = {
  device?: string | undefined;
  since: number;
  messages: BoxMessage[];
};

/** A send still `sending` after this is said to be unconfirmed. */
const late = 30_000;
/** One still `queued` after this waits for something, and can be taken back. */
const moment = 1000;

/** How long after `started` the app's copy still waits, while connected, for the conversation
 * to show the message. It may never: the conversation may not be open or readable, and of messages in
 * one row that the hub can't tell apart only the last one's `uid` is there. */
const awaited = 10_000;

export const started = (s: BoxSendState | undefined) =>
  !!s?.receipt?.includes("started");

const cancelled = (s: BoxSendState) =>
  s.state === "done" && s.outcome === "cancelled";

/** The messages to boxes' agents: a list and a cursor of their own. */
/** Whether the run that holds the message is over, by the agent as it's listed. With no answer
 * that named it, the run of one that resumed its agent isn't known. */
export function runOver(a: Agent | undefined, m: BoxMessage) {
  const state = a?.driver?.state;
  return (
    (!m.resumes && a?.driver?.run !== m.run) ||
    state === "stopped" ||
    state === "failed"
  );
}

/** What refuses a message itself, also one that asks for a resume: told as any message's. The
 * hub resumes first, so such a message can be refused with its agent going. A resume refused for
 * its folder is `bad_request` too, with details. */
const ofMessage = ["not_found", "bad_request", "rid_conflict"];

export class BoxSends {
  private list = new Signal.State<BoxMessage[]>([]);
  /** What this tab has added to the list, changed or taken from it: all that it writes into
   * the store, which other tabs write too. */
  private added = new Set<string>();
  private changed = new Set<string>();
  private removed = new Set<string>();
  private tick = new Signal.State(0);
  private since = 0;
  private device: string | undefined;
  /** The messages being posted, each with whether every attempt before this one saved nothing. */
  private posting = new Map<string, boolean>();
  /** The agent's and box's record when each "not now" was last looked at. */
  private records = new Map<string, string>();
  /** The messages the hub says are `queued` or `sending`, each with the wait until it has been
   * so for a while: the first can then be taken back, and the second is called late. */
  private going = new Map<
    string,
    { state: string; timer: ReturnType<typeof setTimeout> }
  >();
  private overdue = new Set<string>();
  /** The messages the agent has started on, each with the wait until its copy goes anyway. */
  private leaving = new Map<string, ReturnType<typeof setTimeout>>();
  /** The `uid`s of the user's messages that a conversation has shown, also one that's been left
   * since. */
  private seen = new Set<string>();
  /** The messages the hub is asked to give back. */
  private taking = new Set<string>();
  private timer: ReturnType<typeof setTimeout> | undefined;
  /** Replies to requests of an earlier connection or pairing are ignored. */
  private generation = 0;

  get all() {
    return this.list.get();
  }
  get cursor() {
    return this.since;
  }
  /** How many the hub isn't known to have. */
  get unsent() {
    return this.all.filter(
      (m) => !m.state && !m.first && !m.rejected && !m.notResumed,
    ).length;
  }
  of(a: Agent | undefined) {
    const at = a?.box;
    return at
      ? this.all.filter((m) => m.box === at.box && m.agent === at.agent)
      : [];
  }
  /** Whether one of this device's messages to the agent waits that is such, up to and with `rid`. */
  waits(a: Agent | undefined, is: (m: BoxMessage) => boolean, rid?: string) {
    const all = this.of(a);
    const end = rid ? all.findIndex((m) => m.rid === rid) + 1 : all.length;
    return all.slice(0, end).some((m) => m.state?.state === "queued" && is(m));
  }
  /** Whether a command waits that gets a turn of its own: what comes after it waits for that. */
  aloneWaits(model: HubStore, a: Agent | undefined, rid?: string) {
    const list = model.commands.taken(model, a);
    return this.waits(a, (m) => !!commandOf(m.text, list)?.alone, rid);
  }
  /** Whether its line says "Sending…": from the tap, unless there's no connection, or the hub
   * has put off it or the one it waits behind. One put off stays held through its retries,
   * or the line would flicker at each. None is posted while a tapped notification is
   * checked, so only one posted before that still reads so. */
  sendingNow(model: HubStore, m: BoxMessage) {
    const ahead = this.all.find(
      (x) =>
        x.box === m.box &&
        x.agent === m.agent &&
        !(x.state || x.first || x.rejected || x.notResumed || x.elsewhere),
    );
    return model.online && !m.notNow && !ahead?.notNow;
  }
  unconfirmed(m: BoxMessage) {
    this.tick.get();
    return m.state?.state === "sending" && this.overdue.has(m.rid);
  }
  /** Notes what the user's own Stop left unsent or unfinished, while the list still says that
   * it was theirs: a Resume takes that back. */
  listed(model: HubStore) {
    let noted = false;
    for (const m of this.all) {
      if (m.ownStop) continue;
      const d = model.agents.find(
        (a) => a.box?.box === m.box && a.box.agent === m.agent,
      )?.driver;
      if (d?.userStopped && d.run === m.run) {
        this.change(m.rid, { ownStop: true });
        noted = true;
      }
    }
    if (noted) void this.save(model);
  }
  /** Whether to offer Cancel: for a message that has waited in the hub for a moment, as most
   * go at once, or that the hub can't have. "wait" while it's asked for the one, or while the
   * other, which it has put off, is being tried again, as that try may be the one it saves.
   * None for a new agent's first message, which goes once the agent is up. */
  cancellable(model: HubStore, m: BoxMessage): "yes" | "wait" | undefined {
    this.tick.get();
    if (m.state)
      return m.state.state !== "queued" ||
        !this.overdue.has(m.rid) ||
        m.first ||
        m.elsewhere
        ? undefined
        : model.online && !this.taking.has(m.rid)
          ? "yes"
          : "wait";
    const clean = this.posting.get(m.rid);
    if (clean !== undefined) return clean && m.notNow ? "wait" : undefined;
    if (m.posted) return m.notNow && m.unsaved ? "yes" : undefined;
    // None for one on its way, so that its row doesn't change under the finger.
    return this.sendingNow(model, m) ? undefined : "yes";
  }

  restore(model: HubStore, saved: SavedBoxSends | undefined) {
    this.device = saved?.device;
    this.since = saved?.since ?? 0;
    this.list.set(saved?.messages ?? []);
    for (const m of this.all) {
      if (m.state) this.time(m.rid, m.state);
      if (started(m.state)) {
        model.terminalWords.taken(model, m.rid);
        this.leave(model, m.rid);
      }
    }
  }
  /** A message another tab has added stays, and one that another has taken out stays out. */
  private async save(model: HubStore) {
    const { device, since, all: mine } = this;
    const added = [...this.added],
      changed = [...this.changed];
    let kept: Set<string> | undefined;
    const done = await model.storage.update(
      "boxSends",
      (stored?: SavedBoxSends): SavedBoxSends => {
        const theirs = stored?.messages ?? [];
        const messages = [
          ...theirs
            .filter((t) => !this.removed.has(t.rid))
            .map(
              (t) =>
                (changed.includes(t.rid) &&
                  mine.find((m) => m.rid === t.rid)) ||
                t,
            ),
          ...mine.filter(
            (m) =>
              added.includes(m.rid) && !theirs.some((t) => t.rid === m.rid),
          ),
        ];
        kept = new Set(messages.map((m) => m.rid));
        return { device, since, messages };
      },
    );
    if (done) {
      for (const rid of added) this.added.delete(rid);
      for (const rid of changed) this.changed.delete(rid);
      // One that was stored before, and isn't now, another tab has taken out.
      if (kept)
        for (const { rid } of mine)
          if (!added.includes(rid) && !kept.has(rid)) this.drop(rid);
    }
    return done;
  }
  private find(rid: string) {
    return this.all.find((m) => m.rid === rid);
  }
  private change(rid: string, changes: Partial<BoxMessage>) {
    this.changed.add(rid);
    this.list.set(
      this.all.map((m) => (m.rid === rid ? { ...m, ...changes } : m)),
    );
  }
  forget(model: HubStore, id: string, name: string) {
    const all = this.all.filter((m) => m.box === id);
    const n = all.filter(
      (m) => !m.state && !m.first && !m.rejected && !m.notResumed,
    ).length;
    if (n)
      model.error = () => {
        const listed = model.boxes.find((box) => box.box === id);
        const unsent =
          n === 1 ? "1 message wasn't sent." : `${n} messages weren't sent.`;
        if (listed?.deletion) return `${name} wasn't fully deleted. ${unsent}`;
        return `${name} ${listed ? "is being" : "was"} deleted, so ${unsent}`;
      };
    for (const m of all) this.drop(m.rid);
    if (all.length) void this.save(model);
  }
  private drop(rid: string) {
    this.removed.add(rid);
    this.list.set(this.all.filter((m) => m.rid !== rid));
    this.records.delete(rid);
    this.settled(rid);
    clearTimeout(this.leaving.get(rid));
    this.leaving.delete(rid);
  }
  /** The agent has started on it, and the conversation on screen doesn't show it yet. */
  private leave(model: HubStore, rid: string) {
    if (this.leaving.has(rid)) return;
    this.leaving.set(
      rid,
      setTimeout(() => {
        // Without a connection the conversation can't bring it: `welcome` counts anew.
        const m = model.authenticated ? this.find(rid) : undefined;
        if (m) this.dismiss(model, m);
      }, awaited),
    );
  }

  asDevice(model: HubStore, device: string) {
    if (this.device === device) return;
    if (this.device !== undefined) {
      this.generation++;
      this.posting.clear();
      this.since = 0;
      // One the agent has started on arrived: nothing is left to say of it.
      for (const m of this.all) if (started(m.state)) this.drop(m.rid);
      for (const m of this.all) this.changed.add(m.rid);
      this.list.set(
        this.all.map(({ notNow, ...m }) => ({ ...m, elsewhere: true })),
      );
    }
    this.device = device;
    void this.save(model);
  }
  /** A new connection. `version` is the hub's highest for this device, if it says. */
  welcome(model: HubStore, version: number | undefined) {
    this.generation++;
    this.posting.clear();
    // The page has to come first again, however long there was no connection.
    for (const m of this.all)
      if (started(m.state)) {
        clearTimeout(this.leaving.get(m.rid));
        this.leaving.delete(m.rid);
        this.leave(model, m.rid);
      }
    // A hub that reports less than the cursor has lost records.
    if (version !== undefined && version < this.since) this.since = 0;
    // One try after the connection is back, though not within 5 s of the last.
    this.list.set(
      this.all.map((m) =>
        m.notNow
          ? { ...m, notNow: { ...m.notNow, due: m.notNow.at + 5000 } }
          : m,
      ),
    );
    this.ask(
      model,
      this.all.filter((m) => !m.elsewhere && (m.state || m.first)),
    );
    this.pump(model);
  }
  private ask(model: HubStore, messages: BoxMessage[]) {
    for (let at = 0; at < messages.length; at += 50)
      model.send({
        t: "send.query",
        id: model.id(),
        rids: messages.slice(at, at + 50).map((m) => m.rid),
      });
  }

  /** False if the field has to keep the text: nothing was left of it once cleaned, or it's
   * `inField` and was neither saved nor sent. */
  async press(
    model: HubStore,
    a: Agent,
    typed: string,
    inField = false,
    /** The message this one is sent again in place of. */
    from?: string,
    files?: SentFile[],
    comments?: Comment[],
    /** Resume it though not every program could be checked. */
    anyway?: boolean,
  ) {
    let text = boxText(typed);
    if (!text.trim()) {
      if (!files?.length && !comments?.length) return false;
      text = "";
    }
    const rid = this.add(model, a, text, files, comments, anyway);
    model.terminalWords.carry(model, rid, a.box!, text, from);
    const saved = await this.save(model);
    this.pump(model);
    const m = this.find(rid);
    // Queued, it would be sent later with its text still in the field.
    if (saved === false && inField && m && !m.posted) {
      this.drop(rid);
      void this.save(model);
      model.error = notSent(model.online);
      return false;
    }
    return true;
  }
  private add(
    model: HubStore,
    a: Agent,
    text: string,
    files?: SentFile[],
    comments?: Comment[],
    anyway?: boolean,
  ) {
    const rid = boxRid();
    const page = model.page?.key === a.conv?.key ? model.page : undefined;
    this.added.add(rid);
    this.list.set([
      ...this.all,
      {
        rid,
        box: a.box!.box,
        agent: a.box!.agent,
        run: a.driver?.run ?? "",
        seen: a.completionSeq,
        ...(a.turn ? { turn: a.turn } : {}),
        ...(a.driver?.resume
          ? { resumes: anyway ? { anyway: true } : {} }
          : {}),
        text,
        ...(files?.length ? { files } : {}),
        ...(comments?.length ? { comments } : {}),
        createdAt: Date.now(),
        ...(page ? { after: page.events.at(-1)?.id ?? "0:0" } : {}),
      },
    ]);
    return rid;
  }
  /** Takes over the first message of an agent the hub has started, so that it's kept and its
   * fate shown like any other. A second call for the same `rid` does nothing. Resolves to
   * whether it's saved. */
  adopt(
    model: HubStore,
    first: Pick<BoxMessage, "rid" | "box" | "agent" | "run" | "text" | "files">,
    /** What the hub pushed of it before the reply to the start said it was ours. */
    early?: BoxSendState,
  ) {
    if (this.find(first.rid)) return this.save(model);
    const m: BoxMessage = {
      ...first,
      createdAt: Date.now(),
      after: "0:0",
      posted: true,
      first: true,
    };
    this.added.add(m.rid);
    this.list.set([...this.all, m]);
    const saved = this.save(model);
    if (early) this.receive(model, early);
    if (this.find(m.rid)) this.ask(model, [m]);
    return saved;
  }

  receive(model: HubStore, state: BoxSendState, changed = false) {
    // Only a push moves the cursor: a reply can overtake an earlier one.
    if (!state.re && state.version > this.since) {
      this.since = state.version;
      changed = true;
    }
    const m = this.find(state.rid);
    if (!m) model.agentStart.heard(model, state);
    if (m && !m.elsewhere) {
      if (started(state)) model.terminalWords.taken(model, m.rid);
      if (state.state === "none" && started(m.state)) {
        this.drop(m.rid);
        changed = true;
      } else if (state.state === "none") {
        // The hub had it and no longer does. It isn't posted again: it may have arrived.
        if (m.state || m.first) {
          this.change(m.rid, {
            state: {
              t: "box.send.state",
              rid: m.rid,
              version: m.state?.version ?? 0,
              at: Date.now(),
              state: "done",
              outcome: "unconfirmed",
            },
          });
          changed = true;
        }
      } else if (!m.state || state.version > m.state.version) {
        // `started` can overtake the conversation's event on a slow link, so the copy
        // goes now only if the conversation shows it, or never will.
        const uid = state.promptUid;
        const at = model.agent?.box;
        const here = at?.box === m.box && at.agent === m.agent;
        const shown =
          (!!uid && this.seen.has(uid)) ||
          (here && model.page?.events.some((e) => e.uid === uid));
        if (started(state) && (!uid || shown)) this.drop(m.rid);
        // Given back while the user is still there: else it keeps its line, with Edit.
        else if (here && this.taking.has(m.rid) && cancelled(state))
          this.edit(model, m);
        else {
          const { notNow, rejected, unsaved, ...rest } = m;
          this.changed.add(m.rid);
          this.list.set(
            this.all.map((x) => (x === m ? { ...rest, state } : x)),
          );
          this.time(m.rid, state);
          if (started(state)) this.leave(model, m.rid);
        }
        changed = true;
      }
    }
    if (changed) void this.save(model);
    // The list can name the Stop before the message's state comes.
    this.listed(model);
    this.pump(model);
  }
  private time(rid: string, state: BoxSendState) {
    if (this.going.get(rid)?.state === state.state) return;
    this.settled(rid);
    if (state.state !== "queued" && state.state !== "sending") return;
    const timer = setTimeout(
      () => {
        this.overdue.add(rid);
        this.tick.set(this.tick.get() + 1);
      },
      state.state === "queued" ? moment : late,
    );
    this.going.set(rid, { state: state.state, timer });
  }
  private settled(rid: string) {
    clearTimeout(this.going.get(rid)?.timer);
    this.going.delete(rid);
    this.overdue.delete(rid);
  }

  private record(model: HubStore, m: BoxMessage) {
    const a = model.agents.find(
      (a) => a.box?.box === m.box && a.box.agent === m.agent,
    );
    const box = model.boxes.find((b) => b.box === m.box);
    return JSON.stringify([
      a?.driver,
      a?.status,
      a?.queued,
      box?.phase,
      box?.router,
      box?.reason,
    ]);
  }
  /** Posts what can be posted: each agent's oldest without a state, the next once it has one.
   * Called whenever the list of agents or boxes changes, too. */
  pump(model: HubStore) {
    clearTimeout(this.timer);
    if (!model.online || model.waitingForBoxes) return;
    const agents = new Set<string>();
    let next = Infinity;
    for (const m of this.all) {
      if (m.state || m.first || m.rejected || m.notResumed || m.elsewhere)
        continue;
      if (this.refused(model, m)) {
        this.change(m.rid, { rejected: "no_changes" });
        void this.save(model);
        continue;
      }
      // Posted without its resume it would only be refused. One the hub may have is posted all
      // the same, to learn what became of it.
      if (
        m.resumes &&
        !model.boxSupport?.sendResumes &&
        (!m.posted || m.unsaved)
      ) {
        this.change(m.rid, {
          resumes: undefined,
          notResumed: { text: "Not sent: reload noclip first." },
        });
        void this.save(model);
        continue;
      }
      const agent = `${m.box}/${m.agent}`;
      if (agents.has(agent)) continue;
      agents.add(agent);
      if (this.posting.has(m.rid)) continue;
      if (m.notNow) {
        let { due } = m.notNow;
        const record = this.record(model, m);
        // A change of the agent or its box gets one try, a second later.
        if (this.records.has(m.rid) && this.records.get(m.rid) !== record) {
          due = Math.min(due, Math.max(Date.now() + 1000, m.notNow.at + 5000));
          this.change(m.rid, { notNow: { ...m.notNow, due } });
        }
        this.records.set(m.rid, record);
        if (due > Date.now()) {
          next = Math.min(next, due);
          continue;
        }
      }
      void this.post(model, m.rid);
    }
    if (next < Infinity)
      this.timer = setTimeout(() => this.pump(model), next - Date.now());
  }
  /** A comment on a change goes only to a hub that has offered changes: an older one passes the
   * anchor over and takes it for a comment on the file of that path. Asked in `pump`, which runs
   * only after a welcome, and a `post` under way stops at the next one. */
  private refused(model: HubStore, m: BoxMessage) {
    return changeRefused(model, m.box, m.comments ?? []);
  }
  private async post(model: HubStore, rid: string) {
    const m = this.find(rid)!;
    const generation = this.generation;
    const clean = !m.posted || !!m.unsaved;
    this.posting.set(rid, clean);
    // Recorded before it goes: from then on the hub may have it.
    this.change(rid, { posted: true, unsaved: false });
    await this.save(model);
    if (generation !== this.generation) return;
    // Without a connection, or taken out in another tab: it doesn't go.
    if (!model.online || !this.find(rid)) {
      this.posting.delete(rid);
      return this.pump(model);
    }
    const reply = await model.askRequest({
      t: "box.send",
      id: model.id(),
      rid,
      box: m.box,
      agent: m.agent,
      kind: "text",
      aim: { run: m.run, ...(m.seen === undefined ? {} : { seen: m.seen }) },
      ...(m.resumes && model.boxSupport?.sendResumes
        ? {
            resume: true,
            ...(m.resumes.anyway ? { acceptIncompleteScan: true } : {}),
          }
        : {}),
      clientAt: model.now,
      heldMs: Math.max(0, Date.now() - m.createdAt),
      payload: {
        text: m.text,
        ...(m.files ? { blocks: m.files.map((f) => ({ blob: f.blob })) } : {}),
        ...(m.comments
          ? {
              comments: m.comments.map((c) =>
                toWire(c, !!model.boxSupport?.comments?.selection),
              ),
            }
          : {}),
      },
    });
    if (generation !== this.generation) return;
    this.posting.delete(rid);
    this.tick.set(this.tick.get() + 1);
    this.answered(model, rid, clean, reply);
  }
  private answered(
    model: HubStore,
    rid: string,
    clean: boolean,
    reply?: HubMessage,
  ) {
    const m = this.find(rid);
    if (!m) return this.pump(model);
    if (reply?.t === "box.send.state") {
      // Saved in one step with the state: the new run without it would be posted again, under
      // the same rid as another request.
      if (reply.run) this.change(rid, { run: reply.run, resumes: undefined });
      return this.receive(model, reply, !!reply.run);
    }
    // Whether the answer says that the hub saved nothing.
    const refused =
      reply?.t === "err" &&
      reply.code !== "outcome_unknown" &&
      reply.code !== "internal";
    if (refused && !reply.retry)
      this.change(
        rid,
        m.resumes && (reply.detail || !ofMessage.includes(reply.code))
          ? {
              resumes: undefined,
              notResumed: {
                text: resumeRefused(model, m, reply),
                ...(reply.code === "scan_incomplete" ? { anyway: true } : {}),
              },
            }
          : { rejected: reply.code },
      );
    // With the connection gone, the next welcome posts it again.
    else if (reply || model.online) {
      const tries = (m.notNow?.tries ?? 0) + 1;
      const at = Date.now();
      this.change(rid, {
        notNow: { tries, at, due: at + boxRetryMs(tries) },
        unsaved: clean && refused,
      });
      this.records.set(rid, this.record(model, m));
    }
    void this.save(model);
    this.pump(model);
  }

  /** Cancels a message, and puts its text back in the draft. If the agent got it first,
   * its line says so. */
  async takeBack(model: HubStore, m: BoxMessage) {
    const now = this.find(m.rid);
    if (!now || this.cancellable(model, now) !== "yes") return;
    if (!now.state) return this.edit(model, now);
    const generation = this.generation;
    this.taking.add(m.rid);
    this.tick.set(this.tick.get() + 1);
    const reply = await model.askRequest({
      t: "send.cancel",
      id: model.id(),
      rid: m.rid,
    });
    if (reply?.t === "box.send.state" && generation === this.generation)
      this.receive(model, reply);
    this.taking.delete(m.rid);
    this.tick.set(this.tick.get() + 1);
  }
  /** Puts a message's text back in the draft, to be changed and sent or not. */
  edit(model: HubStore, m: BoxMessage) {
    // Where the field already holds a terminal's words, they are the newer ones, and stay the
    // ones it's for.
    if (!hasWords(model.draft)) model.terminalWords.back(model, m.rid);
    model.setDraft([model.draft, m.text].filter(Boolean).join("\n"));
    if (m.files) model.boxFiles.putBack(model, model.draftKey, m.files);
    if (m.comments)
      putBackComments(
        model,
        { m: boxMachine(m.box), term: m.agent },
        m.comments,
      );
    this.dismiss(model, m);
  }
  /** Drops one that was never posted, or one the user has seen the end of. */
  dismiss(model: HubStore, m: BoxMessage) {
    this.drop(m.rid);
    model.storage.tellRemoved([m.rid]);
    void this.save(model);
    this.pump(model);
  }
  /** Drops what another tab's user has cancelled, edited, sent again or let go. */
  removedElsewhere(model: HubStore, ids: string[]) {
    for (const rid of ids) if (this.find(rid)) this.drop(rid);
    this.pump(model);
  }
  /** A new message with the same text, aimed at the run the agent has now. */
  async again(model: HubStore, m: BoxMessage, anyway?: boolean) {
    const a = model.agent;
    // A newer receipt while confirming invalidates the offer the user saw.
    if (!a?.box || !this.of(a).includes(m)) return;
    this.drop(m.rid);
    model.storage.tellRemoved([m.rid]);
    await this.press(
      model,
      a,
      m.text,
      false,
      m.rid,
      m.files,
      m.comments,
      anyway,
    );
  }

  /** The app is going: what's kept is the next run's. */
  stop() {
    this.generation++;
    clearTimeout(this.timer);
    for (const { timer } of this.going.values()) clearTimeout(timer);
    this.going.clear();
    for (const timer of this.leaving.values()) clearTimeout(timer);
    this.leaving.clear();
  }
  /** A conversation's events have come. */
  showed(events: TranscriptEvent[]) {
    for (const e of events)
      if (e.kind === "user" && e.uid) this.seen.add(e.uid);
  }
  /** Whether a conversation has shown the message itself. The harness has it then, so the app's
   * copy doesn't come back when another conversation is on screen. */
  wasShown(m: BoxMessage) {
    return !!m.state?.promptUid && this.seen.has(m.state.promptUid);
  }
  reset() {
    this.seen.clear();
    this.stop();
    this.posting.clear();
    this.taking.clear();
    this.records.clear();
    this.overdue.clear();
    this.device = undefined;
    this.since = 0;
    this.added.clear();
    this.changed.clear();
    this.removed.clear();
    this.list.set([]);
  }
}
