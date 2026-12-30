import { Signal } from "signal-polyfill";
import { boxRid, isBoxTarget } from "../shared/box-address.ts";
import { boxRetryMs, recoveryText } from "../shared/recovery.ts";
import type {
  Agent,
  Ask,
  AskAnswer,
  BoxQuestion,
  BoxSendState,
  HubMessage,
} from "../shared/protocol.ts";
import { lostTrack } from "./driver-word.ts";
import type { HubStore } from "./model.ts";

export type AnswerPayload =
  | { answers: AskAnswer[] }
  | { text: string }
  /** A plan's approval. A text for a plan says what to change, and never approves it. */
  | { approve: true };

/** An answer to a box agent's question, kept from the tap until the hub says what became of it
 * (api.md §2.9). The hub takes one answer to a question, the first it saved. */
export type BoxAnswer = {
  rid: string;
  box: string;
  agent: string;
  /** The agent's run at the tap. An answer never moves to a later one. */
  run: string;
  /** The question as it was answered, so that its card stays until the outcome is known. */
  question: BoxQuestion;
  payload: AnswerPayload;
  /** The labels picked, for the receipt. */
  chose: string[];
  /** The turn that asked, so that the receipt goes with it. */
  turn?: string | undefined;
  createdAt: number;
  /** The draft it was written in, where a typed answer that isn't used goes back. */
  draft?: string | undefined;
  /** How often it was to be tried again: the hub said "not now". */
  tries?: number;
  outcome?: BoxSendState | undefined;
};

/** An agent the hub lists at a box's address: asked and answered by `questions`, never `ask`. */
export const asksByQuestions = (
  a: Agent | undefined,
): a is Agent & { box: NonNullable<Agent["box"]> } =>
  !!a?.box && isBoxTarget(a.m);

/** `draft` with `words` below what it holds, after an empty line. */
export const below = (draft = "", words: string) =>
  draft.trim() ? `${draft.trimEnd()}\n\n${words}` : words;

/** The box's question as the terminals' card takes one (ask.ts). Its options have places, not
 * keys, and nothing but `ask.fetch` can complete it. */
export function boxAsk(q: BoxQuestion): Ask {
  return {
    id: q.id,
    kind: "question",
    source: "hook",
    tool: { name: "AskUserQuestion", kind: "question" },
    parsed: true,
    openedAt: q.since,
    asOf: q.since,
    options: [],
    hash: q.id,
    inputSha: "",
    exact: "",
    title: q.parts[0]?.question ?? "",
    questions: q.parts.map((part) => ({
      ...(part.header ? { header: part.header } : {}),
      question: part.question,
      multiSelect: !!part.multiple,
      options: part.options ?? [],
    })),
    more: !!(q.clipped || q.moreParts),
  };
}

/** A send still unsettled after this is said to be unconfirmed. */
const late = 30_000;

/** How long a question that was answered elsewhere stays off, listed or not. */
const relisted = 5_000;

/** Outcomes after which the question takes no answer of ours any more. */
const gone = new Set([
  "question_gone",
  "question_answered",
  "agent_gone",
  "run_changed",
]);
/** Whether the card stays, for the user to send again. */
export const openAgain = (a: BoxAnswer) => {
  const s = a.outcome;
  if (!s || (s.state !== "done" && s.state !== "none")) return false;
  if (s.state === "none") return true;
  return (
    s.outcome !== "delivered" &&
    s.outcome !== "unconfirmed" &&
    s.outcome !== "unknown" &&
    !gone.has(s.reason ?? "")
  );
};
const settled = (a: BoxAnswer) =>
  a.outcome?.state === "done" || a.outcome?.state === "none";
/** Whether a settled answer is known not to have counted. */
const unused = (a: BoxAnswer) =>
  a.outcome?.state === "none" ||
  openAgain(a) ||
  (a.outcome?.state === "done" && gone.has(a.outcome.reason ?? ""));

export const unsent = "Your answer didn’t reach the agent. Send it again.";

