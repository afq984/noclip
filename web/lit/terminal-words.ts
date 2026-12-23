import { Signal } from "signal-polyfill";
import type { Agent, ElsewhereWords } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

// An agent and a terminal both went on (api.md §2.9, "Another program in the session"): the agent
// doesn't know what was said in the terminal. The words go into the field, for the user to send or
// not; the hub is told once they're sent, or on the strip's ×.

const heading = "Said in a terminal meanwhile:";
/** A message's limit (api.md §2.9), in bytes. */
const textBytes = 16384;
const storageKey = "terminalWords";
const utf8 = new TextEncoder();
const size = (s: string) => utf8.encode(s).length;

/** `s` cut to `room` bytes, ending "…" where something is left out. */
function cutTo(s: string, room: number, more: boolean) {
  if (size(s) <= room && !more) return s;
  const bytes = utf8.encode(s).slice(0, Math.max(room - size("…"), 0));
  // A character cut in half decodes to U+FFFD.
  return `${new TextDecoder().decode(bytes).replace(/\uFFFD+$/, "")}…`;
}

/** The field's text with the terminal's words after what's already in it. */
export function withWords(
  draft: string,
  { words, cut }: Pick<ElsewhereWords, "words" | "cut">,
) {
  const before = draft.trim() ? `${draft.trimEnd()}\n\n` : "";
  const room = textBytes - size(before);
  const block = (list: typeof words) =>
    [
      heading,
      ...list.map((w) => `${w.by === "user" ? "Me" : "Answer"}: ${w.text}`),
    ].join("\n\n");
  let text = block(words);
  // Too long for a message: the user's own words first, so that the answers are what's left out.
  if (size(text) > room)
    text = block([
      ...words.filter((w) => w.by === "user"),
      ...words.filter((w) => w.by !== "user"),
    ]);
  return before + cutTo(text, room, !!cut);
}

/** What was put in a field and not yet sent, or sent and not yet told to the hub. */
type Put = { said: string; sent?: true };
type Puts = Record<string, Put>;
type Where = { box: string; agent: string };
const idOf = ({ box, agent }: Where) => `${box}/${agent}`;

export class TerminalWords {
  private puts = new Signal.State<Puts>({});
  /** The requests under way, by agent. */
  private busy = new Signal.State(new Set<string>());
  /** The `said` whose words the hub couldn't give. */
  private lost = new Signal.State(new Set<string>());
  private tried = new Set<string>();

  restore(saved: Puts | undefined) {
    this.puts.set(saved ?? {});
  }
  reset() {
    this.puts.set({});
    this.busy.set(new Set());
    this.lost.set(new Set());
    this.tried.clear();
  }
  getting(a: Agent) {
    return !!a.box && this.busy.get().has(idOf(a.box));
  }
  /** The hub can't give the words: only × is left. */
  none(a: Agent) {
    return this.lost.get().has(a.elsewhere?.said ?? "");
  }

  /** "Put it in the field", on the conversation of `a`, which is on screen. */
  async put(model: HubStore, a: Agent) {
    const said = a.elsewhere?.said;
    if (!a.box || !said || this.getting(a)) return;
    const id = idOf(a.box);
    const key = model.draftKey;
    const has = () => (model.drafts[key] ?? "").includes(heading);
    // They're there already.
    if (this.puts.get()[id]?.said === said && has()) return;
    const reply = await this.ask(model, a.box, {
      t: "elsewhere.fetch",
      said,
    });
    if (reply?.t === "elsewhere.words") {
      model.putDraft(key, withWords(model.drafts[key] ?? "", reply));
      this.keep(model, id, { said });
    } else if (reply?.t === "err" && reply.code === "internal")
      // The hub can't give them. Any other error leaves the button: `not_found` is for an older
      // `said`, whose successor is on its way, and `rate_limited` passes.
      this.lost.set(new Set(this.lost.get()).add(said));
  }
  /** The strip's ×, and the end of words that were sent. */
  async dismiss(model: HubStore, a: Agent) {
    const said = a.elsewhere?.said;
    if (!a.box || !said || this.getting(a)) return;
    await this.ask(model, a.box, { t: "elsewhere.dismiss", said });
  }
  /** A message of this device's was taken by the agent: if it carries the words that were put in
   * its field, the strip has done its work. */
  told(model: HubStore, at: Where & { text: string }) {
    const id = idOf(at);
    const put = this.puts.get()[id];
    if (!put || put.sent || !at.text.includes(heading)) return;
    this.keep(model, id, { ...put, sent: true });
    this.listed(model);
  }
  /** The list of agents has changed. */
  listed(model: HubStore) {
    if (!model.online) return;
    for (const [id, put] of Object.entries(this.puts.get())) {
      if (!put.sent || this.tried.has(put.said)) continue;
      const a = model.agents.find((a) => a.box && idOf(a.box) === id);
      // Not where more was said since: nobody dismisses what they haven't seen.
      if (a?.elsewhere?.state !== "both" || a.elsewhere.said !== put.said)
        continue;
      // Once a connection, so that a refusal isn't asked about again and again.
      this.tried.add(put.said);
      void this.dismiss(model, a);
    }
  }
  /** A new connection. */
  welcome() {
    this.tried.clear();
  }
  private async ask(
    model: HubStore,
    at: Where,
    q: { t: "elsewhere.fetch" | "elsewhere.dismiss"; said: string },
  ) {
    const id = idOf(at);
    this.busy.set(new Set(this.busy.get()).add(id));
    const reply = await model.chat.request({
      ...q,
      id: model.id(),
      box: at.box,
      agent: at.agent,
    });
    const busy = new Set(this.busy.get());
    busy.delete(id);
    this.busy.set(busy);
    return reply;
  }
  private keep(model: HubStore, id: string, put: Put) {
    const next = { ...this.puts.get(), [id]: put };
    this.puts.set(next);
    void model.storage.set(storageKey, next);
  }
}
