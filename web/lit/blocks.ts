import "./change-card.ts";
import "./event.ts";
import { html, nothing } from "lit";
import type { Clip, TranscriptEvent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { repeat } from "lit/directives/repeat.js";
import { ifDefined } from "lit/directives/if-defined.js";
import { guard } from "lit/directives/guard.js";
import { stepIcon } from "./icons.ts";
import { groupEvents, ownRow, placeKey } from "./grouping.ts";
import { chatBlock, messageRow } from "./chat-view.ts";
import type { ChatSlots } from "./chat-view.ts";
import { answers, textAbove } from "./answers.ts";
import { saidLine } from "./said-line.ts";
import { noFolds, type FoldLine, type Folds } from "./fold.ts";

/** Group consecutive calls/results without changing event identities or their order. */
export function blocks(
  events: TranscriptEvent[],
  model: HubStore,
  chat?: ChatSlots,
  /** Every event of the page that's on screen, which `events` is part of. It isn't always the
   * model's page: the old one stays up while a new one is read. */
  all: TranscriptEvent[] = events,
  /** Whether the conversation has more before `all`. */
  earlier = false,
  folds: Folds = noFolds,
) {
  const replaces = (event: TranscriptEvent) =>
    !!(
      chat?.cards.has(event.id) ||
      (event.kind === "call" &&
        (() => {
          const result = chat?.result.get(event.id)?.channel;
          return (
            result?.refused === "chat_off" || result?.msgs.some((m) => !m.owner)
          );
        })())
    );
  const loaded = callNames(all);
  const answered = answers(all);
  // Whether these are what the page begins with, or one of its later turns.
  const first = events.some((e) => e.id === all[0]?.id);
  // The line of a turn whose beginning isn't loaded stands above all of it.
  const top = first ? folds.top : undefined;
  events = events.filter(
    (e) =>
      (!chat?.skipped.has(e.id) || chat.cards.has(e.id)) &&
      // What can't be shown for what it is stays out until ⋯ asks for it: a record noclip
      // doesn't know, and a result whose call isn't loaded.
      (model.recordsShown ||
        !!chat?.cards.has(e.id) ||
        !(
          e.kind === "unknown" ||
          (e.kind === "result" && !e.channel && !loaded.has(e.callId))
        )),
  );
  let places: Map<string, number> | undefined;
  /** What Copy takes under the answer that ends with this text: what stands above it on screen.
   * `partly`: that may go on before what's loaded. */
  const above = (end: string) => {
    places ??= new Map(events.map((e, i) => [e.id, i]));
    const { parts, open } = textAbove(events, places.get(end)!, (e) => {
      if (chat?.cards.has(e.id)) return "other";
      // What a hidden step presented stays on screen.
      if (folds.hidden.has(e.id))
        return e.kind === "result" && e.presented ? "other" : "none";
      // One sent while the turn went on has a Copy of its own, which ends the answer's.
      if (e.kind === "text") return e.toUser ? "other" : "text";
      return (e.kind === "thinking" && model.thinkingHidden) ||
        (e.kind === "notice" && e.code === "channel")
        ? "none"
        : "other";
    });
    return { parts, partly: open && first && earlier };
  };
  const rows = repeat(
    groupEvents(events, replaces),
    (chunk) => {
      const id = chunk[0]!.id;
      const cards = chat?.cards.get(id);
      return cards?.length === 1 ? cards[0]! : placeKey(chunk[0]!);
    },
    kept(model, chat, answered, above, folds, (chunk) => {
      const first = chunk[0]!;
      const cards = chat?.cards.get(first.id);
      if (cards?.length) {
        const result = chat?.result.get(first.id);
        return html`${cards.map((id) => chatBlock(id, first.id, model))}
        ${first.kind === "call" && result ? messageRow(first, result, model) : null}`;
      }
      if (first.kind === "call") {
        const result = chat?.result.get(first.id);
        if (result) {
          const row = messageRow(first, result, model);
          if (
            result.channel?.refused === "chat_off" ||
            result.channel?.msgs.some((m) => !m.owner)
          )
            return row;
        }
      }
      const calls = chunk.filter((e) => e.kind === "call");
      // Keyed, so that what is open stays with its own row when another lands before it.
      const render = () =>
        repeat(
          chunk.filter(
            (e) =>
              e.kind !== "result" || !calls.some((c) => c.callId === e.callId),
          ),
          placeKey,
          (e) => {
            const result =
              e.kind === "call"
                ? (chunk.find(
                    (x) => x.kind === "result" && x.callId === e.callId,
                  ) as Extract<TranscriptEvent, { kind: "result" }> | undefined)
                : undefined;
            return html`<hub-event
              .event=${e}
              .result=${result}
              .orphan=${e.kind === "result"}
              .callName=${e.kind === "result" ? (loaded.get(e.callId) ?? "") : ""}
              .model=${model}
            ></hub-event>`;
          },
        );
      const failures = chunk.filter(
        (e) =>
          e.kind === "result" &&
          (e.status === "error" || e.status === "denied"),
      ).length;
      const kinds = [
        ["exec", "command", "commands"],
        ["edit", "edit", "edits"],
        ["read", "read", "reads"],
        ["search", "search", "searches"],
        ["fetch", "fetch", "fetches"],
        ["delete", "delete", "deletes"],
        ["move", "move", "moves"],
        ["task", "subagent", "subagents"],
        ["other", "other", "others"],
      ] as const;
      const parts = kinds.flatMap(([tool, singular, plural]) => {
        const count = calls.filter((e) =>
          tool === "other"
            ? ["plan", "other"].includes(e.tool)
            : e.tool === tool,
        ).length;
        return count ? [`${count} ${count === 1 ? singular : plural}`] : [];
      });
      const thoughts = chunk.filter((e) => e.kind === "thinking").length;
      if (thoughts)
        parts.push(`${thoughts} ${thoughts === 1 ? "thought" : "thoughts"}`);
      const steps =
        calls.length + chunk.filter((e) => e.kind === "thinking").length;
      // These rows stand by themselves, and take no room while the card has what they're of.
      if (ownRow(first)) return render();
      // What these steps presented stands below them, never folded away.
      const presented = chunk.flatMap((e) =>
        e.kind === "result" && e.presented
          ? [
              html`<hub-change-card
                .presented=${e.presented}
                .model=${model}
              ></hub-change-card>`,
            ]
          : [],
      );
      const group =
        steps >= 3
          ? html`<details
              class="steps folded-steps"
              ?open=${chunk.some((e) => model.unfolded.has(`steps:${e.uid}`))}
            >
              <summary
                class="step step--summary"
                data-event-id=${`steps:${placeKey(chunk[0]!)}`}
                data-uid=${ifDefined(chunk[0]!.uid)}
              >
                ${stepIcon("steps")}<span class="tool">${steps} steps</span
                ><span class="target">${parts.join(", ")}</span>
                ${failures ? html`<span class="chip">${failures} failed</span>` : nothing}<span
                  class="chev"
                  aria-hidden="true"
                ></span>
              </summary>
              ${render()}
            </details>`
          : steps || chunk.some((e) => e.kind === "result")
            ? html`<div class="steps">${render()}</div>`
            : render();
      return html`${group}${presented}`;
    }),
  );
  return html`${top ? workedLine(top) : nothing}${rows}`;
}

/** What a finished turn's steps and remarks stand behind, and opens and closes by. */
function workedLine(line: FoldLine) {
  return html`<div class="worked" data-testid="worked" data-event-id=${line.id}>
    <button
      type="button"
      class="step step--summary worked-line"
      aria-expanded=${line.open ? "true" : "false"}
      @click=${(press: Event) =>
        press.currentTarget!.dispatchEvent(
          new CustomEvent("hub-fold", { bubbles: true, detail: line }),
        )}
    >
      <span class="worked-words">${line.words}</span
      ><span class="chev" aria-hidden="true"></span>
    </button>
  </div>`;
}

/** Whether the turn that ends the conversation with an answer of this time is the one that runs
 * now. One that started after it is a later one, whose message isn't here yet. */
function stillRuns(model: HubStore, said: number | undefined) {
  const agent = model.agent;
  if (agent?.status !== "working" && agent?.status !== "blocked") return false;
  return !(said && agent.turnStartedAt && agent.turnStartedAt > said);
}

const names = new WeakMap<TranscriptEvent[], Map<string, string>>();
/** What the loaded calls' tools are called, by call: read once for each page of events. */
function callNames(events: TranscriptEvent[]) {
  let found = names.get(events);
  if (!found)
    names.set(
      events,
      (found = new Map(
        events.flatMap((e) =>
          e.kind === "call" ? [[e.callId, e.label ?? e.name]] : [],
        ),
      )),
    );
  return found;
}

/** A chunk is built again only when one of its events is another: what else it shows, each
 * `hub-event` reads for itself. One with a chat message is built every time. Under the text an
 * answer ends with stand its Copy and time, which change without an event: when the turn ends. */
function kept(
  model: HubStore,
  chat: ChatSlots | undefined,
  answered: ReturnType<typeof answers>,
  above: (end: string) => { parts: readonly Clip[]; partly: boolean },
  folds: Folds,
  build: (chunk: TranscriptEvent[]) => unknown,
) {
  return (chunk: TranscriptEvent[]) => {
    const id = chunk[0]!.id;
    const drawn = folds.hidden.size
      ? chunk.filter((e) => !folds.hidden.has(e.id))
      : chunk;
    const shown = !drawn.length
      ? nothing
      : chat?.cards.has(id) || chat?.result.has(id)
        ? build(drawn)
        : guard([model, ...drawn], () => build(drawn));
    // What a hidden step presented stays.
    const presented =
      drawn === chunk
        ? nothing
        : chunk.map((e) =>
            folds.hidden.has(e.id) && e.kind === "result" && e.presented
              ? html`<hub-change-card
                  .presented=${e.presented}
                  .model=${model}
                ></hub-change-card>`
              : nothing,
          );
    const last = chunk.at(-1)!;
    const answer = answered.byID.get(last.id);
    const due =
      answer && !(answer === answered.tail && stillRuns(model, answer.at));
    // A message sent while the turn went on is whole once it's written, running turn or not.
    const sent = last.kind === "text" && !!last.toUser && !last.more?.writing;
    const at = sent ? Date.parse(last.ts ?? "") || undefined : answer?.at;
    const line = folds.below.get(last.id);
    // Of a sent message, Copy takes that one, whole also where the page begins with it.
    const copied = sent
      ? { parts: [last], partly: false }
      : due
        ? above(last.id)
        : undefined;
    return html`${shown}${presented}${copied ? saidLine(model, copied.parts, at, copied.partly, sent ? "Copy message" : undefined) : nothing}${line ? workedLine(line) : nothing}`;
  };
}
