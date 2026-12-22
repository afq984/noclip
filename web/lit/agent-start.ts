import { Signal } from "signal-polyfill";
import { boxMachine, boxRid } from "../shared/box-address.ts";
import { encodedBytes } from "../shared/box-budget.ts";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import type { Refusal } from "./start-refused.ts";

/** Where an agent starts: a box, or the host, and a folder as that box takes it ("" is home). */
export type Place = { box: string; folder: string };
/** The last choices made on this device. */
export type Choice = { place?: Place; harness?: string; model?: string };
/** A start as it's saved before it's sent, until the hub answers it. */
export type Starting = {
  key: string;
  box: string;
  harness: string;
  folder?: string;
  model?: string;
  name?: string;
  message: { rid: string; text: string };
  /** Saved by the device this phone was before it paired again. It isn't sent again: the hub
   * keeps the key per device, and would start a second agent. */
  unsure?: boolean;
};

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
function clean(line: string) {
  let kept = "";
  let seen = false;
  for (const c of line.replace(/\s/g, " ")) {
    if (shaping.test(c) ? !seen : hidden.test(c)) continue;
    seen ||= visible.test(c);
    kept += c;
  }
  return seen ? kept.trim() : "";
}
// 64 B with the "…", as Go encodes it, and short enough for a row.
const fits = (name: string, most: number) =>
  [...name].length <= most && encodedBytes(name) - 2 <= 61;
