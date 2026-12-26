import { boxReason, startsItself } from "../shared/box-status.ts";
import { startTakesFiles, tooManyFiles } from "./box-files.ts";
import { boxName } from "./boxes.ts";
import { isCommand, named } from "./commands.ts";
import { reportOf, reports } from "./harness.ts";
import { Signal } from "signal-polyfill";
import { boxMachine, boxRid } from "../shared/box-address.ts";
import { encodedBytes } from "../shared/box-budget.ts";
import type { Box, ModelChoice, SentFile } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import type { Refusal } from "./start-refused.ts";
import { boxText } from "./box-send.ts";
import { pressLimit } from "./storage.ts";

/** Where an agent starts: a box, or the host, and a folder as that box takes it ("" is home). */
export type Place = { box: string; folder: string };
/** A model and effort that a start names; without, as the user's own settings have it. */
export type Uses = { model?: string; effort?: string };
/** The last choices made on this device, and the last place typed, which stays listed. */
export type Choice = {
  place?: Place;
  typed?: Place;
  harness?: string;
  /** What it was called when picked: a hub met later may not list it. */
  harnessName?: string;
  /** Picked for the next start of each harness, which then has the usual one again. One
   * harness's pick never goes into another's start. */
  picks?: Record<string, Uses>;
  /** What the last start named, for "Start again…" of its agent. */
  last?: Uses & { box: string; agent: string };
};
/** A start as it's saved before it's sent, until the hub answers it. */
export type Starting = {
  key: string;
  box: string;
  harness: string;
  folder?: string;
  model?: string;
  effort?: string;
  name?: string;
  /** `files` goes on the wire as `blocks`. */
  message: { rid: string; text: string; files?: SentFile[] };
  /** When Start was pressed. */
  pressed?: number;
  /** Found too old to be sent unasked. */
  over?: boolean;
  /** Saved by the device this phone was before it paired again. It isn't sent again: the hub
   * keeps the key per device, and would start a second agent. */
  unsure?: boolean;
};

/** For now, until the council has confirmed it: a start without an answer is sent again by
 * itself for this long after the press, reloads included, and after that only when asked. */
const persist = 120_000;

/** What's saved of the starts that have no answer, one for each tab that waits: a change to one,
 * known by its key, leaves the others. One alone is saved bare. */
export type Saved = Starting | Starting[] | undefined;
const all = (saved: Saved) => [saved ?? []].flat();

// Which of them is this tab's, so that a reload takes its own back.
const tab = "hub-lit-start";
function ownStart() {
  try {
    return globalThis.sessionStorage?.getItem(tab);
  } catch {
    return null;
  }
}
function owns(key: string) {
  try {
    globalThis.sessionStorage?.setItem(tab, key);
  } catch {
    // A reload then takes the newest.
  }
}

/** The route of the screen an agent is started from, and the key of its draft. */
export const newAgent = "/new";
/** A box send's text limit (api.md §2.9). */
const textBytes = 16384;
export const tooLong = (text: string) =>
  new TextEncoder().encode(text).length > textBytes;

// The hub refuses a name with anything that hides, reorders or breaks its line; joiners and
// variation selectors may follow something visible (`ValidName`, internal/agentwire/name.go).
const shaping = /[\p{Join_Control}\p{Variation_Selector}]/u;
const hidden = /[\p{Cc}\p{Cf}\p{Cs}\p{Default_Ignorable_Code_Point}\u2800]/u;
const visible = /[\p{L}\p{N}\p{P}\p{S}]/u;
/** A line as a name may have it, or "" if it has nothing to see. */
export function cleanName(line: string) {
  let kept = "";
  let seen = false;
  for (const c of line.replace(/\s/g, " ")) {
    if (shaping.test(c) ? !seen : hidden.test(c)) continue;
    seen ||= visible.test(c);
    kept += c;
  }
  return seen ? kept.trim() : "";
}
// 64 B with the "…", as Go encodes it: all the hub takes. Where it's shown, the width cuts it.
const fits = (name: string) => encodedBytes(name) - 2 <= 61;
/** The start of a word too long for a name, cut between characters as they're seen. */
function start(word: string) {
  let kept = "";
  for (const { segment } of new Intl.Segmenter().segment(word)) {
    if (!fits(kept + segment)) break;
    kept += segment;
  }
  return kept;
}

