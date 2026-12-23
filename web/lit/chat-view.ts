import { SignalWatcher } from "@lit-labs/signals";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { attachmentName, chatDisplay } from "../shared/chat.ts";
import type {
  ChatFilter,
  ChatMessage,
  ChatSlot,
  FileLink,
  PeerMessage,
} from "../shared/chat.ts";
import type { Agent, EventID, TranscriptEvent } from "../shared/protocol.ts";
import { isQuiet } from "../shared/management.ts";
import { chatDeliveryHint, holdMillis } from "./chat-model.ts";
import { compareEventIDs, type HubStore } from "./model.ts";
import type { MediaSelection } from "./viewer.ts";
import { icon, stepIcon } from "./icons.ts";
import { guardPresses } from "./press-guard.ts";
import { chatMarkdown, inertFileLinks } from "./chat-markdown.ts";
import type { FileSelection } from "./file-view.ts";
import { time } from "./presentation.ts";
import { lostOutcome } from "./driver-word.ts";

export function fileSize(bytes: number) {
  return bytes < 1024 ? `${bytes} B` : `${Math.ceil(bytes / 1024)} KB`;
}

const delivery = {
  sending: "Sending…",
  held: "◷ Held",
  queued: "◷ Queued",
  delivered: "✓ Delivered",
  read: "✓✓ Read",
  refused: "✕ Not sent",
  failed: "✕ Not delivered",
  expired: "Expired",
  cancelled: "Cancelled",
} as const;

export function chatBlock(
  msg: string,
  event: string,
  model: HubStore,
  pending = false,
  context?: ChatSlot,
) {
  return html`<hub-chat-message
    .msg=${msg}
    .event=${event}
    .model=${model}
    .pending=${pending}
    .contextSlot=${context}
  ></hub-chat-message>`;
}

export function filterBar(
  model: HubStore,
  choose: (filter: ChatFilter) => void,
) {
  if (!model.chat.on || model.view !== "transcript") return nothing;
  return html`<div class="filter-bar">
    <div class="filter-tabs" role="group" aria-label="Show">
      ${(["all", "chat", "log"] as const).map(
        (filter) =>
          html`<button
            type="button"
            data-testid=${"filter-" + filter}
            aria-pressed=${model.chat.filter === filter}
            @click=${() => choose(filter)}
          >
            ${filter === "all" ? "All" : filter === "chat" ? "Chat" : "Log"}
            ${filter === "chat" && model.chat.filter === "log" && model.agent?.unreadChat ? badge(model.agent.unreadChat) : nothing}
          </button>`,
      )}
    </div>
  </div>`;
}

export function badge(count: number) {
  return count > 0
    ? html`<span class="badge" aria-label=${`${count} unread messages`}
        >${count > 99 ? "99+" : count}</span
      >`
    : nothing;
}

export function agentHasNeed(
  agent: Pick<
    Agent,
    "status" | "chatQuestion" | "managed" | "outcome" | "driver"
  >,
) {
  return (
    (agent.status === "blocked" ||
      !!agent.chatQuestion ||
      lostOutcome(agent)) &&
    !isQuiet(agent)
  );
}

function peerChip(fact: PeerMessage | undefined) {
  if (!fact) return "";
  switch (fact.state) {
    case "expired":
      return "✕ expired";
    case "failed":
      return fact.reason ? `✕ ${fact.reason.replaceAll("_", " ")}` : "";
    case "cancelled":
      return "";
    default:
      if (fact.answered) return "replied";
      if (fact.state === "read") return "read";
      return fact.awaitsReply ? "waiting" : "queued";
  }
}

