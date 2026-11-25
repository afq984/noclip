import { SignalWatcher } from "@lit-labs/signals";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { attachmentName, chatDisplay } from "../shared/chat.ts";
import type { ChatFilter, ChatMessage, ChatSlot } from "../shared/chat.ts";
import type { EventID, TranscriptEvent } from "../shared/protocol.ts";
import { chatDeliveryHint, holdMillis } from "./chat-model.ts";
import { transcriptRange, type HubStore } from "./model.ts";
import type { MediaSelection } from "./viewer.ts";
import { icon } from "./icons.ts";
import { markdown } from "./markdown-view.ts";
import { time } from "./presentation.ts";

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

export function agentHasNeed(agent: {
  status: string;
  chatQuestion?: unknown;
  managed?: unknown;
}) {
  return (agent.status === "blocked" || !!agent.chatQuestion) && !agent.managed;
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
    .replace(/^.*?\bmsg\s+(send|reply)\s+/, "")
    .replace(
      /^(?:--(?:to|thread|reply-to|timeout|cid)(?:=|\s+)\S+\s+|--(?:wait|json)\s+)*/,
      "",
    )
    .replace(/^(['"])(.*)\1$/, "$2");
  const label = model.agent?.label || model.agent?.name || "The agent";
  const lines = (result.text ?? "").split("\n");
  const rows = peers.map(({ msg }) => {
    const begin = lines.findIndex((line) =>
      line.startsWith(`[noclip] message ${msg} from agent `),
    );
    const to = call.channel?.to ?? "";
    if (begin < 0)
      return {
        direction: `→ ${to}`,
        text: snippet,
        state: call.command?.text.includes("--wait") ? "waiting" : "queued",
        auto: false,
      };
    const sender =
      lines[begin]!.slice(`[noclip] message ${msg} from agent `.length).split(
        " (",
      )[0] ?? "";
    const end = lines.indexOf(`[noclip] end ${msg}`, begin + 1);
    return {
      direction: `← ${sender}`,
      text: lines
        .slice(begin + 1, end < 0 ? undefined : end)
        .filter((line) => line.startsWith("│ "))
        .map((line) => line.slice(2))
        .join("\n"),
      state: call.channel?.op === "wait" ? "replied" : "read",
      auto: lines[begin - 1]?.startsWith("[noclip] auto-reply ") ?? false,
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
            <span class="chev" aria-hidden="true">›</span>
            <span class="tool">Message</span
            ><span class="msg-dir">${row.direction}</span>
            <span class="target">${row.text.split("\n", 1)[0]}</span>
            <span
              class=${`chip ${row.state === "Chat off" ? "chip--danger" : ""}`}
              >${row.state}</span
            >
          </summary>
          <div class="step-content">
            <div class="msg-quote">${row.text}</div>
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
          ${m.deleted ? "Message deleted" : markdown(chatDisplay(m.body ?? ""))}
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
                        @click=${() => void this.model.chat.cancel(m.msg)}
                      >
                        Cancel
                      </button>`
                  : status === "refused"
                    ? html`${(m.delivery.reason ?? "Connection lost").replaceAll("_", " ")}
                        <button
                          @click=${() => void this.model.chat.retryMessage(m)}
                        >
                          Retry
                        </button>`
                    : status === "expired"
                      ? html`${m.delivery.reason === "held_too_long" ? "Expired before the device reconnected." : "Not read within 24 hours."}
                          <button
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
  attached: Set<string>;
}

export function transcriptChats(
  model: HubStore,
  events: TranscriptEvent[],
): ChatSlots {
  const slots: ChatSlots = {
    cards: new Map(),
    skipped: new Set(),
    result: new Map(),
    attached: new Set(),
  };
  if (model.chat.filter === "log") return slots;
  const calls = new Map(
    events.flatMap((e) =>
      e.kind === "call" && e.channel ? [[e.callId, e] as const] : [],
    ),
  );
  const add = (id: string, msg: string) => {
    if (slots.attached.has(msg)) return;
    slots.attached.add(msg);
    slots.cards.set(id, [...(slots.cards.get(id) ?? []), msg]);
  };
  const known = new Map(
    model.page?.chat?.map((m) => [m.msg, { ...m, createdAt: m.at }]),
  );
  for (const id of model.page?.chatMissing ?? []) {
    const row = model.chat.messages.get(id);
    if (row)
      known.set(id, { ...row, at: row.createdAt, state: row.delivery.state });
  }
  for (const event of events) {
    if (event.kind !== "result" || !event.channel) continue;
    const call = calls.get(event.callId);
    if (!call) continue;
    slots.result.set(call.id, event);
    for (const m of event.channel.msgs) {
      const info = known.get(m.msg);
      if (!m.owner || !info || info.dir !== (m.by === "owner" ? "out" : "in"))
        continue;
      add(call.id, m.msg);
    }
    if (
      slots.cards.has(call.id) ||
      event.channel.refused === "chat_off" ||
      event.channel.msgs.some((m) => !m.owner)
    )
      slots.skipped.add(event.id);
  }
  for (const m of known.values()) {
    if (m.slot?.key === model.key && m.slot) add(m.slot.event, m.msg);
  }
  const active = model.chat.messages;
  for (const m of active.values()) {
    if (
      m.slot &&
      m.slot.key === model.key &&
      m.peer.addr === model.chat.agentID
    )
      add(m.slot.event, m.msg);
    else if (
      m.autoReply &&
      !m.slot &&
      m.peer.addr === model.chat.agentID &&
      m.dir === "in" &&
      m.replyTo &&
      (slots.attached.has(m.replyTo) ||
        model.agent?.chatPending?.includes(m.replyTo))
    )
      add("", m.msg);
  }
  const range = model.page && transcriptRange(model.page);
  if (range && range.start < range.end) {
    // Place older explicit messages that have a conversation but no sampled
    // offset. A loaded exact pair has already claimed its message above.
    const unplaced = [...known.values()]
      .filter(
        (m) =>
          m.dir === "in" &&
          m.senderConv === model.key &&
          !m.slot &&
          !m.autoReply &&
          !slots.attached.has(m.msg),
      )
      .sort((a, b) => a.createdAt - b.createdAt);
    const dated = events.flatMap((event) =>
      event.ts
        ? [
            {
              time: Date.parse(event.ts),
              offset: Number(event.id.split(":")[0]),
            },
          ]
        : [],
    );
    for (const [i, message] of unplaced.entries()) {
      const next = dated.find((event) => event.time > message.createdAt);
      const offset = Math.max(range.start, (next?.offset ?? range.end) - 1);
      add(`${offset}:${1_000_000 + i}`, message.msg);
    }
  }
  return slots;
}

export function chatTimeline(
  events: TranscriptEvent[],
  slots: ChatSlots,
  model: HubStore,
): TranscriptEvent[] {
  if (model.chat.filter === "log" || !slots.cards.size) return events;
  const page = model.page;
  const start = Number(page?.start.split(":").at(-1));
  const cursor = Number(page?.cursor.split(":")[5]);
  const ids = new Set(events.map((e) => e.id));
  const tagged = new Set(
    page?.chat?.flatMap((m) => (m.slot ? [m.slot.event] : [])),
  );
  const position = (id: string) => id.split(":").map(Number);
  const synthetic: TranscriptEvent[] = [];
  for (const id of slots.cards.keys()) {
    if (!/^\d+:\d+$/.test(id) || ids.has(id as TranscriptEvent["id"])) continue;
    const [off] = position(id);
    if (!tagged.has(id as EventID) && !(off! >= start && off! < cursor))
      continue;
    synthetic.push({ id: id as EventID, kind: "text", text: "" });
  }
  if (!synthetic.length) return events;
  return [...events, ...synthetic].sort((a, b) => {
    const [ao, an] = position(a.id),
      [bo, bn] = position(b.id);
    return ao! - bo! || an! - bn!;
  });
}