/** What became of an answer, in the UX lead's words; nothing while that isn't known. */
export function outcomeWords(
  a: BoxAnswer,
): { lead: string; label?: string; tail?: string } | undefined {
  const s = a.outcome;
  if (!s || (s.state !== "done" && s.state !== "none")) return;
  if (s.state === "none") return { lead: unsent };
  if (s.outcome === "delivered") {
    if ("approve" in a.payload) return { lead: "You approved the plan" };
    if (a.question.kind === "plan") return { lead: "You asked for changes" };
    return "text" in a.payload || a.payload.answers.some((x) => x.text)
      ? { lead: "You typed an answer" }
      : { lead: "You chose ", label: a.chose.join(", ") };
  }
  if (s.outcome === "unconfirmed" || s.outcome === "unknown")
    return { lead: "Can’t tell if your answer counted." };
  if (s.reason === "question_gone")
    return { lead: "The question is gone, so your answer wasn’t used." };
  if (s.reason === "question_answered")
    return s.by
      ? { lead: "Already answered from ", label: s.by }
      : { lead: "Already answered on another device." };
  if (s.reason === "agent_gone")
    return { lead: "The agent ended, so your answer wasn’t used." };
  if (s.reason === "run_changed")
    return { lead: "The agent was restarted, so your answer wasn’t used." };
  if (s.reason === "not_written") return { lead: unsent };
  return { lead: recoveryText({ ...s, t: "send.state" }) };
}

export class BoxAnswers {
  private list = new Signal.State<BoxAnswer[]>([]);
  private tick = new Signal.State(0);
  private posting = new Set<string>();
  private overdue = new Set<string>();
  private timers = new Map<string, ReturnType<typeof setTimeout>[]>();
  /** Whether there was text in the field when a question was first seen: it was written for
   * something else, so it's never sent as the answer. Forgotten with the app, which then takes
   * whatever is in the field as written before. */
  private before = new Map<string, boolean>();
  /** The question each agent's field was last looked at with. */
  private seen = new Map<string, string>();
  /** Questions that an answer of ours has settled, though the list may name them a moment more. */
  private done = new Set<string>();
  private returns = new Set<ReturnType<typeof setTimeout>>();
  /** Replies to requests of an earlier connection or pairing are ignored. */
  private generation = 0;

  /** The last answer given to this agent. */
  of(a: Agent | undefined) {
    const at = a?.box;
    return at
      ? this.list
          .get()
          .findLast((x) => x.box === at.box && x.agent === at.agent)
      : undefined;
  }
  /** The one on its way, if any. */
  pending(a: Agent | undefined) {
    const last = this.of(a);
    return last && !settled(last) ? last : undefined;
  }
  unconfirmed(x: BoxAnswer) {
    this.tick.get();
    return this.overdue.has(x.rid);
  }

  /** The question that the card and the field are for: the one whose answer is on its way, else
   * the oldest open that no answer of ours has settled. */
  current(a: Agent | undefined): BoxQuestion | undefined {
    this.tick.get();
    if (!asksByQuestions(a)) return;
    // One that noclip has lost track of takes no answer. One already on its way stays until
    // the hub says what became of it.
    return (
      this.pending(a)?.question ??
      (lostTrack(a)
        ? undefined
        : a.questions?.find((q) => !this.done.has(q.id)))
    );
  }

  /**
   * What Send does while this agent waits: `answer` replies to the whole card (to a plan: says
   * what to change), `message` sends a message, which waits behind the question, and `wait` the
   * same for what can't be answered here. Undefined with no question open. Asked at every draw, so that a question is seen with
   * the field as it was when it came. Text answers only a question that was on the card while it
   * was typed: what's in the field when another takes the card is a message.
   */
  mode(a: Agent, draft: string): "answer" | "message" | "wait" | undefined {
    const q = this.current(a);
    if (!q) return;
    if (!q.kind) return "wait";
    const at = `${a.box!.box}/${a.box!.agent}`;
    const came = this.seen.get(at) !== q.id;
    this.seen.set(at, q.id);
    if (!draft) this.before.set(q.id, false);
    else if (came || !this.before.has(q.id)) this.before.set(q.id, true);
    const pending = this.pending(a);
    return pending?.question.id === q.id || this.before.get(q.id)
      ? "message"
      : "answer";
  }

