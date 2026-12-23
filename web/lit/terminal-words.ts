import { Signal } from "signal-polyfill";
import type { Agent, ElsewhereWords } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

// An agent and a terminal both went on (api.md §2.9, "Another program in the session"): the agent
// doesn't know what was said in the terminal. The words go into the field, for the user to send or
// not; the hub is told on the strip's ×, or once the agent has a message that carries them.

const heading = "Said in a terminal meanwhile:";
/** A message's limit (api.md §2.9), in bytes. */
const textBytes = 16384;
const storageKey = "terminalWords";
const utf8 = new TextEncoder();
const size = (s: string) => utf8.encode(s).length;

export const hasWords = (s: string) => s.includes(heading);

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

/** A message or an answer that was sent with the words in it. */
type Carrier = { box: string; agent: string; said: string; taken?: true };
type Saved = {
  /** The `said` last put into each agent's field. */
  puts: Record<string, string>;
  /** By `rid`, bound as it's sent, so that it never stands for words that came later. */
  carriers: Record<string, Carrier>;
};
/** More than can be under way at once; the oldest are ones the agent never took. */
const carried = 20;
type Where = { box: string; agent: string };
const idOf = ({ box, agent }: Where) => `${box}/${agent}`;

export class TerminalWords {
  private saved = new Signal.State<Saved>({ puts: {}, carriers: {} });
  /** The requests under way, by agent. */
  private busy = new Signal.State(new Set<string>());
  /** The `said` whose words the hub couldn't give. */
  private lost = new Signal.State(new Set<string>());
  private tried = new Set<string>();

  restore(saved: Saved | undefined) {
    this.saved.set(saved ?? { puts: {}, carriers: {} });
  }
  reset() {
    this.restore(undefined);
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
    const has = () => hasWords(model.drafts[key] ?? "");
    // They're there already.
    if (this.saved.get().puts[id] === said && has()) return;
    const reply = await this.ask(model, a.box, {
      t: "elsewhere.fetch",
      said,
    });
    if (reply?.t === "elsewhere.words") {
      model.putDraft(key, withWords(model.drafts[key] ?? "", reply));
      this.keep(model, { puts: { [id]: said } });
    } else if (reply?.t === "err" && reply.code === "internal")
      // The hub can't give them. Any other error leaves the button: `not_found` is for an older
      // `said`, whose successor is on its way, and `rate_limited` passes.
      this.lost.set(new Set(this.lost.get()).add(said));
  }
  /** The strip's ×, and the end of words that the agent has. */
  async dismiss(model: HubStore, a: Agent) {
    const said = a.elsewhere?.said;
    if (!a.box || !said || this.getting(a)) return;
    await this.ask(model, a.box, { t: "elsewhere.dismiss", said });
  }
  /** A message or an answer is on its way, sent with `text`. One that is sent again takes over
   * what the one before it, `from`, carried. */
  carry(model: HubStore, rid: string, at: Where, text: string, from?: string) {
    const { puts, carriers } = this.saved.get();
    const said = from === undefined ? puts[idOf(at)] : carriers[from]?.said;
    if (!said || !hasWords(text)) return;
    this.keep(model, {
      carriers: { [rid]: { box: at.box, agent: at.agent, said } },
    });
  }
  /** The text of `rid` is back in a field that held none of the words. */
  back(model: HubStore, rid: string) {
    const c = this.saved.get().carriers[rid];
    if (c) this.keep(model, { puts: { [idOf(c)]: c.said } });
  }
  /** The agent has `rid`: if it carried the words, the strip has done its work. */
  taken(model: HubStore, rid: string) {
    const c = this.saved.get().carriers[rid];
    if (!c || c.taken) return;
    this.keep(model, { carriers: { [rid]: { ...c, taken: true } } });
    this.listed(model);
  }
  /** The list of agents has changed. */
  listed(model: HubStore) {
    if (!model.online) return;
    for (const c of Object.values(this.saved.get().carriers)) {
      if (!c.taken || this.tried.has(c.said)) continue;
      const a = model.agents.find((a) => a.box && idOf(a.box) === idOf(c));
      // Not where more was said since: nobody dismisses what they haven't seen.
      if (a?.elsewhere?.state !== "both" || a.elsewhere.said !== c.said)
        continue;
      if (this.getting(a)) continue;
      // Once a connection, so that a refusal isn't asked about again and again.
      this.tried.add(c.said);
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
  private keep(model: HubStore, more: Partial<Saved>) {
    const { puts, carriers } = this.saved.get();
    const next = {
      puts: { ...puts, ...more.puts },
      carriers: Object.fromEntries(
        Object.entries({ ...carriers, ...more.carriers }).slice(-carried),
      ),
    };
    this.saved.set(next);
    void model.storage.set(storageKey, next);
  }
}
