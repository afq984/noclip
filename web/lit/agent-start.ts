import { boxReason, startsItself } from "../shared/box-status.ts";
import { startTakesFiles, tooManyFiles } from "./box-files.ts";
import { boxName } from "./boxes.ts";
import { cannotRun, isCommand, reported } from "./commands.ts";
import { reportOf, reports } from "./harness.ts";
import { Signal } from "signal-polyfill";
import { boxMachine, boxRid } from "../shared/box-address.ts";
import { encodedBytes } from "../shared/box-budget.ts";
import type {
  Agent,
  BoxSendState,
  Box,
  ModelChoice,
  SentFile,
} from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import type { Refusal } from "./start-refused.ts";
import { boxText } from "./box-send.ts";
import { pressLimit } from "./storage.ts";

/** Where an agent starts: a box, or the host, and a folder as that box takes it ("" is home). */
export type Place = { box: string; folder: string };
/** A model and effort that a start names; without, as the user's own settings have it. */
export type Uses = { model?: string; effort?: string };
/** New agent's draft: the words and files, and what they'd start. It's saved as one record, so
 * that words never come back under another harness; of two tabs, the last to write it wins. With
 * it go the last choices made and the last place typed, which stays listed. */
export type Choice = {
  place?: Place | undefined;
  typed?: Place | undefined;
  harness?: string;
  /** What it was called when picked: a hub met later may not list it. */
  harnessName?: string | undefined;
  /** Picked for the next start of each harness, which then has the usual one again. One
   * harness's pick never goes into another's start. */
  picks?: Record<string, Uses>;
  /** What the last start named, for "Start again…" of its agent. */
  last?: Uses & { box: string; agent: string };
  text?: string;
  /** Which of the files kept for `newDraft` are this draft's. */
  files?: string[];
  /** The start whose message this is, if it's a start's. */
  from?: string | undefined;
  /** The user has done something to it since. */
  edited?: boolean;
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
  /** Why the hub refused it. Its message stays until it's sent again or discarded. */
  refused?: Refusal;
  /** What the hub said of the message before its reply said whose it is. */
  early?: BoxSendState;
};

/** For now, until the council has confirmed it: a start without an answer is sent again by
 * itself for this long after the press, reloads included, and after that only when asked. */
const persist = 120_000;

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

/** The route of the screen an agent is started from. */
export const newAgent = "/new";
/** What its draft's files are kept by. Not the route, by which an app from before these records
 * kept the draft: it must not read this one. */
export const newDraft = "new-agent";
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
  !folder
    ? "~"
    : folder.startsWith("/") || folder === "~" || folder.startsWith("~/")
      ? folder
      : `~/${folder}`;
/** A folder as the app sends it, from how it's listed: relative to home without the `~`. */
export const homeRelative = (folder: string) => {
  if (folder === "~") return "";
  const rest = folder.startsWith("~/") ? folder.slice(2) : folder;
  // A folder may itself be named "~": without its home in front it would read as the home.
  return rest === "~" || rest.startsWith("~/") ? folder : rest;
};
export const samePlace = (a: Place, b: Place) =>
  a.box === b.box && a.folder === b.folder;

/** The folder offered in a box where the user has started no agent. The hub makes it as the
 * agent starts, so that nobody has to. */
const starter = "work";

/** The hub offers Resume of an agent that was ready once, however it ended. */
const neverReady = (a: Pick<Agent, "driver">) =>
  a.driver?.state === "failed" && !a.driver.resume;

/** Whether agents were started in a folder and none became ready there. */
export function deadPlace(model: HubStore, place: Place) {
  const there = model.agents.filter(
    (a) =>
      a.box?.box === place.box && homeRelative(a.cwd ?? "") === place.folder,
  );
  return there.length > 0 && there.every(neverReady);
}

/** Where the user started agents, newest first. */
export const usedPlaces = (model: HubStore): Place[] =>
  // An agent's ID begins with the time it was made.
  [...model.agents]
    .sort((a, b) => (a.term < b.term ? 1 : -1))
    .flatMap((a) =>
      a.box && a.cwd && !a.startedBy && !neverReady(a)
        ? [{ box: a.box.box, folder: homeRelative(a.cwd) }]
        : [],
    );