  /** What becomes of what's written on a question's card: it stays while the question is `open`;
   * an answer of ours `used` it, or may have; else it's `unused`. */
  card(a: Agent, question: string): "open" | "used" | "unused" {
    const x = this.list
      .get()
      .findLast(
        (x) =>
          x.box === a.box?.box &&
          x.agent === a.box.agent &&
          x.question.id === question,
      );
    if (x && !settled(x)) return "open";
    if (!this.done.has(question) && a.questions?.some((q) => q.id === question))
      return "open";
    return x && !unused(x) ? "used" : "unused";
  }
  /** Words put into an agent's field were written before its other questions took the card:
   * they never answer one. */
  putThere(a: Agent | undefined, from: string) {
    for (const q of a?.questions ?? [])
      if (q.id !== from) this.before.set(q.id, true);
  }

  private save(model: HubStore) {
    return model.storage.set(
      "boxAnswers",
      this.list.get().filter((x) => !settled(x)),
    );
  }
  restore(model: HubStore, saved: BoxAnswer[] | undefined) {
    this.list.set(saved ?? []);
    for (const x of this.list.get()) this.time(x);
  }
  private find(rid: string) {
    return this.list.get().find((x) => x.rid === rid);
  }
  private change(rid: string, changes: Partial<BoxAnswer>) {
    this.list.set(
      this.list.get().map((x) => (x.rid === rid ? { ...x, ...changes } : x)),
    );
  }
  forget(model: HubStore, id: string) {
    for (const a of this.list.get()) if (a.box === id) this.drop(a.rid);
    void this.save(model);
  }
  private drop(rid: string) {
    this.clear(rid);
    this.list.set(this.list.get().filter((x) => x.rid !== rid));
  }
  private clear(rid: string) {
    this.timers.get(rid)?.forEach(clearTimeout);
    this.timers.delete(rid);
    this.overdue.delete(rid);
  }
  private time(x: BoxAnswer) {
    const wait = Math.max(0, x.createdAt + late - Date.now());
    this.timers.set(x.rid, [
      setTimeout(() => {
        this.overdue.add(x.rid);
        this.tick.set(this.tick.get() + 1);
      }, wait),
    ]);
  }