/** The start of a word too long for a name, cut between characters as they're seen. */
function start(word: string) {
  let kept = "";
  for (const { segment } of new Intl.Segmenter().segment(word)) {
    if (!fits(kept + segment, 16)) break;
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
      .map(clean)
      .find(Boolean) ?? "";
  let name = "";
  for (const word of line.split(/\s+/)) {
    const next = name ? `${name} ${word}` : word;
    if (!fits(next, 39)) {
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
const same = (a: Place, b: Place) => a.box === b.box && a.folder === b.folder;

/** The places offered: the folders of agents the user started, newest first, then the home of
 * each box that has none among them. One `chosen` some other way is put first; choosing one that
 * is listed moves nothing. */
export function places(
  model: HubStore,
  ...chosen: (Place | undefined)[]
): Place[] {
  const boxes = new Set(model.boxes.map((b) => b.box));
  const recent: Place[] = [];
  const add = (place: Place) => {
    if (boxes.has(place.box) && !recent.some((p) => same(p, place)))
      recent.push(place);
  };
  // An agent's ID begins with the time it was made.
  for (const a of [...model.agents].sort((a, b) => (a.term < b.term ? 1 : -1)))
    if (a.box && a.cwd && !a.startedBy && !a.managed && recent.length < 4)
      add({ box: a.box.box, folder: homeRelative(a.cwd) });
  for (const box of boxes)
    if (!recent.some((p) => p.box === box)) add({ box, folder: "" });
  const others = chosen.filter(
    (place): place is Place =>
      !!place && boxes.has(place.box) && !recent.some((p) => same(p, place)),
  );
  return [
    ...others.filter((p, i) => others.findIndex((q) => same(p, q)) === i),
    ...recent,
  ];
}

/** Whether a box takes an agent now. */
export const takesAgents = (model: HubStore, box: Box | undefined) =>
  !!box && !model.boxSupport?.off && box.phase === "running" && !box.router;

/** Each harness and model that can be started in a box, the hub's default first. */
export function picks(model: HubStore, box: Box | undefined) {
  return (model.boxSupport?.harnesses ?? [])
    .filter((h) => h.agents && box?.harnesses.includes(h.kind))
    .flatMap((h) =>
      [...new Set([...(h.models ?? ["default"]), ...(box?.models ?? [])])].map(
        (name, i) => ({
          harness: h.kind,
          model: name,
          first: i === 0,
          label: `${h.name} · ${name === "default" ? "Default model" : name}`,
        }),
      ),
    );
}

/** Start (app-start-agent-ux.md). One start at a time, and one key for it until the hub
 * answers: asked again with that key, the hub makes no second agent. */
export class AgentStart {
  private record = new Signal.State<Starting | undefined>(undefined);
  private chosen = new Signal.State<Choice>({});
  private refused = new Signal.State<Refusal | undefined>(undefined);
  /** The agent the hub named, until it's listed. */
  private made = new Signal.State<
    { box: string; agent: string; text: string } | undefined
  >(undefined);
  private sent = 0;
  private arrived = false;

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
  /** The harness and model to start with: the last picked, if the box still offers it. */
  pick(model: HubStore) {
    const place = this.place(model);
    const box = model.boxes.find((b) => b.box === place?.box);
    // Before a place is ticked, what the first place would offer.
    const all = picks(
      model,
      box ?? model.boxes.find((b) => picks(model, b)[0]),
    );
    const { harness, model: name } = this.chosen.get();
    return (
      all.find((p) => p.harness === harness && p.model === name) ??
      all.find((p) => p.harness === harness) ??
      all[0]
    );
  }
  choose(model: HubStore, choice: Choice) {
    this.refused.set(undefined);
    this.chosen.set({ ...this.chosen.get(), ...choice });
    void model.storage.set("agentChoice", this.chosen.get());
  }
  /** Whether Start can be pressed with what's typed. */
  ready(model: HubStore, text: string) {
    const place = this.place(model);
    const box = model.boxes.find((b) => b.box === place?.box);
    return (
      model.online &&
      !this.waiting &&
      takesAgents(model, box) &&
      !!this.pick(model) &&
      !!text.trim() &&
      !tooLong(text.trim())
    );
  }
  async press(model: HubStore, typed: string) {
    if (!this.ready(model, typed)) return;
    const place = this.place(model)!;
    const pick = this.pick(model)!;
    const text = typed.trim();
    const name = firstWords(text);
    const record: Starting = {
      key: crypto.randomUUID(),
      box: place.box,
      harness: pick.harness,
      ...(place.folder ? { folder: place.folder } : {}),
      // The default is left out, so that the hub's own choice holds.
      ...(pick.first ? {} : { model: pick.model }),
      // Left out if the message has nothing to make one of: the list shows the folder's.
      ...(name ? { name } : {}),
      message: { rid: boxRid(), text },
    };
    this.refused.set(undefined);
    this.record.set(record);
    this.choose(model, { place, harness: pick.harness, model: pick.model });
    // Saved before it's sent: however the answer is lost, the same key is asked again.
    await model.storage.set("agentStart", record);
    await this.send(model);
  }
  /** What an earlier run saved. A start goes at the next welcome. */
  restore(saved: Starting | undefined, choice: Choice | undefined) {
    this.record.set(saved);
    this.chosen.set(choice ?? {});
  }
  /** Sends the start that has no answer, if the hub can take it now. */
  async send(model: HubStore) {
    const record = this.asking;
    // With boxes off the hub looks no key up, so it's kept for later (api.md §2.9).
    if (!record || !model.online || !model.boxSupport || model.boxSupport.off)
      return;
    const mine = ++this.sent;
    const reply = await model.askRequest({
      t: "agent.start",
      id: model.id(),
      ...record,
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
      this.made.set({
        box: record.box,
        agent: reply.agent,
        text: record.message.text,
      });
      this.record.set(undefined);
      // The message is the hub's now.
      model.dropDraft(newAgent);
      // To come with the box sends: model.boxSends.adopt({ rid: record.message.rid, box:
      // record.box, agent: reply.agent, run: reply.run, text: record.message.text }), so that it
      // has its receipt and its kept text, and a refusal of it is shown.
    } else {
      this.record.set(undefined);
      // Nothing was saved, so the text and the choices stay.
      if (reply.t === "err") this.refused.set(reply);
    }
    void model.storage.set("agentStart", undefined);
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
    const record = this.asking;
    if (!record) return;
    this.stop();
    this.record.set({ ...record, unsure: true });
    void model.storage.set("agentStart", this.record.get());
  }
  /** The user emptied the field: nothing is left to warn about. */
  forget(model: HubStore) {
    if (!this.unsure) return;
    this.record.set(undefined);
    void model.storage.set("agentStart", undefined);
  }
  /** The app is going: the saved start is the next run's to send. */
  stop() {
    this.sent++;
  }
  /** The pairing ended: nothing of it is asked again. */
  reset() {
    this.stop();
    this.record.set(undefined);
    this.chosen.set({});
    this.refused.set(undefined);
    this.made.set(undefined);
  }
}