export function messageRow(
  call: Extract<TranscriptEvent, { kind: "call" }>,
  result: Extract<TranscriptEvent, { kind: "result" }>,
  model: HubStore,
) {
  const refused = result.channel?.refused === "chat_off";
  const peers = result.channel?.msgs.filter((m) => !m.owner) ?? [];
  if (!refused && !peers.length) return nothing;
  const command = call.command?.text ?? "";
  const snippet = command
    .replace(
      /^.*?\bmsg\s+(?:send\s+|reply\s+(?:['"]?msg_[a-z2-7]{16}['"]?\s+)?)/,
      "",
    )
    .replace(
      /^(?:--(?:to|thread|reply-to|timeout|cid)(?:=|\s+)\S+\s+|--(?:wait|json)\s+)*/,
      "",
    )
    .replace(/^(['"])(.*)\1$/, "$2");
  const label = model.agent?.label || model.agent?.name || "The agent";
  const lines = (result.text ?? "").split("\n");
  const rows = peers.map(({ msg }) => {
    const fact = model.page?.peerChat?.[msg];
    const begin = lines.findIndex((line) =>
      line.startsWith(`[noclip] message ${msg} from agent `),
    );
    const end = lines.indexOf(`[noclip] end ${msg}`, begin + 1);
    return {
      direction: fact
        ? fact.dir === "out"
          ? `→ ${fact.to}`
          : `← ${fact.from}`
        : "",
      text:
        begin < 0
          ? snippet
          : lines
              .slice(begin + 1, end < 0 ? undefined : end)
              .filter((line) => line.startsWith("│ "))
              .map((line) => line.slice(2))
              .join("\n"),
      state: peerChip(fact),
      auto: fact?.autoReply || fact?.answerAutoReply,
    };
  });
  if (refused)
    rows.push({
      direction: "→ owner",
      text: snippet,
      state: "Chat off",
      auto: false,
    });
  return html`<div class="steps">
    ${rows.map(
      (row, i) =>
        html`<details
          ?open=${row.state === "Chat off"}
          data-event-id=${i === 0 ? call.id : nothing}
        >
          <summary class="step step--msg">
            ${stepIcon("chat")}
            <span class="tool">Message</span
            >${row.direction ? html`<span class="msg-dir">${row.direction}</span>` : nothing}
            <span class="target">${row.text.split("\n", 1)[0]}</span>
            ${
              row.state
                ? html`<span
                    class=${`chip ${row.state === "Chat off" || row.state.startsWith("✕ ") ? "chip--danger" : ""}`}
                    >${row.state}</span
                  >`
                : nothing
            }
            <span class="chev" aria-hidden="true"></span>
          </summary>
          <div class="step-content">
            <div class="msg-quote">${inertFileLinks(row.text)}</div>
            ${row.auto ? html`<p class="desc">Auto-reply</p>` : nothing}
            ${
              row.state === "Chat off"
                ? html` <p class="desc">
                      ${label} tried to message you, but chat is off for
                      ${label}. It was told chat is off and carried on.
                    </p>
                    <button
                      class="btn btn-quiet"
                      @click=${(event: Event) => (event.currentTarget as HTMLElement).dispatchEvent(new Event("open-chat-switch", { bubbles: true }))}
                    >
                      Turn on chat
                    </button>`
                : nothing
            }
          </div>
        </details>`,
    )}
  </div>`;
}

@customElement("hub-chat-message")
export class HubChatMessage extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor msg = "";
  @property() accessor event = "";
  @property({ attribute: false }) accessor contextSlot: ChatSlot | undefined;
  @property({ type: Boolean }) accessor pending = false;
  @state() private accessor choices: number[] = [];
  @state() private accessor answerText = "";
  @state() private accessor sending = false;
  @state() private accessor answerError = "";
  private observer: IntersectionObserver | undefined;
  constructor() {
    super();
    // The question card's controls only; the message's other buttons work as any button.
    guardPresses(
      this,
      () => JSON.stringify([this.msg, this.choices, this.answerText]),
      ".chat-options",
    );
  }

  protected createRenderRoot() {
    return this;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.observer?.disconnect();
  }
  protected updated() {
    this.observer?.disconnect();
    const msg = this.model.chat.messages.get(this.msg);
    if (!msg || msg.dir !== "in" || msg.delivery.state !== "queued") return;
    this.observer = new IntersectionObserver(
      (entries) => {
        if (
          entries.some(
            (entry) =>
              entry.isIntersecting && entry.intersectionRect.height > 0,
          )
        )
          this.model.chat.seen(msg);
      },
      { root: this.closest("[data-testid=transcript]"), threshold: 0 },
    );
    const article = this.querySelector("article");
    if (article) this.observer.observe(article);
  }
  private context() {
    this.dispatchEvent(
      new CustomEvent("chat-context", {
        bubbles: true,
        detail: this.contextSlot,
      }),
    );
  }
  private media(message: ChatMessage, index: number, event: Event) {
    this.dispatchEvent(
      new CustomEvent<MediaSelection>("chat-media", {
        bubbles: true,
        detail: { message, index, trigger: event.currentTarget as HTMLElement },
      }),
    );
  }
  private openFile = (link: FileLink, trigger: HTMLElement) => {
    this.dispatchEvent(
      new CustomEvent<FileSelection>("chat-file", {
        bubbles: true,
        detail: { link, trigger },
      }),
    );
  };

  private select(index: number, multi?: boolean) {
    this.choices = multi
      ? this.choices.includes(index)
        ? this.choices.filter((i) => i !== index)
        : [...this.choices, index]
      : [index];
  }
  private async sendAnswer() {
    if (this.sending || (!this.choices.length && !this.answerText.trim()))
      return;
    this.sending = true;
    this.answerError = await this.model.chat.answer(
      this.msg,
      this.choices,
      this.answerText,
    );
    this.sending = false;
  }
  private question(message: ChatMessage) {
    const question = message.question;
    if (!question && !message.awaitsReply) return nothing;
    if (message.deleted) return nothing;
    if (question && question.state !== "open") {
      const answer = question.answer;
      return html`<p class="chat-answer-receipt">
        ${
          question.state === "answered" && answer
            ? html`✓
              ${answer.by.device === this.model.chat.deviceId ? "You" : chatDisplay(answer.by.name)}
              ${answer.labels.length ? html`chose <b>${answer.labels.map(chatDisplay).join(", ")}</b>` : "typed an answer"}
              · ${time(answer.at)} ·
              ${answer.by.device === this.model.chat.deviceId ? "this phone" : chatDisplay(answer.by.name)}`
            : question.state === "expired"
              ? "Expired · unanswered for 24 hours"
              : question.closed === "chat_off"
                ? "Closed · chat was turned off"
                : `Closed · ${message.peer.label} ended its session before you answered`
        }
      </p>`;
    }
    return html`<div
      class="chat-options"
      @keydown=${(event: KeyboardEvent) => {
        if (
          event.repeat ||
          this.sending ||
          (event.target as HTMLElement).matches("textarea") ||
          event.altKey ||
          event.metaKey ||
          event.ctrlKey
        )
          return;
        const index = Number(event.key) - 1;
        if (index >= 0 && index < (question?.options?.length ?? 0)) {
          event.preventDefault();
          this.select(index, question?.multiSelect);
        }
      }}
    >
      ${
        question?.options?.length
          ? html`<div
              class="options"
              role=${question.multiSelect ? "group" : "radiogroup"}
              aria-label=${chatDisplay(question.question)}
            >
              ${question.options.map(
                (option, i) =>
                  html`<label class="opt">
                    <input
                      type=${question.multiSelect ? "checkbox" : "radio"}
                      name=${`chat-question-${message.msg}`}
                      .checked=${this.choices.includes(i)}
                      ?disabled=${this.sending}
                      data-testid="chat-option"
                      @change=${() => this.select(i, question.multiSelect)}
                    />
                    <kbd aria-hidden="true">${i + 1}</kbd>
                    <span class="label">${chatDisplay(option.label)}</span>
                    <span></span>
                    ${option.hint ? html`<span class="desc">${chatDisplay(option.hint)}</span>` : nothing}
                  </label>`,
              )}
            </div>`
          : nothing
      }
      <textarea
        class="field chat-text"
        data-testid="chat-text"
        placeholder="Type an answer…"
        aria-label="Type an answer"
        rows="1"
        .value=${this.answerText}
        ?disabled=${this.sending}
        @input=${(event: Event) => (this.answerText = (event.target as HTMLTextAreaElement).value)}
      ></textarea>
      <div class="ask-actions chat-actions">
        ${this.answerError ? html`<span role="alert">${this.answerError}</span>` : nothing}
        <button
          type="button"
          class="btn btn-primary"
          data-testid="chat-send"
          ?disabled=${this.sending || (!this.choices.length && !this.answerText.trim())}
          @click=${this.sendAnswer}
        >
          ${this.sending ? html`<span class="spinner"></span>Sending…` : this.answerText.trim() ? "Send answer" : "Send"}
        </button>
      </div>
    </div>`;
  }
  protected render() {
    const m =
      this.model.chat.messages.get(this.msg) ??
      this.model.chat.pendingCards.find((m) => m.msg === this.msg) ??
      this.model.chat.localReceipts.find((m) => m.msg === this.msg);
    if (!m) return nothing;
    const out = m.dir === "out";
    const open =
      !m.deleted &&
      (m.question?.state === "open" || (m.awaitsReply && !m.question)) &&
      !out;
    const reply = !out && !!(m.autoReply || m.replyTo);
    const status = m.delivery.state;
    const imgs = m.attachments.filter((a) => a.kind === "image");
    const files = m.attachments.filter((a) => a.kind === "text");
    const pending =
      this.pending &&
      ["sending", "held", "queued", "delivered", "read"].includes(status);
    const danger = status === "refused" || status === "failed";
    return html`<article
        class=${`chat chat--${m.dir} ${open ? "chat--ask" : ""} ${reply ? "chat--reply" : ""} ${pending ? "pending" : ""}`}
        data-testid="chat-message"
        data-dir=${m.dir}
        data-delivery=${status}
        data-event-id=${this.event}
        data-chat-msg=${m.msg}
      >
        <div
          class="chat-head"
          data-testid=${open ? "chat-question" : reply ? "chat-reply" : ""}
        >
          ${open ? html`<span class="chat-question-mark" aria-hidden="true">▲</span>` : icon("chat")}
          <b>${out ? "You" : m.peer.label}</b
          ><span class=${open ? "chat-question-mark" : ""}
            >${open ? "asks you" : out ? `· to ${m.peer.label}` : reply ? "· reply" : "· to you"}</span
          >
          ${
            out
              ? html`<span
                  class=${`chat-state ${status === "read" ? "chat-state--read" : ""} ${danger ? "chat-state--danger" : ""}`}
                  >${status === "sending" ? html`<span class="spinner"></span>` : nothing}${delivery[status]}${status === "read" && m.delivery.readAt ? ` ${time(m.delivery.readAt)}` : ""}</span
                >`
              : html`<time class="chat-time">${time(m.createdAt)}</time>`
          }
          ${this.contextSlot ? html`<button class="btn btn-quiet ctx" data-testid="chat-context" @click=${this.context}>Show in context</button>` : nothing}
        </div>
        <div class=${open ? "prose ask-q" : "prose"}>
          ${m.deleted ? "Message deleted" : chatMarkdown(chatDisplay(m.body ?? ""), m.fileLinks ?? [], this.openFile)}
        </div>
        ${
          imgs.length
            ? html`<div
                class=${`chat-media ${imgs.length === 1 ? "chat-media--one" : ""}`}
              >
                ${imgs.slice(0, 4).map(
                  (image, i) =>
                    html`<button
                      type="button"
                      class="thumb"
                      aria-label=${`Open image: ${attachmentName(image.name)}`}
                      @click=${(event: Event) => this.media(m, i, event)}
                    >
                      <img
                        src=${image.url}
                        alt=${attachmentName(image.name)}
                        loading="lazy"
                        width=${image.width ?? 1}
                        height=${image.height ?? 1}
                      />
                      ${i === 3 && imgs.length > 4 ? html`<span class="thumb-more">+${imgs.length - 4}</span>` : nothing}
                    </button>`,
                )}
              </div>`
            : nothing
        }
        ${files.map(
          (a) =>
            html`<a
              class="file"
              href=${a.url}
              download=${attachmentName(a.name)}
            >
              <span class="file-ext"
                >${a.name.split(".").at(-1)?.slice(0, 4).toUpperCase()}</span
              >
              <span class="file-detail"
                ><b>${attachmentName(a.name)}</b
                ><small>${fileSize(a.bytes)} · text</small></span
              >
              <span class="file-download" aria-label="Download"
                >${icon("download")}</span
              >
            </a>`,
        )}
        ${this.question(m)}
      </article>
      ${
        out &&
        !m.deleted &&
        (m.delivery.cancellable || danger || status === "expired")
          ? html`<div class=${`chat-meta ${danger ? "chat-meta--danger" : ""}`}>
              ${
                m.delivery.cancellable
                  ? html`${status === "held" ? `Sends when you are back online · expires ${time(m.createdAt + holdMillis)}` : chatDeliveryHint(this.model, this.model.agent, m.peer.label)}
                      <button
                        data-once
                        @click=${() => void this.model.chat.cancel(m.msg)}
                      >
                        Cancel
                      </button>`
                  : status === "refused"
                    ? html`${(m.delivery.reason ?? "Connection lost").replaceAll("_", " ")}
                        <button
                          data-once
                          @click=${() => void this.model.chat.retryMessage(m)}
                        >
                          Retry
                        </button>`
                    : status === "expired"
                      ? html`${m.delivery.reason === "held_too_long" ? "Expired before the device reconnected." : "Not read within 24 hours."}
                          <button
                            data-once
                            @click=${() => this.model.setDraft(m.body ?? "")}
                          >
                            Send again
                          </button>`
                      : html`${m.delivery.reason === "agent_restarted" ? `${m.peer.label} restarted before reading this.` : `${m.peer.label}’s pane closed before it read this.`}
                          <button
                            @click=${() => navigator.clipboard?.writeText(m.body ?? "")}
                          >
                            Copy text
                          </button>`
              }
            </div>`
          : nothing
      }`;
  }
}

export interface ChatSlots {
  cards: Map<string, string[]>;
  skipped: Set<string>;
  result: Map<string, Extract<TranscriptEvent, { kind: "result" }>>;
  positions: Map<string, EventID>;
  pending: ChatMessage[];
}

export function transcriptChats(
  model: HubStore,
  events: TranscriptEvent[],
  rows: ChatMessage[],
): ChatSlots {
  const slots: ChatSlots = {
    cards: new Map(),
    skipped: new Set(),
    result: new Map(),
    positions: new Map(),
    pending: [],
  };
  if (model.chat.filter === "log") return slots;
  const known = new Map(rows.map((row) => [row.msg, row]));
  const calls = new Map(
    events.flatMap((e) => (e.kind === "call" ? [[e.callId, e] as const] : [])),
  );
  const add = (id: EventID, msg: string) => {
    if (slots.positions.has(msg)) return;
    slots.positions.set(msg, id);
    const cards = slots.cards.get(id) ?? [];
    cards.push(msg);
    slots.cards.set(id, cards);
  };
  for (const event of events) {
    if (event.kind !== "result" || !event.channel) continue;
    const call = calls.get(event.callId);
    if (call) slots.result.set(call.id, event);
    const id = call?.id ?? event.id;
    for (const m of event.channel.msgs) {
      const row = known.get(m.msg);
      if (m.owner && row?.dir === (m.by === "owner" ? "out" : "in"))
        add(id, m.msg);
    }
    if (
      call &&
      (slots.cards.has(id) ||
        event.channel.refused === "chat_off" ||
        event.channel.msgs.some((m) => !m.owner))
    )
      slots.skipped.add(event.id);
  }
  for (const m of rows) {
    if (m.slot && m.slot.key === model.key) add(m.slot.event, m.msg);
    if (
      m.dir === "out" &&
      m.delivery.state !== "read" &&
      !slots.positions.has(m.msg)
    )
      slots.pending.push(m);
  }
  return slots;
}

export function chatTimeline(
  events: TranscriptEvent[],
  slots: ChatSlots,
  rows: ChatMessage[],
): TranscriptEvent[] {
  if (!rows.length) return events;
  const ids = new Set(events.map((e) => e.id));
  const messageTime = (row: ChatMessage) =>
    row.dir === "out" ? (row.delivery.readAt ?? row.createdAt) : row.createdAt;
  const anchorTimes = new Map<EventID, number>();
  for (const row of rows) {
    const id = slots.positions.get(row.msg);
    if (id !== undefined && !ids.has(id) && !anchorTimes.has(id))
      anchorTimes.set(id, messageTime(row));
  }
  const anchors = [...anchorTimes].map(([id, time]): TranscriptEvent => ({
    id,
    kind: "text",
    text: "",
    ts: new Date(time).toISOString(),
  }));
  for (const anchor of anchors) ids.add(anchor.id);
  const spine = anchors.length
    ? [...events, ...anchors].sort((a, b) => compareEventIDs(a.id, b.id))
    : events;
  const indices = new Map(spine.map((event, index) => [event.id, index]));
  const pending = new Set(slots.pending.map((row) => row.msg));
  const dated: { time: number; index: number }[] = [];
  for (const [index, event] of spine.entries()) {
    if (!event.ts) continue;
    const time = Date.parse(event.ts);
    if (time > (dated.at(-1)?.time ?? -Infinity)) dated.push({ time, index });
  }
  const timeGap = (time: number) => {
    let low = 0,
      high = dated.length;
    while (low < high) {
      const mid = (low + high) >>> 1;
      if (dated[mid]!.time > time) high = mid;
      else low = mid + 1;
    }
    return dated[low]?.index ?? spine.length;
  };

  // Find the next anchor for each sender. Then clamp time placement between
  // that anchor and the sender's previous placement.
  const nextAnchor = new Map<string, number>();
  const upper = { in: spine.length, out: spine.length };
  for (let i = rows.length - 1; i >= 0; i--) {
    const row = rows[i]!;
    const position = slots.positions.get(row.msg);
    if (position !== undefined)
      upper[row.dir] = Math.min(upper[row.dir], indices.get(position)!);
    else nextAnchor.set(row.msg, upper[row.dir]);
  }
  const lower = { in: 0, out: 0 };
  const gaps = new Map<number, string[]>();
  for (const row of rows) {
    const position = slots.positions.get(row.msg);
    if (position !== undefined) {
      lower[row.dir] = Math.max(lower[row.dir], indices.get(position)! + 1);
      continue;
    }
    if (pending.has(row.msg)) continue;
    const end = nextAnchor.get(row.msg)!;
    const gap = Math.max(
      lower[row.dir],
      Math.min(end, timeGap(messageTime(row))),
    );
    lower[row.dir] = gap;
    const cards = gaps.get(gap) ?? [];
    cards.push(row.msg);
    gaps.set(gap, cards);
  }
  if (!gaps.size) return spine;
  const merged: TranscriptEvent[] = [];
  let ordinal = 1_000_000;
  for (let i = 0; i <= spine.length; i++) {
    const event = spine[i];
    const offset = (event ?? spine.at(-1))?.id.split(":")[0] ?? "0";
    for (const msg of gaps.get(i) ?? []) {
      let id: EventID;
      do id = `${Number(offset)}:${ordinal++}`;
      while (ids.has(id));
      slots.cards.set(id, [msg]);
      merged.push({ id, kind: "text", text: "" });
    }
    if (event) merged.push(event);
  }
  return merged;
}
