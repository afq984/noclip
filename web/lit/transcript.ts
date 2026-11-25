import type { ChatFilter, ChatSlot } from "../shared/chat.ts";
import { chatBlock, chatTimeline, transcriptChats } from "./chat-view.ts";
import "./age.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { canSendAgain, recoveryText } from "../shared/recovery.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ref } from "lit/directives/ref.js";
import { repeat } from "lit/directives/repeat.js";
import type { TranscriptEvent } from "../shared/protocol.ts";
import type { HubStore, Pending } from "./model.ts";
import { echoCovered, transcriptRange } from "./model.ts";
import "./event.ts";
import { blocks } from "./blocks.ts";
import { inputNotice } from "./input-notice.ts";
import { time } from "./presentation.ts";
import { icon } from "./icons.ts";
import { indexAt, offsets, turns } from "./window.ts";
import type { Turn } from "./window.ts";

function spacer(height: number) {
  return html`<div
    aria-hidden="true"
    ${ref((element) => {
      if (element instanceof HTMLElement) element.style.height = `${height}px`;
    })}
  ></div>`;
}

function pendingView(p: Pending, model: HubStore) {
  const result = p.result;
  const refused = result?.state === "done" && result.outcome !== "delivered";
  const reason = result?.state === "done" ? result.reason : undefined;
  return html`<article
    class="pending-message"
    data-testid="pending-message"
    data-rid=${p.request.rid}
    data-state=${p.state}
  >
    <div class="msg-user pending">
      <span class="message-text">${p.label}</span>
    </div>
    <div class="msg-meta">
      ${p.state === "sending" ? html`<span class="spinner" aria-hidden="true"></span>` : nothing}
      ${p.state === "held" ? "◷ Held on this device" : p.state === "queued" ? "◷ Queued · sends when the turn ends" : p.state === "done" ? (p.result?.state === "done" && p.result.outcome === "delivered" ? `✓ Sent ${time(p.result.at)}` : "Delivery receipt") : "Sending…"}
      ${!refused && (p.state === "held" || p.state === "queued") ? html`<button class="btn btn-quiet" @click=${() => model.cancel(p)}>Cancel</button>` : nothing}
    </div>
    ${
      refused
        ? html`<div
            data-testid="send-refusal"
            data-reason=${reason ?? result.outcome}
            class="refusal"
            role="alert"
            aria-live="assertive"
          >
            ${reason === "conversation_moved" ? "Not sent: A new prompt arrived from another device." : recoveryText(result)}
            ${
              result.outcome === "unknown" || result.outcome === "unconfirmed"
                ? html` <button @click=${() => model.setView("screen")}>
                      Check screen
                    </button>
                    ${result.outcome === "unknown" && p.request.kind === "text" ? html`<button ?disabled=${!model.online} @click=${() => model.checkDelivery(p)}>Check delivery</button>` : nothing}
                    ${p.request.kind === "text" ? html`<button data-testid="send-again" ?disabled=${!canSendAgain(result) || !model.online} @click=${() => model.resend(p, window.confirm("It may already be there. Send again?"))}>Send again</button>` : nothing}`
                : nothing
            }
            ${reason === "conversation_moved" ? html`<button data-testid="send-anyway" @click=${() => model.retry(p)}>Send anyway</button>` : nothing}
            <button class="text-button" @click=${() => model.edit(p)}>
              Edit retained text
            </button>
          </div>`
        : nothing
    }
  </article>`;
}