/** What the list calls an agent the user started: the first words of the message's first line
 * with something to see, with "…" where that line is cut. "" if no name can be made of it. */
export function firstWords(text: string) {
  const line =
    text
      .split(/[\n\v\f\r\u0085\u2028\u2029]/)
      .map(cleanName)
      .find(Boolean) ?? "";
  let name = "";
  for (const word of line.split(/\s+/)) {
    const next = name ? `${name} ${word}` : word;
    if (!fits(next)) {
      const kept = name || start(word);
      return kept && `${kept}…`;
    }
    name = next;
  }
  return name;
}

/** A folder as the user reads it: "" is home, and a relative one starts there. */
export const shownFolder = (folder: string) =>
  !folder ? "~" : /^[/~]/.test(folder) ? folder : `~/${folder}`;
/** A folder as the app sends it, from how it's listed: relative to home without the `~`. */
export const homeRelative = (folder: string) =>
  folder === "~" ? "" : folder.startsWith("~/") ? folder.slice(2) : folder;
export const samePlace = (a: Place, b: Place) =>
  a.box === b.box && a.folder === b.folder;

/** The places offered: the folders of agents the user started, newest first, then the home of
 * each box that has none among them. */
export function recentPlaces(model: HubStore): Place[] {
  const boxes = new Set(model.boxes.map((b) => b.box));
  const recent: Place[] = [];
  const add = (place: Place) => {
    if (boxes.has(place.box) && !recent.some((p) => samePlace(p, place)))
      recent.push(place);
  };
  // An agent's ID begins with the time it was made.
  for (const a of [...model.agents].sort((a, b) => (a.term < b.term ? 1 : -1)))
    if (a.box && a.cwd && !a.startedBy && !a.managed && recent.length < 4)
      add({ box: a.box.box, folder: homeRelative(a.cwd) });
  for (const box of boxes)
    if (!recent.some((p) => p.box === box)) add({ box, folder: "" });
  return recent;
}

/** Whether a box takes an agent now. */
export const takesAgents = (model: HubStore, box: Box | undefined) =>
  !!box &&
  // Boxes being off says nothing of the host.
  !(model.boxSupport?.off && box.kind !== "host") &&
  // A closed box is listed with its saved phase and no router, and refuses everything.
  ((box.phase === "running" && !box.router && boxReason(box) !== "closed") ||
    startsItself(box));

const boxKind = (box: Box) => (box.kind === "host" ? "host" : "box");

/** Each harness that can be started in a box. */
export function picks(model: HubStore, box: Box | undefined) {
  return reports(model)
    .filter(
      (h) =>
        !!box &&
        box.harnesses.includes(h.kind) &&
        h.places?.includes(boxKind(box)),
    )
    .map((h) => ({ harness: h.kind, label: h.name }));
}

const runs = (model: HubStore, box: Box, harness: string) =>
  picks(model, box).some((p) => p.harness === harness);

/** Why Start can't start this harness in this box, and what would work instead: the first of
 * these that's true, or "" where none is. It names only what would work. Without a ticked box,
 * only what's true of every box is said. `label` names a harness the hub doesn't list. */