/** A box's mounted folders that a start can name now. */
export const mountedPlaces = (box: Box): Place[] =>
  (box.bindMounts ?? []).flatMap((m) =>
    m.at && !m.state ? [{ box: box.box, folder: m.at }] : [],
  );

/** The row of a box's bind mounts whose folder this is, or is in. */
const mountOf = (box: Box | undefined, folder: string) =>
  box?.bindMounts?.find(
    ({ at }) => at && (folder === at || folder.startsWith(`${at}/`)),
  );

/** The folder on Host that a box's folder is, if it's in one that's mounted: as listed, or
 * until the box stops. Of one that's left out, to come or not to be told, nothing is claimed. */
export function mountedFrom(box: Box | undefined, folder: string) {
  const mount = mountOf(box, folder);
  if (!mount || (mount.state && mount.state !== "removed")) return undefined;
  return mount.path + folder.slice(mount.at!.length);
}

/** Whether the box's list says that the mount this folder is in is left out. A list with no
 * row for the folder says nothing: the hub may not have been able to read what's mounted. */
export const notMounted = (box: Box | undefined, folder: string) =>
  mountOf(box, folder)?.state === "out";

/** The place ticked for a user who has started nothing yet: their only box's, once it takes
 * agents. Never the host's, which is always the user's own pick. */
export function firstPlace(model: HubStore): Place | undefined {
  const own = (boxes: Box[]) => boxes.filter((b) => b.kind !== "host");
  const [box] = own(takingBoxes(model));
  if (
    !model.ready ||
    !box ||
    own(model.boxes).length !== 1 ||
    usedPlaces(model).length
  )
    return undefined;
  const mounts = mountedPlaces(box);
  return mounts.length > 1
    ? undefined
    : (mounts[0] ?? { box: box.box, folder: starter });
}

/** Where most of the last 30 agents that the user started ran, at most five places, most first
 * and among equals the newer. The last one's is always among them, so that one-off places don't
 * push out the everyday ones. */
function everydayPlaces(used: Place[]) {
  const counted = new Map<string, { place: Place; agents: number }>();
  for (const place of used.slice(0, 30)) {
    const key = JSON.stringify([place.box, place.folder]);
    const had = counted.get(key);
    if (had) had.agents++;
    else counted.set(key, { place, agents: 1 });
  }
  // A map keeps the order of its keys, and sorting keeps that of equals: the newer first.
  const places = [...counted.values()]
    .sort((a, b) => b.agents - a.agents)
    .slice(0, 5)
    .map((c) => c.place);
  const last = used[0];
  if (last && !places.some((p) => samePlace(p, last)))
    places.splice(-1, 1, last);
  return places;
}

/** The places offered: the everyday ones, then one for each box that has none among them: where
 * its own last agent ran, or the starter. The host has its home. Offer up to three mounted
 * folders before an unused starter, after any places already used. */
