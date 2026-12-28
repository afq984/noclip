import "./change-card.ts";
import "./event.ts";
import { html, nothing } from "lit";
import type { TranscriptEvent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { repeat } from "lit/directives/repeat.js";
import { ifDefined } from "lit/directives/if-defined.js";
import { guard } from "lit/directives/guard.js";
import { stepIcon } from "./icons.ts";
import { groupEvents, ownRow, placeKey } from "./grouping.ts";
import { chatBlock, messageRow } from "./chat-view.ts";
import type { ChatSlots } from "./chat-view.ts";
import { answers } from "./answers.ts";
import { saidLine } from "./said-line.ts";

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
  return repeat(
    groupEvents(events, replaces),
    (chunk) => {
      const id = chunk[0]!.id;
      const cards = chat?.cards.get(id);
      return cards?.length === 1 ? cards[0]! : placeKey(chunk[0]!);
    },
    kept(model, chat, answered, earlier, (chunk) => {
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
}

/** Whether the turn that ends the conversation with an answer of this time is the one that runs
 * now. One that started after it is a later one, whose message isn't here yet. */
function stillRuns(model: HubStore, said: number | undefined) {
  const agent = model.agent;
  if (agent?.status !== "working" && agent?.status !== "blocked") return false;
  return !(said && agent.turnStartedAt && agent.turnStartedAt > said);
}

const names = new WeakMap<TranscriptEvent[], Map<string, string>>();
/** The loaded calls' tool names, by call: read once for each page of events. */
function callNames(events: TranscriptEvent[]) {
  let found = names.get(events);
  if (!found)
    names.set(
      events,
      (found = new Map(
        events.flatMap((e) => (e.kind === "call" ? [[e.callId, e.name]] : [])),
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
  earlier: boolean,
  build: (chunk: TranscriptEvent[]) => unknown,
) {
  return (chunk: TranscriptEvent[]) => {
    const id = chunk[0]!.id;
    const shown =
      chat?.cards.has(id) || chat?.result.has(id)
        ? build(chunk)
        : guard([model, ...chunk], () => build(chunk));
    const answer = answered.byID.get(chunk.at(-1)!.id);
    const due =
      answer && !(answer === answered.tail && stillRuns(model, answer.at));
    return html`${shown}${due ? saidLine(model, answer.parts, answer.at, earlier && answer.leads) : nothing}`;
  };
}