export function notThere(
  model: HubStore,
  box: Box | undefined,
  harness: string | undefined,
  label = harness,
) {
  if (!model.ready || !model.online || !model.boxSupport) return "";
  const off = model.boxSupport.off;
  // With boxes off, only the host starts anything.
  const boxes = model.boxes.filter((b) => !off || b.kind === "host");
  if (!boxes.some((b) => picks(model, b).length > 0))
    return `No agent can be started now.${off ? ` Boxes are off: ${off}` : ""}`;
  if (!box || !harness || runs(model, box, harness)) return "";
  const report = reportOf(model, harness);
  const name = report?.name ?? label;
  const here = picks(model, box)[0]?.label;
  const elsewhere = boxes.some((b) => runs(model, b, harness));
  const pick = (...ways: (string | false | undefined)[]) => {
    const named = ways.filter(Boolean);
    return named.length ? ` Pick ${named.join(" or ")}.` : "";
  };
  if (!report?.places?.length)
    return `noclip can't run ${name} now.${pick(here)}`;
  if (!here) return "No agent can be started here. Pick another place.";
  const kind = boxKind(box);
  if (!report.places.includes(kind)) {
    const other = kind === "host" ? "a box" : "Host";
    const works = boxes.some(
      (b) => boxKind(b) !== kind && runs(model, b, harness),
    );
    return `noclip can't run ${name} ${kind === "host" ? "on Host" : "in boxes"} yet.${pick(works && other, here)}`;
  }
  return `${boxName(box)} doesn't have ${name}.${pick(elsewhere && "another place", here)}`;
}

const sameUses = (a: Uses | undefined, b: Uses) =>
  a?.model === b.model && a?.effort === b.effort;

/** What of `uses` a list has: a model that isn't listed is the usual one, and the usual one's
 * levels aren't known. */
function listed(list: ModelChoice[] | undefined, uses: Uses = {}): Uses {
  // "default" is the harness's own choice, which isn't offered beside the usual one.
  const found = list?.find(
    (m) => m.value === uses.model && m.value !== "default",
  );
  if (!found) return {};
  return {
    model: found.value,
    ...(uses.effort && found.efforts?.includes(uses.effort)
      ? { effort: uses.effort }
      : {}),
  };
}

/** The boxes a start can go to now, given a connection. */
export const takingBoxes = (model: HubStore) =>
  model.boxes.filter(
    (b) => takesAgents(model, b) && picks(model, b).length > 0,
  );

/** Start (app-start-agent-ux.md). One start at a time, and one key for it until the hub
 * answers: asked again with that key, the hub makes no second agent. */
export class AgentStart {
  private record = new Signal.State<Starting | undefined>(undefined);
  private chosen = new Signal.State<Choice>({});
  private refused = new Signal.State<Refusal | undefined>(undefined);
  private left = new Signal.State(0);
  /** The agent the hub named, until it's listed. */
  private made = new Signal.State<
    { box: string; agent: string; text: string; uses: Uses } | undefined
  >(undefined);
  private sent = 0;
  /** While a press is being saved: nothing says it's under way, the field takes no typing,
   * and a second press does nothing. */
  private keeping = new Signal.State(false);
  private pressing: string | undefined;
  private arrived = false;
  /** Set once it's too late to send the start unasked. */
  private late = new Signal.State(false);
  /** While the start the user asked for again is out. */
  private trying = new Signal.State(false);
  private timer: ReturnType<typeof setTimeout> | undefined;