export function recentPlaces(model: HubStore): Place[] {
  const boxes = new Set(model.boxes.map((b) => b.box));
  const recent: Place[] = [];
  const add = (place: Place) => {
    if (boxes.has(place.box) && !recent.some((p) => samePlace(p, place)))
      recent.push(place);
  };
  const used = usedPlaces(model);
  for (const place of everydayPlaces(used.filter((p) => boxes.has(p.box))))
    add(place);
  for (const { box, kind } of model.boxes)
    if (!recent.some((p) => p.box === box))
      add(
        (kind !== "host" && used.find((p) => p.box === box)) || {
          box,
          folder: kind === "host" ? "" : starter,
        },
      );
  for (const box of model.boxes) {
    const mounts = mountedPlaces(box)
      .slice(0, 3)
      .filter((p) => !recent.some((r) => samePlace(r, p)));
    const own = recent.map((p) => p.box).lastIndexOf(box.box);
    const tried = used.some((p) => p.box === box.box);
    recent.splice(tried ? own + 1 : own, 0, ...mounts);
  }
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

/** Each harness that can be started in a box. One that a stopped box was given since is there: its
 * next start is the one that's offered. */
export function picks(model: HubStore, box: Box | undefined) {
  return reports(model)
    .filter(
      (h) =>
        !!box &&
        box.phase !== "deleting" &&
        (box.harnesses.includes(h.kind) ||
          (box.phase === "stopped" && box.addedHarnesses?.includes(h.kind))) &&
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
  if (
    box.addedHarnesses?.includes(harness) &&
    report.places.includes(boxKind(box))
  )
    return `${boxName(box)} has ${name} from its next start.`;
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
/** What a start names, and nothing else of it. */
const named = ({ model, effort }: Uses): Uses => ({
  ...(model ? { model } : {}),
  ...(effort ? { effort } : {}),
});
/** Two copies of the same words as one that keeps all there is in either. */
const both = (a = "", b = "") =>
  a.includes(b) ? a : b.includes(a) ? b : `${a}\n\n${b}`;
/** Whether a draft is the very one a start sent, or that start's message given back and not
 * touched since. Only such a one may be emptied or written over for the start. */
const itsOwn = (draft: Choice, start: Starting) =>
  draft.from === start.key && !draft.edited;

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
  private read = new Signal.State(false);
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
    return record?.unsure || record?.refused ? undefined : record;
  }
  get waiting() {
    return !!this.asking || !!this.made.get();
  }
  /** Whether New agent takes no input: until what's saved has been read, which anything done
   * before would be written over or lost to, and while a start is under way. */
  get held() {
    return !this.read.get() || this.saving || this.waiting;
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
  /** Changes what's saved of the starts, each known by its key, as it is now: another tab may
   * have written since. */
  private save(
    model: HubStore,
    change: (saved: Starting[]) => Starting[],
    limit?: number,
  ) {
    return model.storage.update<Starting[]>(
      "newStarts",
      (saved = []) => change(saved),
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
  /** The draft as it is, with the harness it shows. */
  private form(model: HubStore): Choice {
    const draft = this.chosen.get();
    const files = model.boxFiles.of(newDraft).map((f) => f.id);
    const shown = (draft.text || files.length) && this.pick(model);
    return {
      ...draft,
      ...(shown ? { harness: shown.harness, harnessName: shown.label } : {}),
      files,
    };
  }
  /** Saves the draft whole. For what the user does here: what only happens to a tab leaves
   * another's draft in place. */
  saveDraft(model: HubStore) {
    this.chosen.set({ ...this.chosen.get(), edited: true });
    void model.storage.set("newForm", this.form(model));
  }
  /** Saves a start's message as the draft again, into an empty one or its own. Newer words stay,
   * and the start keeps the message. Not once another tab has had the start answered, or has
   * discarded it. */
  private saveBack(model: HubStore, record: Starting) {
    const back = this.form(model);
    void model.storage.rewrite(["newForm", "newStarts"], (stored) => {
      const saved = stored.newForm as Choice | undefined;
      const starts = stored.newStarts as Starting[] | undefined;
      const room =
        !(saved?.text || saved?.files?.length) || itsOwn(saved, record);
      return room && starts?.some((s) => s.key === record.key)
        ? { newForm: back }
        : {};
    });
  }
  /** The words of New agent's draft. */
  get words() {
    return this.chosen.get().text ?? "";
  }
  write(model: HubStore, text: string) {
    if (!this.read.get()) return;
    this.chosen.set({ ...this.chosen.get(), text });
    // A start given back is discarded with its words.
    const record = this.record.get();
    if (!text && record && (record.unsure || record.refused)) {
      this.record.set(undefined);
      this.drop(model, record.key);
      this.chosen.set({ ...this.chosen.get(), from: undefined });
    }
    this.saveDraft(model);
  }
  /** Puts a start's message in the draft, as it was asked. */
  private hold(model: HubStore, record: Starting) {
    const { box, folder = "", harness, message } = record;
    const before = this.chosen.get();
    this.chosen.set({
      ...before,
      text: message.text,
      place: { box, folder },
      harness,
      harnessName:
        reportOf(model, harness)?.name ??
        (before.harness === harness ? before.harnessName : undefined),
      picks: { ...before.picks, [harness]: named(record) },
      from: record.key,
      edited: false,
    });
    // The ones kept for it already are shown again, and not kept a second time.
    const blobs = new Set(message.files?.map((f) => f.blob));
    model.boxFiles.only(
      newDraft,
      model.boxFiles
        .of(newDraft)
        .flatMap((f) => (blobs.has(f.blob!) ? [f.id] : [])),
    );
    model.boxFiles.putBack(model, newDraft, message.files ?? []);
    this.refused.set(record.refused);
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
    this.chosen.set({ ...this.chosen.get(), from: undefined });
    this.saveDraft(model);
  }
  /** Keeps what the hub pushes of the first message of the start under way. */
  heard(model: HubStore, state: BoxSendState) {
    const record = this.asking;
    if (record?.message.rid !== state.rid) return;
    if ((record.early?.version ?? -1) >= state.version) return;
    this.record.set({ ...record, early: state });
    this.mark(model, record.key, { early: state });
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
    return wanted &&
      model.boxes.some((b) => b.box === wanted.box && b.phase !== "deleting")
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
    if (starting) return named(starting);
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
    return named(last);
  }
  /** A folder no agent became ready in isn't remembered, unless words wait to be sent there. */
  forgetDead(model: HubStore) {
    const { place, typed, text } = this.chosen.get();
    if (text || model.boxFiles.of(newDraft).length) return;
    // One that's offered anyway, as the home, stays ticked.
    const offered = recentPlaces(model);
    const dead = (p: Place | undefined) =>
      !!p && deadPlace(model, p) && !offered.some((o) => samePlace(o, p));
    if (dead(place) || dead(typed))
      this.assume(model, {
        ...(dead(place) ? { place: undefined } : {}),
        ...(dead(typed) ? { typed: undefined } : {}),
      });
  }
  /** What the user chose: it's kept. */
  choose(model: HubStore, choice: Choice) {
    // A start is asked with what was chosen when it was pressed, until it's answered.
    if (this.held) return;
    this.assume(model, choice);
    this.saveDraft(model);
  }
  /** What the app chooses by itself, for this tab alone: saved, it would write over a draft
   * that another tab has written since this one read it. */
  assume(model: HubStore, choice: Choice) {
    if (this.held) return;
    const refused = this.refused.get();
    this.refused.set(undefined);
    const before = this.chosen.get();
    const { harness } = choice;
    const name =
      reportOf(model, harness)?.name ??
      (before.harness === harness ? before.harnessName : undefined);
    // Each harness's pick is its own: a change to one leaves the others.
    const merged = (into: Choice, { picks, ...rest }: Choice): Choice => ({
      ...into,
      ...rest,
      ...(picks ? { picks: { ...into.picks, ...picks } } : {}),
    });
    // Nor is a folder the hub refused, once another place is ticked.
    const forget =
      refused?.detail?.reason === "folder" &&
      choice.place &&
      !samePlace(choice.place, refused.asked) &&
      before.typed &&
      samePlace(before.typed, refused.asked);
    this.chosen.set({
      ...merged(forget ? { ...before, typed: undefined } : before, choice),
      ...(harness && name ? { harnessName: name } : {}),
    });
    // A place whose list hasn't the picked model has the usual one.
    if (choice.place && this.takesModels(model)) {
      const { harness } = this.pick(model)!;
      const uses = listed(this.offered(model), this.picked(harness));
      this.chosen.set(
        merged(this.chosen.get(), { picks: { [harness]: uses } }),
      );
    }
  }
  /** What's wrong with a first message that names a command. `off`: it can't be one. */
  commandTrouble(model: HubStore, text: string) {
    const report = reportOf(model, this.pick(model)?.harness);
    if (!report) return;
    return cannotRun(
      text.trim(),
      reported(report),
      report.terminalOnly,
      report.name,
      true,
    );
  }
  /** Whether Start can be pressed with what's typed. */
  ready(model: HubStore, text: string) {
    const place = this.place(model);
    const box = takingBoxes(model).find((b) => b.box === place?.box);
    const pick = this.pick(model);
    const commands = reported(reportOf(model, pick?.harness));
    // Undefined while one is still being uploaded, or can't be.
    const files = model.boxFiles.ready(newDraft);
    return (
      this.read.get() &&
      !!files &&
      !tooManyFiles(model, files) &&
      !this.commandTrouble(model, text)?.off &&
      // Files cannot go with a command: none is left behind.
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
    const files = model.boxFiles.ready(newDraft)!;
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
    // One given back and now sent again makes way for this.
    const given = this.record.get()?.key;
    this.record.set(undefined);
    this.choose(model, {
      place,
      harness: pick.harness,
      ...(this.takesModels(model) ? { picks: { [pick.harness]: uses } } : {}),
    });
    // Until the user touches it again, the draft is this start's message.
    this.chosen.set({
      ...this.chosen.get(),
      from: record.key,
      edited: false,
    });
    void model.storage.set("newForm", this.form(model));
    // Saved before it shows as under way or is sent: a reload then loses nothing the app has
    // said it's doing, and however the answer is lost, the same key is asked again.
    const mine = this.sent;
    this.keeping.set(true);
    this.pressing = record.key;
    owns(record.key);
    await this.save(
      model,
      (saved) => [...saved.filter((s) => s.key !== given), record],
      pressLimit,
    );
    this.keeping.set(false);
    // The pairing ended, the phone is a new device, or the app is going.
    if (mine !== this.sent) return;
    this.record.set(record);
    this.watch(model);
    await this.send(model);
  }
  /** At the first load with these records: takes over what an app from before them kept, `text`
   * being its draft here. What's taken goes from where it was in the same write that stores it
   * anew, so that of two tabs that load at once the later keeps what the first has. A draft
   * with words or files that's already here stays, and the older words with their own,
   * unless it has them already. `form` and `starts` are what was read, shown if nothing can
   * be written. True if the words were taken. */
  async takeOver(
    model: HubStore,
    text: string | undefined,
    form: Choice | undefined,
    starts: Starting[] | undefined,
  ) {
    const files = [newDraft, newAgent].flatMap((key) =>
      model.boxFiles.of(key).map((f) => f.id),
    );
    // What was worked out and not written isn't shown: its words would be without their files.
    const read = [form, starts] as const;
    let taken = false;
    const written = await model.storage.rewrite(
      ["newForm", "newStarts", "agentChoice", "agentStart", "drafts"],
      (stored) => {
        form = stored.newForm as Choice | undefined;
        starts = stored.newStarts as Starting[] | undefined;
        const start = stored.agentStart as Starting | undefined;
        const changes: Record<string, unknown> = {};
        if (start) {
          if (!starts?.some((s) => s.key === start.key))
            starts = [...(starts ?? []), start];
          changes.newStarts = starts;
          changes.agentStart = undefined;
        }
        const drafts = {
          ...(stored.drafts as Record<string, string> | undefined),
        };
        // This page's copy and the database's differ where one couldn't be written.
        const words = both(text, drafts[newAgent]);
        // A place picked while the words couldn't be taken is no draft of its own.
        if (form?.text || form?.files?.length) {
          // Still where they were, though this draft has them: the app ended before the
          // journal let them go. Theirs still is a file this draft lacks.
          const here =
            words &&
            form.text?.includes(words) &&
            model.boxFiles
              .of(newAgent)
              .every((f) => form?.files?.includes(f.id));
          if (!here) return changes;
          taken = true;
          delete drafts[newAgent];
          return { ...changes, drafts };
        }
        if (form && !words && !model.boxFiles.of(newAgent).length)
          return changes;
        // An older app left the message it waited on in the field, an unsure one's too.
        const its =
          start &&
          (start.unsure
            ? words || files.length
            : boxText(words).trim() === start.message.text);
        form = {
          ...(stored.agentChoice as Choice | undefined),
          ...form,
          ...(words ? { text: words } : {}),
          files,
          ...(its ? { from: start.key } : {}),
        };
        taken = true;
        delete drafts[newAgent];
        return {
          ...changes,
          newForm: form,
          newStarts: starts ?? [],
          agentChoice: undefined,
          drafts,
        };
      },
    );
    // Only once the draft that lists them is stored: else they wait for the next load.
    if (
      written &&
      model.boxFiles.of(newAgent).some((f) => form?.files?.includes(f.id))
    )
      model.boxFiles.move(model, newAgent, newDraft);
    this.restore(model, ...(written ? ([form, starts] as const) : read));
    return written && taken;
  }
  /** What an earlier run saved. A start goes at the next welcome. */
  restore(model: HubStore, draft: Choice | undefined, starts: Starting[] = []) {
    this.read.set(true);
    this.chosen.set(draft ?? {});
    const own = ownStart();
    const newest = [...starts].sort(
      (a, b) => (b.pressed ?? 0) - (a.pressed ?? 0),
    );
    // Else the one whose message the draft holds; else one still waiting, whose tab may be
    // gone; and one given back, where there's room.
    const record =
      starts.find((s) => s.key === own) ??
      starts.find((s) => s.key === draft?.from) ??
      newest.find((s) => !s.unsure && !s.refused) ??
      (draft?.text || draft?.files?.length ? undefined : newest[0]);
    // What was written over a message given back stays.
    const written =
      record && draft?.from === record.key && (record.unsure || record.refused);
    if (record) {
      owns(record.key);
      this.record.set(record);
      this.refused.set(record.refused);
    }
    // The files kept are every tab's: the draft's own are those it lists.
    if (record && !written) this.hold(model, record);
    else model.boxFiles.only(newDraft, draft?.files ?? []);
    this.watch(model);
  }
  /** Sends the start that has no answer, if the hub can take it now. */
  async send(model: HubStore, asked = false) {
    this.check(model);
    const record = this.asking;
    if (!record || (!asked && this.late.get())) return;
    // With boxes off the hub looks no key up, so it's kept for later (api.md §2.9).
    if (!model.online || !model.boxSupport || model.boxSupport.off) return;
    const mine = ++this.sent;
    const { pressed, over, unsure, refused, early, message, ...request } =
      record;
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
    if (reply.t === "err") {
      // The hub says which of the files it no longer has, and their chips say so.
      const why = {
        ...reply,
        asked: { box: record.box, folder: record.folder ?? "" },
      };
      const back = { ...record, refused: why };
      this.record.set(back);
      this.mark(model, record.key, { refused: why });
      // Nothing was saved: the text, the files and the choices are the draft again.
      this.hold(model, back);
      this.saveBack(model, back);
      if (reply.code === "file_gone")
        for (const f of files ?? []) void model.boxFiles.renew(model, f.blob);
      return;
    }
    const last = this.record.get()?.early;
    this.record.set(undefined);
    if (reply.t !== "ok" || !reply.agent) {
      this.drop(model, record.key);
      this.listed(model);
      return;
    }
    const uses = named(record);
    this.made.set({
      box: record.box,
      agent: reply.agent,
      text: record.message.text,
      uses,
    });
    // The next new agent has the usual pick again, and only the draft that was sent is emptied:
    // one written since, in another tab too, stays.
    const models = !!reportOf(model, record.harness)?.models;
    const done = (draft: Choice = {}): Choice => ({
      ...draft,
      ...(models && sameUses(draft.picks?.[record.harness], uses)
        ? { picks: { ...draft.picks, [record.harness]: {} } }
        : {}),
      ...(itsOwn(draft, record)
        ? { text: "", files: [], from: undefined }
        : {}),
      last: { ...uses, box: record.box, agent: reply.agent! },
    });
    this.chosen.set(done(this.chosen.get()));
    // The message is the hub's now, and is kept like any other until the agent starts on it.
    const saved = model.boxSends.adopt(
      model,
      {
        rid: record.message.rid,
        box: record.box,
        agent: reply.agent,
        run: reply.run ?? "",
        text: record.message.text,
        ...(files ? { files } : {}),
      },
      last,
    );
    this.listed(model);
    // What it was made from goes only once it's saved: else the start is asked again.
    if (!(await saved)) return;
    let kept: string[] = [];
    const cleared = await model.storage.rewrite(
      ["newForm", "newStarts"],
      (stored) => {
        const form = done(stored.newForm as Choice | undefined);
        kept = form.files ?? [];
        const starts = (stored.newStarts ?? []) as Starting[];
        return {
          newForm: form,
          newStarts: starts.filter((s) => s.key !== record.key),
        };
      },
    );
    // Unwritten, the saved draft and start still have them.
    if (files && cleared) model.boxFiles.went(model, newDraft, files, kept);
  }
  /** The list changed: the screen becomes the conversation once its agent is in it. */
  listed(model: HubStore) {
    const made = this.made.get();
    if (!made) return;
    const box = model.boxes.find((b) => b.box === made.box);
    // An agent whose box was deleted meanwhile never comes.
    if (!box || box.phase === "deleting") return this.made.set(undefined);
    if (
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
    if (record) {
      this.record.set({ ...record, unsure: true });
      this.saveBack(model, record);
    }
    // None of the old device's is sent again, whichever tab pressed it.
    void this.save(model, (saved) =>
      saved
        .filter((s) => s.key !== unsent)
        .map((s) => ({ ...s, unsure: true })),
    );
  }
  /** The app is going: the saved start is the next run's to send. */
  stop() {
    this.sent++;
    clearTimeout(this.timer);
  }
  /** The pairing ended: nothing of it is asked again. New agent still takes input: what was
   * saved is deleted, and pairing again in this page reads nothing anew. */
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