  /** An answer isn't held for later: it goes now or not at all. */
  press(
    model: HubStore,
    a: Agent,
    question: BoxQuestion,
    payload: AnswerPayload,
    chose: string[] = [],
  ) {
    if (!model.online || this.pending(a)) return false;
    const x: BoxAnswer = {
      rid: boxRid(),
      box: a.box!.box,
      agent: a.box!.agent,
      run: a.driver?.run ?? "",
      question,
      payload,
      chose,
      turn: a.turn,
      createdAt: Date.now(),
      draft: model.draftKey,
    };
    // The one before has been said: only the newest is shown.
    for (const old of this.list.get())
      if (old.box === x.box && old.agent === x.agent) this.drop(old.rid);
    this.list.set([...this.list.get(), x]);
    this.time(x);
    if ("text" in payload)
      model.terminalWords.carry(model, x.rid, x, payload.text);
    void this.save(model).then(() => this.post(model, x.rid));
    return true;
  }
  private async post(model: HubStore, rid: string) {
    const x = this.find(rid);
    if (!x || settled(x) || this.posting.has(rid)) return;
    // Nothing was saved and there's no connection: the card opens again.
    if (!model.online) {
      if (x.tries) this.settle(model, rid, undefined);
      return;
    }
    const generation = this.generation;
    this.posting.add(rid);
    const reply = await model.askRequest({
      t: "box.send",
      id: model.id(),
      rid,
      box: x.box,
      agent: x.agent,
      kind: "ask",
      aim: { run: x.run, question: x.question.id },
      clientAt: model.now,
      heldMs: Math.max(0, Date.now() - x.createdAt),
      payload: x.payload,
    });
    if (generation !== this.generation) return;
    this.posting.delete(rid);
    this.answered(model, rid, reply);
  }
  private answered(model: HubStore, rid: string, reply?: HubMessage) {
    const x = this.find(rid);
    if (!x || settled(x)) return;
    if (reply?.t === "box.send.state") return this.receive(model, reply);
    if (
      reply?.t === "err" &&
      !reply.retry &&
      reply.code !== "outcome_unknown" &&
      reply.code !== "internal"
    )
      return this.settle(model, rid, {
        t: "box.send.state",
        rid,
        version: 0,
        at: Date.now(),
        state: "done",
        outcome: "refused",
      });
    // Nothing was saved: it's posted again. Else whether the hub has it isn't known, and it's
    // asked, never posted again; without a connection, `welcome` asks.
    if (reply?.t === "err" && reply.retry) {
      const tries = (x.tries ?? 0) + 1;
      this.change(rid, { tries });
      this.timers
        .get(rid)
        ?.push(setTimeout(() => void this.post(model, rid), boxRetryMs(tries)));
    } else if (model.online)
      model.send({ t: "send.query", id: model.id(), rids: [rid] });
  }
  /** No state: the hub has nothing of it, and the card opens again. */
  private settle(model: HubStore, rid: string, state?: BoxSendState) {
    const x = this.find(rid);
    if (!x) return;
    // Only now is it known that the agent has what an answer said.
    if (state?.state === "done" && state.outcome === "delivered")
      model.terminalWords.taken(model, rid);
    this.clear(rid);
    this.change(rid, {
      outcome: state ?? {
        t: "box.send.state",
        rid,
        version: 0,
        at: Date.now(),
        state: "none",
      },
    });
    const now = this.find(rid)!;
    if (!openAgain(now)) this.done.add(x.question.id);
    // Where nothing of the answer that was first was written, the question takes another (api.md):
    // if the hub goes on listing it, it's shown again.
    if (state?.state === "done" && state.reason === "question_answered")
      this.returns.add(
        setTimeout(() => {
          this.done.delete(x.question.id);
          // What's in the field by now was written for the next question.
          this.before.delete(x.question.id);
          this.tick.set(this.tick.get() + 1);
        }, relisted),
      );
    // Typed in the field and not used: it goes back there, to be sent or not.
    if (unused(now) && "text" in x.payload)
      this.putBack(model, x, x.payload.text);
    model.closeAnswers();
    void this.save(model);
  }
  /** Into the draft it came from, below what's there, also where the user has gone elsewhere. */
  private putBack(model: HubStore, x: BoxAnswer, text: string) {
    const key = x.draft ?? model.draftKey;
    const whole = below(model.drafts[key], text);
    model.terminalWords.back(model, x.rid);
    const a = model.agents.find(
      (a) => a.box?.box === x.box && a.box.agent === x.agent,
    );
    this.putThere(a, x.question.id);
    if (key === model.draftKey) model.setDraft(whole);
    else model.putDraft(key, whole);
  }
  receive(model: HubStore, state: BoxSendState) {
    const x = this.find(state.rid);
    if (!x || settled(x)) return;
    if (state.state === "done" || state.state === "none")
      this.settle(model, x.rid, state);
  }
  /** A new connection: the hub is asked what it has. It isn't posted again by itself. */
  welcome(model: HubStore) {
    this.generation++;
    this.posting.clear();
    const rids = this.list
      .get()
      .filter((x) => !settled(x))
      .map((x) => x.rid);
    if (rids.length) model.send({ t: "send.query", id: model.id(), rids });
  }
  stop() {
    this.generation++;
    this.returns.forEach(clearTimeout);
    this.returns.clear();
    for (const timers of this.timers.values()) timers.forEach(clearTimeout);
    this.timers.clear();
  }
  reset() {
    this.stop();
    this.posting.clear();
    this.overdue.clear();
    this.before.clear();
    this.seen.clear();
    this.done.clear();
    this.list.set([]);
  }
}