  /** How many files of a failed start's messages "Start again…" didn't take to the form. */
  get filesLeft() {
    return this.left.get();
  }
  leaveBehind(files: number) {
    this.left.set(files);
  }
  private other = new Signal.State(false);
  /** Whether "Start again…" left the form as it was, holding something else. */
  get draftKept() {
    return this.other.get();
  }
  keepDraft(kept: boolean) {
    this.other.set(kept);
    if (kept) this.left.set(0);
  }
  /** Once, after a start became its agent's conversation. */
  takeArrival() {
    const arrived = this.arrived;
    this.arrived = false;
    return arrived;
  }
  /** The start that still has to be answered. */
  private get asking() {
    const record = this.record.get();
    return record?.unsure ? undefined : record;
  }
  get waiting() {
    return !!this.asking || !!this.made.get();
  }
  /** What's being started. It stays in the field until the screen is the conversation. */
  get text() {
    return this.asking?.message.text ?? this.made.get()?.text;
  }
  /** Looks at the time: once the start is found too old to send unasked, that's saved, so that
   * no clock set back undoes it. */
  private check(model: HubStore) {
    const record = this.asking;
    if (!record) return;
    const age = Date.now() - (record.pressed ?? 0);
    // Far below zero the clock was set back, and the age says nothing.
    if (!record.over && age < persist && age > -10_000) return;
    this.late.set(true);
    if (record.over) return;
    this.record.set({ ...record, over: true });
    this.mark(model, record.key, { over: true });
  }
  /** Changes what's saved of the starts, as it is now: another tab may have written since. */
  private save(
    model: HubStore,
    change: (saved: Starting[]) => Starting[],
    limit?: number,
  ) {
    return model.storage.update<Saved>(
      "agentStart",
      (saved) => {
        const kept = change(all(saved));
        return kept.length > 1 ? kept : kept[0];
      },
      limit,
    );
  }
  /** One that another tab has had answered stays gone. */
  private mark(model: HubStore, key: string, changes: Partial<Starting>) {
    void this.save(model, (saved) =>
      saved.map((s) => (s.key === key ? { ...s, ...changes } : s)),
    );
  }
  private drop(model: HubStore, key: string) {
    void this.save(model, (saved) => saved.filter((s) => s.key !== key));
  }
  /** Checks now and when the two minutes are up. Called again when the app is shown: a phone
   * that slept has a timer that's behind. */
  watch(model: HubStore) {
    clearTimeout(this.timer);
    this.late.set(false);
    this.check(model);
    const record = this.asking;
    if (!record || this.late.get()) return;
    const left = (record.pressed ?? 0) + persist - Date.now();
    this.timer = setTimeout(() => this.watch(model), left);
  }
  /** The start has had no answer, and now the user says whether it's asked again. Also with
   * boxes off, where the hub looks no key up. */
  stalled(model: HubStore) {
    return (
      !!this.asking &&
      !this.trying.get() &&
      (this.late.get() || !!model.boxSupport?.off)
    );
  }
  /** "Try again": the same key, so there's no second agent. */
  async retry(model: HubStore) {
    this.trying.set(true);
    await this.send(model, true);
    this.trying.set(false);
  }
  /** "Give up": the text stays a draft. The agent may have started all the same. */
  giveUp(model: HubStore) {
    const record = this.record.get();
    this.stop();
    this.record.set(undefined);
    if (record) this.drop(model, record.key);
  }
  /** The first message of the start that's under way, by its ID. */
  get firstMessage() {
    return this.asking?.message.rid;
  }
  /** A start that may not have happened, its text back in the field. */
  get unsure() {
    return !!this.record.get()?.unsure;
  }
  /** Why the last start was refused, until the choice changes. */
  get refusal() {
    return this.refused.get();
  }
  get choice() {
    return this.chosen.get();
  }
  /** The ticked place: none until the user has picked one. */
  place(model: HubStore) {
    const starting = this.asking;
    const wanted = starting
      ? { box: starting.box, folder: starting.folder ?? "" }
      : this.chosen.get().place;
    return wanted && model.boxes.some((b) => b.box === wanted.box)
      ? wanted
      : undefined;
  }
  /** The harness the user picked last, or that of the start under way. */
  private get wanted() {
    return this.asking?.harness ?? this.chosen.get().harness;
  }
  /** The box that's asked what it offers. Before a place is ticked, the first one that can start
   * the picked harness, or any. */
  private offering(model: HubStore) {
    const place = this.place(model);
    const wanted = this.wanted;
    return (
      model.boxes.find((b) => b.box === place?.box) ??
      model.boxes.find((b) => wanted && runs(model, b, wanted)) ??
      model.boxes.find((b) => picks(model, b)[0])
    );
  }
  /** The harnesses to choose between: those that can be started in some box, and the picked one
   * whatever the hub now says of it, so that no other ever takes its place unasked. */
  choices(model: HubStore) {
    const some = new Set(
      model.boxes.flatMap((b) => picks(model, b).map((p) => p.harness)),
    );
    const wanted = this.wanted;
    const listed = reports(model);
    const all = listed
      .filter((h) => some.has(h.kind) || (some.size && h.kind === wanted))
      .map((h) => ({ harness: h.kind, label: h.name }));
    // An older hub may not list it at all.
    if (some.size && wanted && !listed.some((h) => h.kind === wanted))
      all.push({
        harness: wanted,
        label: this.chosen.get().harnessName ?? wanted,
      });
    return all;
  }
  /** The harness to start: the one picked, also where the ticked place can't start it, so that
   * no other ever starts unasked. With none picked, the place's first. */
  pick(model: HubStore) {
    const all = this.choices(model);
    const wanted =
      this.wanted ?? picks(model, this.offering(model))[0]?.harness;
    return all.find((p) => p.harness === wanted) ?? all[0];
  }
  /** Whether a start of the picked harness can name a model and effort. */
  takesModels(model: HubStore) {
    return !!reportOf(model, this.pick(model)?.harness)?.models;
  }
  /** The models a start can name there, or undefined while none are known or where the picked
   * harness takes none. The hub's lists are the box's, one for each harness; an older hub has
   * one, for the harness that takes a model. */
  offered(model: HubStore) {
    const box = this.offering(model);
    if (!box || !this.takesModels(model)) return undefined;
    return box.modelsOf ? box.modelsOf[this.pick(model)!.harness] : box.models;
  }
  /** Whether there's a model to pick: a button and its picker. A harness that's said to be as
   * set in its own settings has none until the hub lists a model for it. */
  hasModelPicker(model: HubStore) {
    if (!this.takesModels(model)) return false;
    return (
      !reportOf(model, this.pick(model)!.harness)?.asSet ||
      !!this.offered(model)?.some((m) => m.value !== "default")
    );
  }
  /** What's picked for the next start of this harness. */
  picked(harness: string) {
    return this.chosen.get().picks?.[harness];
  }
  /** The model and effort the next start names, or those of the one under way. */
  uses(model: HubStore): Uses {
    const starting = this.asking;
    if (starting) {
      const { model: named, effort } = starting;
      return {
        ...(named ? { model: named } : {}),
        ...(effort ? { effort } : {}),
      };
    }
    const harness = this.pick(model)?.harness;
    return (
      this.made.get()?.uses ??
      listed(this.offered(model), harness ? this.picked(harness) : undefined)
    );
  }
  /** Keeps a pick for the next start. Nothing is asked of anyone. Where the picked harness takes
   * no model, what was picked for one that does stays. */
  use(model: HubStore, uses: Uses) {
    if (!this.takesModels(model)) return;
    const { harness } = this.pick(model)!;
    this.choose(model, {
      picks: { [harness]: listed(this.offered(model), uses) },
    });
  }
  /** What the start that made an agent named, if this device still knows: empty for none. */
  usedBy(box: string, agent: string): Uses | undefined {
    const last = this.chosen.get().last;
    if (last?.box !== box || last.agent !== agent) return undefined;
    const { model, effort } = last;
    return {
      ...(model ? { model } : {}),
      ...(effort ? { effort } : {}),
    };
  }
  choose(model: HubStore, choice: Choice) {
    // A start is asked with what was chosen when it was pressed, until it's answered.
    if (this.saving || this.waiting) return;
    this.refused.set(undefined);
    const before = this.chosen.get();
    const { harness } = choice;
    const name =
      reportOf(model, harness)?.name ??
      (before.harness === harness ? before.harnessName : undefined);
    const changed: Choice = {
      ...choice,
      ...(harness && name ? { harnessName: name } : {}),
    };
    // Each harness's pick is its own: a change to one leaves the others.
    const merged = (into: Choice = {}): Choice => ({
      ...into,
      ...changed,
      ...(changed.picks ? { picks: { ...into.picks, ...changed.picks } } : {}),
    });
    this.chosen.set(merged(before));
    // A place whose list hasn't the picked model has the usual one.
    if (choice.place && this.takesModels(model)) {
      const { harness } = this.pick(model)!;
      const picked = this.picked(harness);
      const uses = listed(this.offered(model), picked);
      if (!sameUses(picked, uses)) {
        changed.picks = { ...changed.picks, [harness]: uses };
        this.chosen.set(merged(this.chosen.get()));
      }
    }
    // Only what was chosen here: another tab's choices since stay.
    void model.storage.update("agentChoice", merged);
  }
  /** Whether Start can be pressed with what's typed. */
  ready(model: HubStore, text: string) {
    const place = this.place(model);
    const box = takingBoxes(model).find((b) => b.box === place?.box);
    const pick = this.pick(model);
    const commands = named(reportOf(model, pick?.harness)?.commands);
    // Undefined while one is still being uploaded, or can't be.
    const files = model.boxFiles.ready(newAgent);
    return (
      !!files &&
      !tooManyFiles(model, files) &&
      // Files go to the host, and not with a command: none is left behind.
      (!files.length ||
        (startTakesFiles(model) && !isCommand(text.trim(), commands))) &&
      model.online &&
      !this.waiting &&
      !!box &&
      !!pick &&
      runs(model, box, pick.harness) &&
      !!boxText(text).trim() &&
      !tooLong(boxText(text).trim())
    );
  }
  get saving() {
    return this.keeping.get();
  }
  async press(model: HubStore, typed: string) {
    if (this.saving || !this.ready(model, typed)) return;
    const place = this.place(model)!;
    const pick = this.pick(model)!;
    const uses = this.uses(model);
    const text = boxText(typed).trim();
    const name = firstWords(text);
    const files = model.boxFiles.ready(newAgent)!;
    const record: Starting = {
      key: crypto.randomUUID(),
      box: place.box,
      harness: pick.harness,
      ...(place.folder ? { folder: place.folder } : {}),
      // Left out, the user's own settings hold.
      ...uses,
      // Left out if the message has nothing to make one of: the list shows the folder's.
      ...(name ? { name } : {}),
      // They stay in the draft until the hub has them: a refused start loses nothing.
      message: { rid: boxRid(), text, ...(files.length ? { files } : {}) },
      pressed: Date.now(),
    };
    this.choose(model, {
      place,
      harness: pick.harness,
      ...(this.takesModels(model) ? { picks: { [pick.harness]: uses } } : {}),
    });
    // Saved before it shows as under way or is sent: a reload then loses nothing the app has
    // said it's doing, and however the answer is lost, the same key is asked again.
    const mine = this.sent;
    this.keeping.set(true);
    this.pressing = record.key;
    owns(record.key);
    await this.save(model, (saved) => [...saved, record], pressLimit);
    this.keeping.set(false);
    // The pairing ended, the phone is a new device, or the app is going.
    if (mine !== this.sent) return;
    this.record.set(record);
    this.watch(model);
    await this.send(model);
  }
  /** What an earlier run saved. A start goes at the next welcome. */
  restore(model: HubStore, saved: Saved, choice: Choice | undefined) {
    const starts = all(saved);
    const own = ownStart();
    // Else the newest: its tab may be gone.
    const record =
      starts.find((s) => s.key === own) ??
      starts.sort((a, b) => (b.pressed ?? 0) - (a.pressed ?? 0))[0];
    if (record) owns(record.key);
    this.record.set(record);
    this.watch(model);
    this.chosen.set(choice ?? {});
  }
  /** Sends the start that has no answer, if the hub can take it now. */
  async send(model: HubStore, asked = false) {
    this.check(model);
    const record = this.asking;
    if (!record || (!asked && this.late.get())) return;
    // With boxes off the hub looks no key up, so it's kept for later (api.md §2.9).
    if (!model.online || !model.boxSupport || model.boxSupport.off) return;
    const mine = ++this.sent;
    const { pressed, over, unsure, message, ...request } = record;
    const { files, ...words } = message;
    const reply = await model.askRequest({
      t: "agent.start",
      id: model.id(),
      ...request,
      message: {
        ...words,
        ...(files ? { blocks: files.map((f) => ({ blob: f.blob })) } : {}),
      },
    });
    if (mine !== this.sent) return;
    if (!reply || (reply.t === "err" && reply.code === "outcome_unknown")) {
      // Asked again while the connection holds; after a drop, the next welcome asks.
      setTimeout(() => {
        if (mine === this.sent) void this.send(model);
      }, 2000);
      return;
    }
    if (reply.t === "ok" && reply.agent) {
      const uses = {
        ...(record.model ? { model: record.model } : {}),
        ...(record.effort ? { effort: record.effort } : {}),
      };
      this.made.set({
        box: record.box,
        agent: reply.agent,
        text: record.message.text,
        uses,
      });
      // The next new agent has the usual one again, unless another pick has been made since, as
      // another tab may have. A start that could name none has used none.
      const models = !!reportOf(model, record.harness)?.models;
      const last = { ...uses, box: record.box, agent: reply.agent };
      const spent = (choice: Choice = {}): Choice => ({
        ...choice,
        ...(models && sameUses(choice.picks?.[record.harness], uses)
          ? { picks: { ...choice.picks, [record.harness]: {} } }
          : {}),
        last,
      });
      this.chosen.set(spent(this.chosen.get()));
      void model.storage.update("agentChoice", spent);
      this.record.set(undefined);
      // The message is the hub's now, and is kept like any other until the agent starts on it.
      // A field that holds something else by now keeps it.
      const draft = boxText(model.drafts[newAgent] ?? "").trim();
      if (draft === record.message.text) model.dropDraft(newAgent);
      if (files) model.boxFiles.went(model, newAgent, files);
      model.boxSends.adopt(model, {
        rid: record.message.rid,
        box: record.box,
        agent: reply.agent,
        run: reply.run ?? "",
        text: record.message.text,
        ...(files ? { files } : {}),
      });
    } else {
      this.record.set(undefined);
      // Nothing was saved, so the text, the files and the choices stay.
      if (reply.t === "err") {
        // The hub says which of them it no longer has, and their chips say so.
        if (reply.code === "file_gone")
          for (const f of files ?? []) void model.boxFiles.renew(model, f.blob);
        const asked = { box: record.box, folder: record.folder ?? "" };
        this.refused.set({ ...reply, asked });
      }
    }
    this.drop(model, record.key);
    this.listed(model);
  }
  /** The list changed: the screen becomes the conversation once its agent is in it. */
  listed(model: HubStore) {
    const made = this.made.get();
    if (
      !made ||
      !model.agents.some(
        (a) => a.box?.box === made.box && a.term === made.agent,
      )
    )
      return;
    this.made.set(undefined);
    if (model.route !== newAgent) return;
    this.arrived = true;
    model.navigate(`/a/${boxMachine(made.box)}/${made.agent}`, true);
  }
  /** The phone is a new device: a start the old one saved is never asked again. */
  elsewhere(model: HubStore) {
    // A press still being saved was never sent: it's dropped, and its text stays a draft.
    const unsent = this.saving ? this.pressing : undefined;
    const record = this.asking;
    if (unsent || record) this.stop();
    if (record) this.record.set({ ...record, unsure: true });
    // None of the old device's is sent again, whichever tab pressed it.
    void this.save(model, (saved) =>
      saved
        .filter((s) => s.key !== unsent)
        .map((s) => ({ ...s, unsure: true })),
    );
  }
  /** The user emptied the field: nothing is left to warn about. */
  forget(model: HubStore) {
    const record = this.record.get();
    if (!record?.unsure) return;
    this.record.set(undefined);
    this.drop(model, record.key);
  }
  /** The app is going: the saved start is the next run's to send. */
  stop() {
    this.sent++;
    clearTimeout(this.timer);
  }
  /** The pairing ended: nothing of it is asked again. */
  reset() {
    this.stop();
    this.record.set(undefined);
    this.chosen.set({});
    this.refused.set(undefined);
    this.made.set(undefined);
    this.left.set(0);
    this.other.set(false);
  }
}