@customElement("hub-transcript")
export class HubTranscript extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @state() accessor following = true;
  private workingSince = 0;
  private workingKey = "";
  private previousEvents: TranscriptEvent[] | undefined;
  private previousPending = 0;
  private previousKey = "";
  private scrollPositions = new Map<string, number>();
  private frame = 0;
  private turnList: Turn[] = [];
  private positions: number[] = [0];
  private heights = new Map<string, number>();
  private start = 0;
  private end = 20;
  private groupedEvents: TranscriptEvent[] | undefined;
  private anchor: { id: string; offset: number } | undefined;
  private observed = new Set<Element>();
  private filterAnchor: { id: string; offset: number } | undefined;
  private jumpedMessage = "";
  @state() private accessor questionOutside = false;

  private get scrollKey() {
    return this.model.chat.filter === "chat"
      ? `chat:${this.model.chat.agentID}`
      : this.model.draftKey;
  }
  switchFilter(filter: ChatFilter, slot?: ChatSlot) {
    const event = slot?.event;
    const log = this.log;
    if (!log || this.model.chat.filter === filter) return;
    if (filter === "chat" || (this.model.chat.filter === "chat" && !slot)) {
      this.filterAnchor = undefined;
      this.model.setChatContext(undefined);
      this.model.chat.setFilter(filter);
      return;
    }
    const top = log.getBoundingClientRect().top;
    const visible = [
      ...this.querySelectorAll<HTMLElement>("[data-event-id]"),
    ].find((element) => {
      const rect = element.getBoundingClientRect();
      return (
        (event
          ? element.dataset.eventId === event
          : rect.bottom - Math.max(rect.top, top) >= rect.height / 2) &&
        rect.height > 0
      );
    });
    if (!event && log.scrollHeight - log.clientHeight - log.scrollTop <= 48)
      this.latest();
    else if (visible?.dataset.eventId) {
      this.following = false;
      this.filterAnchor = {
        id: visible.dataset.eventId,
        offset: visible.getBoundingClientRect().top - top,
      };
      this.anchor = this.filterAnchor;
    } else if (filter === "log") this.latest();
    if (slot) this.model.setChatContext(slot.key);
    this.model.chat.setFilter(filter);
  }

  private restoreFilterAnchor() {
    const target = this.filterAnchor,
      log = this.log;
    const page = this.model.page;
    if (!target || !log || !page) return;
    const start = Number(page.start.split(":").at(-1));
    const targetOffset = Number(target.id.split(":")[0]);
    const range = transcriptRange(page);
    if (range && targetOffset >= range.end) return;
    if (targetOffset < start && !page.fromStart) {
      this.model.earlier();
      return;
    }
    const all = [...this.querySelectorAll<HTMLElement>("[data-event-id]")];
    const offset = (id?: string) => Number(id?.split(":")[0] ?? "NaN");
    const after = all.find(
      (e) => offset(e.dataset.eventId) >= offset(target.id),
    );
    const element =
      all.find((e) => e.dataset.eventId === target.id) ?? after ?? all.at(-1);
    if (!element) return;
    const rect = element.getBoundingClientRect();
    if (!rect.height) return;
    log.scrollTop += rect.top - log.getBoundingClientRect().top - target.offset;
    this.filterAnchor = undefined;
    this.rememberAnchor();
  }

  private jumpChat(msg: string) {
    const card = [
      ...this.querySelectorAll<HTMLElement>("[data-chat-msg]"),
    ].find((e) => e.dataset.chatMsg === msg);
    if (!card) return false;
    card.scrollIntoView({ block: "center" });
    card
      .querySelector<HTMLElement>("[data-testid=chat-option], textarea")
      ?.focus({ preventScroll: true });
    return true;
  }

  private updateQuestion() {
    const q = this.model.agent?.chatQuestion,
      log = this.log;
    if (!q || !log || this.model.chat.filter === "log" || !this.model.chat.on) {
      this.questionOutside = false;
      return;
    }
    const card = [
      ...this.querySelectorAll<HTMLElement>("[data-chat-msg]"),
    ].find((e) => e.dataset.chatMsg === q.msg);
    const rect = card?.getBoundingClientRect(),
      area = log.getBoundingClientRect();
    this.questionOutside =
      !rect || rect.top >= area.bottom || rect.bottom <= area.top;
  }

  private rememberAnchor() {
    const log = this.log;
    this.anchor = undefined;
    if (!log || this.following) return;
    const top = log.getBoundingClientRect().top;
    for (const element of this.querySelectorAll<HTMLElement>(
      "[data-event-id]",
    )) {
      // Closed details may still give descendants layout rectangles in Chromium.
      if (element.closest("details:not([open]) > :not(summary)")) continue;
      const rect = element.getBoundingClientRect();
      if (rect.height && rect.bottom > top) {
        this.anchor = { id: element.dataset.eventId!, offset: rect.top - top };
        break;
      }
    }
  }
  private restoreAnchor() {
    const log = this.log,
      anchor = this.anchor;
    if (!log || !anchor || this.following) return true;
    for (const element of this.querySelectorAll<HTMLElement>(
      "[data-event-id]",
    )) {
      if (
        element.dataset.eventId !== anchor.id ||
        element.closest("details:not([open]) > :not(summary)")
      )
        continue;
      const rect = element.getBoundingClientRect();
      if (!rect.height) continue;
      log.scrollTop +=
        rect.top - log.getBoundingClientRect().top - anchor.offset;
      return true;
    }
    return false;
  }
  private observer = new ResizeObserver((entries) => {
    let changed = false;
    for (const entry of entries) {
      const id = (entry.target as HTMLElement).dataset.turn;
      const height =
        entry.borderBoxSize[0]?.blockSize ?? entry.contentRect.height;
      if (
        id &&
        height > 0 &&
        Math.abs((this.heights.get(id) ?? 0) - height) > 1
      ) {
        this.heights.set(id, height);
        changed = true;
      }
    }
    // ResizeObserver runs after layout. Use the snapshot from the last stable
    // layout/scroll, before a child (details, streamed text, image) resized.
    this.restoreAnchor();
    if (changed) {
      this.positions = offsets(this.turnList, this.heights);
      this.requestUpdate();
    }
    if (this.following) this.scrollToEnd();
    this.rememberAnchor();
  });

  protected createRenderRoot() {
    return this;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.observer.disconnect();
    this.observed.clear();
    cancelAnimationFrame(this.frame);
  }
  private get log() {
    return this.querySelector<HTMLElement>("[data-testid=transcript]");
  }
  private windowAt(top: number) {
    if (!this.turnList.length) return;
    const log = this.log;
    const edge = log?.getBoundingClientRect();
    const visible = edge
      ? [...this.querySelectorAll<HTMLElement>("[data-turn]")].filter(
          (turn) => {
            const rect = turn.getBoundingClientRect();
            return rect.bottom > edge.top && rect.top < edge.bottom;
          },
        )
      : [];
    const first = visible.length
      ? this.turnList.findIndex((turn) => turn.id === visible[0]!.dataset.turn)
      : indexAt(this.positions, top);
    const last = visible.length
      ? this.turnList.findIndex(
          (turn) => turn.id === visible.at(-1)!.dataset.turn,
        )
      : indexAt(this.positions, top + (log?.clientHeight ?? 844));
    const start = Math.max(0, first - 4);
    const end = Math.min(this.turnList.length, last + 6);
    if (start !== this.start || end !== this.end) {
      this.start = start;
      this.end = end;
      this.requestUpdate();
    }
  }
  private onScroll = () => {
    const el = this.log;
    if (!el) return;
    // Resuming early lets the next live update pull us through the remaining
    // gap, adding a jump to an otherwise native wheel step.
    this.following = el.scrollHeight - el.clientHeight - el.scrollTop <= 1;
    this.scrollPositions.set(this.scrollKey, el.scrollTop);
    this.rememberAnchor();
    this.windowAt(el.scrollTop);
    this.updateQuestion();
  };
  private scrollToEnd() {
    const el = this.log;
    if (el) el.scrollTop = el.scrollHeight;
  }
  latest() {
    this.following = true;
    this.anchor = undefined;
    if (this.turnList.length) {
      this.start = Math.max(0, this.turnList.length - 16);
      this.end = this.turnList.length;
      this.requestUpdate();
    }
    void this.updateComplete.then(() => {
      this.scrollToEnd();
    });
  }
  async jumpTo(id: string) {
    const index = this.turnList.findIndex((turn) =>
      turn.events.some((e) => e.id === id),
    );
    this.following = false;
    this.anchor = undefined;
    if (index >= 0) {
      this.start = Math.max(0, index - 4);
      this.end = Math.min(this.turnList.length, index + 16);
      this.requestUpdate();
    }
    await this.updateComplete;
    const item = [
      ...this.querySelectorAll<HTMLElement>("[data-event-id]"),
    ].find((el) => el.dataset.eventId === id);
    if (item && this.log) {
      this.log.scrollTop +=
        item.getBoundingClientRect().top -
        this.log.getBoundingClientRect().top -
        12;
      this.onScroll();
    }
  }
  protected willUpdate() {
    if (this.scrollKey !== this.previousKey) {
      this.anchor = undefined;
      this.heights.clear();
    } else if (this.restoreAnchor()) {
      this.rememberAnchor();
    }
    const workingKey = `${this.model.route}:${this.model.entryVersion}:${this.model.online}`;
    const newRow = workingKey !== this.workingKey;
    this.workingKey = workingKey;
    if (this.model.agent?.status !== "working" || newRow) {
      this.workingSince = 0;
    }
    if (this.model.agent?.status === "working" && !this.workingSince)
      this.workingSince = Date.now();
    const events =
      this.model.chat.filter === "chat" ? undefined : this.model.page?.events;
    if (events !== this.groupedEvents) {
      this.groupedEvents = events;
      const oldTurns = this.turnList;
      const first = oldTurns[this.start]?.id;
      const last = oldTurns[this.end - 1]?.id;
      this.turnList =
        events &&
        events.length > 150 &&
        this.model.chat.filter === "all" &&
        !this.model.chat.on
          ? turns(events)
          : [];
      const previous = new Map(oldTurns.map((turn) => [turn.id, turn]));
      for (const turn of this.turnList) {
        const old = previous.get(turn.id);
        if (
          !old ||
          old.events.length !== turn.events.length ||
          old.events.some((event, i) => event !== turn.events[i])
        )
          this.heights.delete(turn.id);
      }
      if (!this.following) {
        // Prepending or resetting a page changes indices, not the visible turn.
        const start = this.turnList.findIndex((turn) => turn.id === first);
        const end = this.turnList.findIndex((turn) => turn.id === last);
        this.start = Math.max(0, start);
        this.end = end >= 0 ? end + 1 : this.turnList.length;
      }
      this.positions = offsets(this.turnList, this.heights);
      if (this.following && this.turnList.length) {
        this.start = Math.max(0, this.turnList.length - 16);
        this.end = this.turnList.length;
      }
    }
  }
  protected updated() {
    const chat = this.model.chat.filter === "chat";
    const events = chat ? undefined : this.model.page?.events,
      key = this.scrollKey;
    const changed = events !== this.previousEvents;
    const pendingChanged = this.model.sends.length > this.previousPending;
    const navigation = key !== this.previousKey;
    this.previousKey = key;
    this.previousEvents = events;
    this.previousPending = this.model.sends.length;
    // Keep following through the parent layout before its scroll event can
    // mistake a spacer/window reflow for the user scrolling away.
    if (this.following) this.scrollToEnd();
    else if (this.restoreAnchor()) this.rememberAnchor();
    // Newly created hub-events render in their own Lit update. Keep the old
    // snapshot until those children can supply the same event again.
    void Promise.all(
      [...this.querySelectorAll("hub-event")].map(
        (event) => event.updateComplete,
      ),
    ).then(() => {
      if (this.following) this.scrollToEnd();
      else this.restoreAnchor();
      this.rememberAnchor();
    });
    void Promise.all(
      [...this.querySelectorAll("hub-chat-message")].map(
        (card) => (card as unknown as LitElement).updateComplete,
      ),
    ).then(() => {
      this.restoreFilterAnchor();
      this.updateQuestion();
      if (typeof location !== "undefined") {
        const msg = new URLSearchParams(location.search).get("msg");
        if (msg && this.jumpedMessage !== msg) {
          if (this.jumpChat(msg)) this.jumpedMessage = msg;
          else {
            const m = this.model.chat.messages.get(msg);
            if (
              m &&
              m.peer.addr === this.model.chat.agentID &&
              (chat
                ? this.model.chat.historyMore
                : this.model.page && !this.model.page.fromStart) &&
              this.model.chat.filter !== "log"
            )
              this.model.earlier();
          }
        }
      }
    });
    const observed = new Set<Element>(
      this.querySelectorAll("[data-turn], .col, [data-testid=transcript]"),
    );
    for (const element of this.observed)
      if (!observed.has(element)) this.observer.unobserve(element);
    for (const element of observed)
      if (!this.observed.has(element)) this.observer.observe(element);
    this.observed = observed;
    if (changed || pendingChanged || navigation) {
      cancelAnimationFrame(this.frame);
      this.frame = requestAnimationFrame(() => {
        if (navigation && this.log) {
          const saved = this.scrollPositions.get(key);
          if (this.filterAnchor) return;
          if (saved === undefined && (chat || events?.length)) this.latest();
          else {
            this.log.scrollTop = saved ?? 0;
            this.onScroll();
          }
        } else if (pendingChanged || (!navigation && this.following && changed))
          this.latest();
      });
    }
  }
  private renderHistory() {
    const m = this.model;
    const rows = m.chat.history;
    const listed = new Set(rows.map((row) => row.msg));
    const pending = new Set(m.chat.pendingCards.map((row) => row.msg));
    const unlisted = [...pending].filter((id) => !listed.has(id));
    let previousConv: string | undefined;
    return html`<div class="col">
      <div class="chat-edge">
        ${
          !m.chat.historyReady
            ? this.loadingChat()
            : m.chat.loadingHistory
              ? html`<span class="spinner" aria-hidden="true"></span>Loading
                  earlier messages…`
              : m.chat.historyMore
                ? html`<button
                    class="btn btn-quiet"
                    @click=${() => m.earlier()}
                  >
                    Load earlier messages
                  </button>`
                : "Start of chat"
        }
      </div>
      ${repeat(
        rows,
        (row) => row.msg,
        (row) => {
          const conv =
            row.dir === "in" ? (row.senderConv ?? row.slot?.key) : row.readConv;
          const divider = conv && previousConv && conv !== previousConv;
          if (conv) previousConv = conv;
          const slot = m.chat.contextSlot(row);
          return html`${divider ? html`<div class="chat-conversation-divider">New conversation</div>` : nothing}${chatBlock(row.msg, slot?.event ?? "", m, pending.has(row.msg), slot)}`;
        },
      )}
      ${unlisted.length ? html`<div class="chat-pending" data-testid="chat-pending">${unlisted.map((id) => chatBlock(id, "", m, true))}</div>` : nothing}
      ${m.chat.localReceipts.map((row) => chatBlock(row.msg, "", m))}
    </div>`;
  }
  private loadingChat() {
    return html`<span role="status"
      ><span class="spinner" aria-hidden="true"></span>Loading chat…</span
    >`;
  }
  private renderTranscript() {
    const m = this.model,
      page = m.page,
      events = page?.events ?? [];
    const total = this.positions.at(-1) ?? 0;
    if (m.chat.on && !page)
      return html`<div class="col">
        <div class="chat-edge">${this.loadingChat()}</div>
      </div>`;
    const slots = transcriptChats(m, events);
    const pending =
      m.chat.on && m.chat.filter !== "log"
        ? m.chat.pendingCards.filter((p) => !slots.attached.has(p.msg))
        : [];
    return html`<div class="col">
      ${page && !page.fromStart ? html`<button class="load-earlier" @click=${() => m.earlier()}>Load earlier messages</button>` : nothing}
      ${!page ? html`<div class="skeleton">Loading conversation…</div>` : nothing}
      ${
        this.turnList.length
          ? html`
              ${spacer(this.positions[this.start] ?? 0)}
              ${repeat(
                this.turnList.slice(this.start, this.end),
                (turn) => turn.id,
                (turn) =>
                  html`<div class="virtual-turn" data-turn=${turn.id}>
                    ${blocks(turn.events, m, slots)}
                  </div>`,
              )}
              ${spacer(Math.max(0, total - (this.positions[this.end] ?? total)))}
            `
          : blocks(chatTimeline(events, slots, m), m, slots)
      }
      ${m.sends
        .filter((p) => p.request.kind === "text" || p.request.kind === "raw")
        .filter((p) => !echoCovered(p, page))
        .map((p) => pendingView(p, m))}
      ${m.agent?.answered ? html`<div class="receipt" role="status" aria-live="polite" data-testid="ask-receipt"><span class="ok">✓</span><span>${m.agent.answered.elsewhere ? `Answered at the terminal · ${time(m.agent.answered.at)}` : html`${m.agent.answered.typed ? `${m.agent.answered.by === "This phone" ? "You" : m.agent.answered.by} typed an answer` : html`${m.agent.answered.by === "This phone" ? "You chose" : `${m.agent.answered.by} chose`} <b>${m.agent.answered.label}</b>`} · ${time(m.agent.answered.at)} · ${m.agent.answered.by === "This phone" ? "this phone" : m.agent.answered.by}`}</span></div>` : nothing}
      ${
        m.agent?.status === "working"
          ? html`<div class="working working-row">
              <span class="mark mark--working" aria-hidden="true"></span
              ><span class="working-text"
                >Working ·
                <hub-age
                  precise
                  .since=${m.agent.turnStartedAt ?? m.agent.since}
                  .now=${m.now}
                ></hub-age>
                · ${m.agent.line2?.text ?? "Waiting for output"}</span
              >${
                m.online
                  ? html`<button
                      type="button"
                      class="btn btn-quiet stop"
                      data-testid="stop"
                      aria-label="Stop (sends Esc)"
                      title="Stop: sends Esc to the agent"
                      aria-disabled=${m.interruptPending}
                      @click=${async () => {
                        if (
                          m.interruptPending ||
                          Date.now() - this.workingSince < 600
                        )
                          return;
                        void m.keypress("Escape", "stop");
                      }}
                    >
                      ${m.interruptPending ? html`<span class="spinner"></span>Stopping…` : html`${icon("stop")}Stop`}
                    </button>`
                  : nothing
              }
            </div>`
          : nothing
      }
      ${(slots.cards.get("") ?? []).map((id) => chatBlock(id, "", m))}
      ${pending.length ? html`<div class="chat-pending" data-testid="chat-pending">${pending.map((row) => chatBlock(row.msg, "", m, true))}</div>` : nothing}
      ${m.chat.filter !== "log" ? m.chat.localReceipts.map((row) => chatBlock(row.msg, "", m)) : nothing}
      ${inputNotice(m, "stop")}
    </div>`;
  }
  protected render() {
    const m = this.model,
      page = m.page,
      events = page?.events ?? [];
    const chatOnly = m.chat.filter === "chat";
    const loaded = !m.chat.on || (chatOnly ? m.chat.historyReady : !!page);
    return html`<div
      data-testid="transcript"
      role="log"
      aria-label="Conversation transcript"
      tabindex="0"
      data-event-count=${chatOnly ? 0 : events.length}
      @scroll=${this.onScroll}
    >
      ${chatOnly ? this.renderHistory() : this.renderTranscript()}
      ${
        loaded && this.questionOutside && m.agent?.chatQuestion
          ? html`<button
              type="button"
              class="jump-ask"
              data-testid="chat-jump"
              @click=${() => {
                if (!this.jumpChat(m.agent!.chatQuestion!.msg)) m.earlier();
              }}
            >
              ▲ ${m.agent.label || m.agent.name} asked you · Show
            </button>`
          : nothing
      }
      ${loaded && !this.following ? html`<button class="jump-latest" data-testid="jump-latest" @click=${() => this.latest()}>↓ Latest</button>` : nothing}
    </div>`;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-transcript": HubTranscript;
  }
}
