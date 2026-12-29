import { carryOpen, saidByUser } from "./own-fold.ts";
import type { ChatFilter, ChatMessage, ChatSlot } from "../shared/chat.ts";
import { chatBlock, chatTimeline, transcriptChats } from "./chat-view.ts";
import "./age.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { canSendAgain, recoveryText } from "../shared/recovery.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { keyed } from "lit/directives/keyed.js";
import { ref } from "lit/directives/ref.js";
import { repeat } from "lit/directives/repeat.js";
import type { Page, TranscriptEvent } from "../shared/protocol.ts";
import type { HubStore, Pending } from "./model.ts";
import { echoCovered, transcriptRange } from "./model.ts";
import "./event.ts";
import { blocks } from "./blocks.ts";
import { folds, foldView, noFolds } from "./fold.ts";
import type { FoldLine, Folds, FoldView } from "./fold.ts";
import { starts } from "./answers.ts";
import { clearedAbove } from "./clear-view.ts";
import { placeKey } from "./grouping.ts";
import { inputNotice } from "./input-notice.ts";
import { line2Says } from "./plain-line.ts";
import { asOf, time } from "./presentation.ts";
import { startedBy, subagentOf } from "./subagent.ts";
import { subagentEmpty, subagentWorking } from "./subagent-view.ts";
import { taskLine } from "./task-line.ts";
import { leftLine } from "./left-line.ts";
import { icon, marked } from "./icons.ts";
import { boxHold } from "./boxes.ts";
import { boxEnd, closedQuestions, loginNotice } from "./box-end.ts";
import { boxPending } from "./box-send-view.ts";
import { goesInMidTurn } from "./harness.ts";
import { isBoxTarget } from "../shared/box-address.ts";
import { indexAt, offsets, turns } from "./window.ts";
import type { Turn } from "./window.ts";

type ScrollPosition = number | "end";
type HistoryAnchor = { msg: string; offset: number };
type TranscriptAnchor = {
  id: string;
  offset: number;
  msg?: string;
  uid?: string;
  /** In a turn that began before what's loaded. */
  cut?: true;
};
/** The event a drawn row goes by. */
const rowID = (id: string) => id.replace(/^(steps|turn):/, "");
type Place = TranscriptAnchor & {
  uid: string;
  /** Not a row the reader saw, but one near those. A closed group stands for it. */
  near?: true;
};
/** How many times earlier messages are read to find the reader's place. The hub reads back to the
 * first message, so this bounds how long one who was far up waits: each is a read of the file. */
const seekPages = 20;

function spacer(height: number) {
  return html`<div
    aria-hidden="true"
    ${ref((element) => {
      if (element instanceof HTMLElement) element.style.height = `${height}px`;
    })}
  ></div>`;
}

/** Where to put a reader whose screen showed `places`, top first, on a page that replaced theirs.
 * `before` is the order of the page they were on. Their own rows if the page has the topmost, or
 * has a part above it, so that the row was withdrawn; then, if the whole screen was, the rows
 * nearest to it in that order. Undefined if the page begins below the reader, unless `anyway`:
 * then earlier pages are worth reading. */
function placesOn(
  places: Place[],
  before: TranscriptEvent[],
  page: Page,
  anyway = false,
): Place[] | undefined {
  const uids = page.events.flatMap((e) => e.uid ?? []);
  const here = new Set(uids);
  const top = places[0]!;
  if (here.has(top.uid)) return places;
  const order = new Map(
    before.flatMap((e) => e.uid ?? []).map((uid, i) => [uid, i]),
  );
  const from = order.get(top.uid)!;
  // It reaches past the reader if something stands ahead of what it shares with their page, or
  // that begins above them.
  const first = uids.findIndex((uid) => order.has(uid));
  const past =
    anyway ||
    page.fromStart ||
    first > 0 ||
    (!first && order.get(uids[0]!)! < from);
  if (!past) return;
  if (places.some((p) => here.has(p.uid))) return places;
  const to = order.get(places.at(-1)!.uid)!;
  const distance = (at: number) => (at < from ? from - at : at - to);
  return [...order]
    .filter(([uid]) => here.has(uid))
    .sort((a, b) => distance(a[1]) - distance(b[1]))
    .slice(0, 16)
    .map(([uid, at]) => ({
      id: uid,
      uid,
      // What follows the gap moves up to where the reader's rows began.
      offset: at < from ? 0 : Math.max(0, top.offset),
      near: true,
    }));
}
/** Whether a turn measured with one of these is as high with the other: by `uid`, a box's page
 * that replaces another keeps its heights. */
function sameHeight(a: TranscriptEvent, b: TranscriptEvent) {
  return a === b || (!!a.uid && a.uid === b.uid);
}

function receiptLead(r: { lead: string; label?: string }) {
  return r.label ? html`${r.lead} <b>${r.label}</b>` : r.lead;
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
      ${saidByUser(model, p.label, `pending:${p.request.rid}`)}
    </div>
    <div class="msg-meta">
      ${p.state === "sending" ? html`<span class="spinner" aria-hidden="true"></span>` : nothing}
      ${p.state === "held" ? marked("◷ Held on this device") : p.state === "queued" ? marked(model.agent?.box ? `◷ Waiting · goes in ${goesInMidTurn(model, model.agent) ? "at a safe point" : "after this turn"}` : "◷ Queued · sends when the turn ends") : p.state === "done" ? (p.result?.state === "done" && p.result.outcome === "delivered" ? `✓ ${model.agent?.box ? "Taken by the agent" : "Sent"} ${time(p.result.at)}` : "Delivery receipt") : "Sending…"}
      ${!refused && (p.state === "held" || p.state === "queued") ? html`<button class="btn btn-quiet" data-once @click=${() => model.cancel(p)}>Cancel</button>` : nothing}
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
            ${p.oldDevice === "queued" ? "May still be waiting at the hub: this device was paired again. Sending again could send it twice." : p.oldDevice ? "May not have arrived: this device was paired again. Check the screen before sending again." : reason === "conversation_moved" ? "Not sent: A new prompt arrived from another device." : recoveryText(result)}
            ${
              result.outcome === "unknown" || result.outcome === "unconfirmed"
                ? html` <button @click=${() => model.setView("screen")}>
                      Check screen
                    </button>
                    ${result.outcome === "unknown" && p.request.kind === "text" ? html`<button ?disabled=${!model.online} @click=${() => model.checkDelivery(p)}>Check delivery</button>` : nothing}
                    ${p.request.kind === "text" ? html`<button data-testid="send-again" ?disabled=${!canSendAgain(result) || !model.online} @click=${() => model.resend(p, window.confirm("It may already be there. Send again?"))}>Send again</button>` : nothing}`
                : nothing
            }
            ${reason === "conversation_moved" ? html`<button data-testid="send-anyway" data-once @click=${() => model.retry(p)}>Send anyway</button>` : nothing}
            <button class="text-button" @click=${() => model.edit(p)}>
              Edit
            </button>
          </div>`
        : nothing
    }
  </article>`;
}

/** When the latest of these was written. */
const newest = (events: TranscriptEvent[]) =>
  events.reduce((at, e) => Math.max(at, (e.ts && Date.parse(e.ts)) || 0), 0);

/** One line: a long machine name is cut, the words after it aren't. */
export function awayLine([name, wrong]: [string, string], rest = "") {
  return html`<span class="away-line" role="status"
    ><span>${name}</span><span>&nbsp;${wrong}${rest}</span></span
  >`;
}

type Kept = {
  places: Map<string, ScrollPosition>;
  rows: Map<string, { anchor: TranscriptAnchor; places: Place[] }>;
  heights: Map<string, Map<string, number>>;
  /** What the reader has seen and chosen of each conversation's turns. */
  views: Map<string, FoldView>;
};
const keptPlaces = new WeakMap<HubStore, Kept>();
/** Where the places of a reader who isn't at the end are kept over a reload. */
const overReload = "noclip.places";
/** Begins with what the page before a reload left, and leaves it for the next. */
function startPlaces() {
  const kept: Kept = {
    places: new Map(),
    rows: new Map(),
    heights: new Map(),
    views: new Map(),
  };
  try {
    for (const [key, position, rows] of JSON.parse(
      sessionStorage.getItem(overReload) ?? "[]",
    ) as [string, ScrollPosition, ReturnType<Kept["rows"]["get"]>][]) {
      kept.places.set(key, position);
      if (rows) kept.rows.set(key, rows);
    }
    sessionStorage.removeItem(overReload);
  } catch {
    // Without it, a conversation opens at its end.
  }
  addEventListener("pagehide", () => {
    const places = [...kept.places]
      .filter(([, position]) => position !== "end")
      .map(([key, position]) => [key, position, kept.rows.get(key)]);
    try {
      sessionStorage.setItem(overReload, JSON.stringify(places));
    } catch {
      // As above.
    }
  });
  return kept;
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
  /** Where the reader was in each conversation, and how high its turns are. Kept with the model:
   * this element goes while Settings or History stands in its place. */
  private get kept() {
    let kept = keptPlaces.get(this.model);
    if (!kept) keptPlaces.set(this.model, (kept = startPlaces()));
    return kept;
  }
  private get scrollPositions() {
    return this.kept.places;
  }
  /** Where the last move to the end came to. */
  private endTop = -1;
  /** Where the last scroll left the transcript: a move up from it is the reader's. */
  private lastTop = 0;
  /** Where the transcript was scrolled to when last looked at: elsewhere, it has been scrolled
   * since, and the event that says so is still to come. -1 before it has been looked at. */
  private seenTop = -1;
  private restoringScroll:
    { key: string; position: ScrollPosition | HistoryAnchor } | undefined;
  private frame = 0;
  private turnList: Turn[] = [];
  /** What of the turns on screen is folded. */
  private folds: Folds = noFolds;
  private cut = new Set<string>();
  /** The first row in sight that isn't in such a turn, as `anchor` was noted. */
  private beyond: TranscriptAnchor | undefined;
  private positions: number[] = [0];
  private heights = new Map<string, number>();
  private start = 0;
  private end = 20;
  private groupedVirtual = false;
  private groupedEvents: TranscriptEvent[] | undefined;
  private anchor: TranscriptAnchor | undefined;
  /** What the reader has on screen that has a `uid`, from the top: a box's places. */
  private places: Place[] = [];
  /** Set while earlier pages are read for the reader's place, with the page they're on: it
   * stays on screen until the place is there. */
  private seek:
    { shown: Page; pages: number; failures: number; at: number } | undefined;
  private previousPage: Page | undefined;
  /** Go to the oldest rows once they're drawn. */
  private toTop = false;
  private observed = new Set<Element>();
  private filterAnchor: TranscriptAnchor | undefined;
  private jumpedMessage = "";
  @state() private accessor questionOutside = false;

  private get scrollKey() {
    const { filter, agentID } = this.model.chat;
    return filter === "chat" ? `chat:${agentID}` : this.model.draftKey;
  }
  private get scrollReady() {
    const { chat, page, chatWithoutTranscript } = this.model;
    return (
      !chat.on ||
      (chat.filter === "chat"
        ? chat.historyReady && !this.waitingForHistoryAnchor
        : chatWithoutTranscript
          ? true
          : !!page)
    );
  }
  private get waitingForHistoryAnchor() {
    const position = this.restoringScroll?.position;
    return (
      typeof position === "object" &&
      !this.model.chat.history.some((row) => row.msg === position.msg)
    );
  }
  private historyAnchor(
    log: HTMLElement,
    sameConversation = false,
  ): HistoryAnchor | undefined {
    const bounds = log.getBoundingClientRect();
    const cards = [
      ...log.querySelectorAll<HTMLElement>("[data-chat-msg]"),
    ].filter((card) => {
      const row = this.model.chat.messages.get(card.dataset.chatMsg ?? "");
      return row && (!sameConversation || row.conversation === this.model.key);
    });
    const card =
      cards.find((el) => el.getBoundingClientRect().top >= bounds.top) ??
      cards.at(-1);
    if (card?.dataset.chatMsg)
      return {
        msg: card.dataset.chatMsg,
        offset: Math.max(
          0,
          Math.min(
            bounds.height - 1,
            card.getBoundingClientRect().top - bounds.top,
          ),
        ),
      };
    return undefined;
  }
  private transcriptAnchor(log: HTMLElement) {
    const bounds = log.getBoundingClientRect();
    const first = [
      ...log.querySelectorAll<HTMLElement>("[data-chat-msg]"),
    ].find((el) => {
      const rect = el.getBoundingClientRect();
      return (
        rect.height > 0 &&
        Math.min(rect.bottom, bounds.bottom) - Math.max(rect.top, bounds.top) >=
          rect.height / 2
      );
    });
    if (!first) return undefined;
    const { chat, key } = this.model;
    if (!key) return undefined;
    const row =
      first.dataset.chatMsg && chat.messages.get(first.dataset.chatMsg);
    const slot = row ? chat.contextSlot(row) : undefined;
    if (slot?.key === key && row)
      return {
        id: slot.event,
        msg: row.msg,
        offset: first.getBoundingClientRect().top - bounds.top,
      };
    return undefined;
  }
  private pageForHistoryAnchor() {
    const restoration = this.restoringScroll;
    const position = restoration?.position;
    const { chat, online } = this.model;
    if (
      !restoration ||
      typeof position !== "object" ||
      !this.waitingForHistoryAnchor ||
      !chat.historyReady ||
      chat.loadingHistory
    )
      return;
    const restoreEnd = () => {
      this.restoringScroll = { key: restoration.key, position: "end" };
      this.following = true;
      this.requestUpdate();
    };
    if (online && chat.historyMore)
      void chat.loadHistory(true).then((loaded) => {
        if (!loaded && this.restoringScroll === restoration) restoreEnd();
      });
    else restoreEnd();
  }
  switchFilter(filter: ChatFilter, slot?: ChatSlot) {
    const current = this.model.chat.filter;
    const log = this.log;
    if (!log || current === filter) return;
    this.seek = undefined;
    const nearEnd = log.scrollHeight - log.clientHeight - log.scrollTop <= 48;
    if (current === "chat" || filter === "chat") {
      if (
        this.scrollKey === this.previousKey &&
        this.scrollReady &&
        !this.restoringScroll &&
        !this.filterAnchor
      )
        this.scrollPositions.set(
          this.scrollKey,
          nearEnd ? "end" : log.scrollTop,
        );
      if (!slot) {
        this.filterAnchor = undefined;
        const history =
          filter === "chat" && !nearEnd ? this.historyAnchor(log) : undefined;
        this.model.setChatContext(undefined);
        if (filter === "chat") {
          const key = `chat:${this.model.chat.agentID}`;
          this.restoringScroll = {
            key,
            position:
              history ??
              (nearEnd ? "end" : (this.scrollPositions.get(key) ?? "end")),
          };
        } else if (filter === "all") {
          if (nearEnd) {
            this.restoringScroll = {
              key: this.model.draftKey,
              position: "end",
            };
          } else {
            this.filterAnchor = this.transcriptAnchor(log);
            if (this.filterAnchor) this.following = false;
            else {
              const history = this.historyAnchor(log, true);
              if (history) {
                this.restoringScroll = {
                  key: this.model.draftKey,
                  position: history,
                };
                this.following = false;
              }
            }
          }
        }
        this.model.chat.setFilter(filter);
        return;
      }
    }
    const event = slot?.event && this.placeOf(slot.event);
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
    if (!event && nearEnd) this.latest();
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
      // Not again after a refusal: that's for the reader to ask.
      if (!this.model.earlierRefusal) this.model.earlier();
      return;
    }
    const all = [...this.querySelectorAll<HTMLElement>("[data-event-id]")];
    const offset = (id?: string) => Number(id?.split(":")[0] ?? "NaN");
    const after = all.find(
      (e) => offset(e.dataset.eventId) >= offset(target.id),
    );
    const element =
      all.find((e) => target.msg && e.dataset.chatMsg === target.msg) ??
      all.find((e) => e.dataset.eventId === target.id) ??
      after ??
      all.at(-1);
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
    // Under Screen no card has a place: looked at again once back.
    if (!log.clientHeight) return;
    const card = [
      ...this.querySelectorAll<HTMLElement>("[data-chat-msg]"),
    ].find((e) => e.dataset.chatMsg === q.msg);
    const rect = card?.getBoundingClientRect(),
      area = log.getBoundingClientRect();
    this.questionOutside =
      !rect || rect.top >= area.bottom || rect.bottom <= area.top;
  }

  /** The page the rows on screen are of. */
  private get shown() {
    return this.seek ? this.seek.shown : this.model.page;
  }

  private rememberAnchor() {
    const log = this.log;
    // Under Screen it has no size and no row to see: what was kept stays for the way back.
    if (log && !log.clientHeight) return;
    this.anchor = this.beyond = undefined;
    this.places = [];
    if (log) this.seenTop = log.scrollTop;
    if (!log || this.following) return;
    // Gone to the very top, past rows that aren't drawn yet: the reader is at the top, not at
    // the row that shows under the room left for them.
    const above = this.querySelector("[data-turn]")?.previousElementSibling;
    if (!log.scrollTop && above instanceof HTMLElement && above.offsetHeight)
      return;
    const { top, bottom } = log.getBoundingClientRect();
    for (const element of this.querySelectorAll<HTMLElement>(
      "[data-event-id]",
    )) {
      // Closed details may still give descendants layout rectangles in Chromium.
      const { chatMsg, eventId, uid } = element.dataset;
      if (
        (!eventId && !chatMsg) ||
        element.closest("details:not([open]) > :not(summary)")
      )
        continue;
      const rect = element.getBoundingClientRect();
      if (!rect.height || rect.bottom <= top) continue;
      if (this.anchor && rect.top >= bottom) break;
      const cut = this.cut.has(rowID(eventId ?? ""));
      const at: TranscriptAnchor = {
        id: eventId ?? "",
        offset: rect.top - top,
        ...(chatMsg ? { msg: chatMsg } : {}),
        ...(cut ? { cut } : {}),
      };
      this.anchor ??= at;
      if (!cut) this.beyond ??= at;
      // With `uid`s, all that's on screen is kept: a new page may lack the first.
      if (uid) this.places.push({ ...at, uid });
    }
    const { anchor, places } = this;
    if (anchor && !this.restoringScroll)
      this.kept.rows.set(this.scrollKey, { anchor, places });
  }
  private restoreAnchor() {
    const log = this.log,
      anchor = this.anchor;
    if (!log || !anchor || this.following) return true;
    const elements = [...this.querySelectorAll<HTMLElement>("[data-event-id]")];
    // An event without a `uid` doesn't stand in for one with: its ID may now be another's.
    let held = this.places.length ? this.places : [anchor];
    // The start of a turn has just come: a row noted in one that began before what was loaded
    // isn't in such a turn now. What it changes of that turn, its answer's line for one, would
    // move what follows, so a row of a later turn holds the place, where one was in sight.
    if (held.some((at) => at.cut && !this.cut.has(rowID(at.id))))
      held = this.places.length
        ? [...held].sort((a, b) => Number(!!a.cut) - Number(!!b.cut))
        : [this.beyond ?? anchor];
    for (const at of held) {
      // A closed group goes by its first row. Once an earlier page has brought steps to it,
      // it's found by that row, now inside it.
      const gone =
        at.id.startsWith("steps:") &&
        !elements.some((e) => e.dataset.eventId === at.id);
      const id = gone ? at.id.slice("steps:".length) : at.id;
      for (let element of elements) {
        if (
          at.msg
            ? element.dataset.chatMsg !== at.msg
            : element.dataset.eventId !== id
        )
          continue;
        const folded = element.closest("details:not([open]) > :not(summary)");
        if (folded) {
          if (!("near" in at) && !gone) continue;
          element = folded.parentElement!.querySelector("summary")!;
        }
        const rect = element.getBoundingClientRect();
        if (!rect.height) continue;
        log.scrollTop += rect.top - log.getBoundingClientRect().top - at.offset;
        return true;
      }
    }
    // None of them is drawn: a folded turn's line stands for its rows.
    for (const at of this.places.length ? this.places : [anchor]) {
      const line = this.folds.standsFor.get(at.id.replace(/^steps:/, ""));
      const element =
        line && elements.find((e) => e.dataset.eventId === line.id);
      if (!element) continue;
      log.scrollTop +=
        element.getBoundingClientRect().top -
        log.getBoundingClientRect().top -
        at.offset;
      return true;
    }
    return false;
  }
  /** A box's page can replace the one on screen and begin below what the reader is at, which is
   * then read for, by `uid`. Terminal agents have none, and nothing changes for them. */
  private findPlace(page: Page) {
    const top = this.places[0];
    if (this.following || this.seek || !top || !this.previousPage) return;
    if (!page.events.some((e) => e.uid === top.uid))
      this.seek = {
        shown: this.previousPage,
        pages: 0,
        failures: this.model.earlierFailures,
        at: 0,
      };
  }
  /** Ends the search, before anything is drawn: the page has a place for the reader, or there's
   * no more to read. Says where to put them, if anywhere. */
  private endSeek(): Place[] | undefined {
    const page = this.model.page,
      seek = this.seek;
    if (!seek || !page) return;
    // The reader has gone to the end, or to where nothing has a `uid`.
    if (this.following || !this.places.length) {
      this.seek = undefined;
      return;
    }
    // What's on screen now: they may have read on in the old page meanwhile.
    let places = placesOn(this.places, seek.shown.events, page);
    if (!places) {
      if (
        // The last page asked for counts once it's here.
        !(seek.pages >= seekPages && this.model.canReadEarlier) &&
        seek.failures === this.model.earlierFailures
      )
        return;
      places = placesOn(this.places, seek.shown.events, page, true)!;
    }
    this.seek = undefined;
    return places;
  }
  /** Has the reader put there, once the new page is drawn. */
  private goTo(places: Place[]) {
    this.places = places;
    this.anchor = places[0];
    if (!places.length) {
      // Nothing of the page they were on is left: the oldest comes nearest.
      this.start = 0;
      this.end = Math.min(this.turnList.length, 16);
      this.toTop = true;
      return;
    }
    const turn = (uid: string) =>
      this.turnList.some((t) => t.events.some((e) => e.uid === uid));
    const first = places.find((p) => turn(p.uid));
    if (first) this.showTurn((event) => event.uid === first.uid);
  }
  /** Asks for the next earlier page. Not so fast that the hub refuses it (20 `conv.*` a second). */
  private readOn() {
    const seek = this.seek;
    if (!seek || !this.model.canReadEarlier) return;
    const wait = seek.at + 100 - Date.now();
    if (wait > 0) {
      setTimeout(() => this.requestUpdate(), wait);
      return;
    }
    seek.at = Date.now();
    seek.pages++;
    this.model.earlier();
  }
  /** Has the window of a long conversation hold the turn with this event. */
  private showTurn(wanted: (event: TranscriptEvent) => boolean) {
    const index = this.turnList.findIndex((turn) => turn.events.some(wanted));
    if (index < 0 || (index >= this.start && index < this.end)) return;
    this.start = Math.max(0, index - 4);
    this.end = Math.min(this.turnList.length, index + 16);
    this.requestUpdate();
  }
  /** What stands above the oldest row, while there is more of the conversation. */
  private renderEarlier() {
    const m = this.model;
    // The pages read for the reader's place are on their way too.
    if (this.seek || m.readingEarlier)
      return html`<div class="chat-edge" role="status">
        <span class="spinner" aria-hidden="true"></span>Loading earlier
        messages…
      </div>`;
    if (!m.online)
      return html`<div class="chat-edge">
        Earlier messages load when you’re connected again.
      </div>`;
    const refusal = m.earlierRefusal;
    return html`${refusal ? html`<div class="chat-edge" role="alert">Couldn’t load earlier messages. ${refusal}</div>` : nothing}<button
        class="load-earlier"
        @click=${() => m.earlier()}
      >
        ${refusal ? "Try again" : "Load earlier messages"}
      </button>`;
  }
  /** What stands on the screen for the event with this ID. */
  private placeOf(id: string) {
    const event = this.model.page?.events.find((e) => e.id === id);
    return event ? placeKey(event) : id;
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
    this.updateQuestion();
  });

  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    // `toggle` doesn't bubble.
    this.addEventListener("toggle", this.toggled, true);
    this.addEventListener("hub-hold", this.hold);
    this.addEventListener("hub-fold", this.fold);
  }
  /** Keeps what the reader opens or closes: a folded group by each of its rows, since a page
   * may start in the middle of one. */
  private toggled = (event: Event) => {
    const details = event.target as HTMLDetailsElement;
    const group = details.matches(".folded-steps");
    const rows = group
      ? [...details.querySelectorAll<HTMLElement>("[data-uid]")]
      : [details.closest<HTMLElement>("[data-uid]")];
    for (const row of rows)
      this.model.unfold(
        group ? "steps" : "details",
        row?.dataset.uid,
        details.open,
      );
  };
  private get view() {
    let view = this.kept.views.get(this.scrollKey);
    if (!view) this.kept.views.set(this.scrollKey, (view = foldView()));
    return view;
  }
  /** Opens or closes a turn, at its line's press. */
  private fold = async (event: Event) => {
    const { keys, open } = (event as CustomEvent<FoldLine>).detail;
    this.hold();
    this.setFold(keys, !open);
    await this.updateComplete;
    await Promise.all(
      [...this.querySelectorAll("hub-event")].map((row) => row.updateComplete),
    );
    this.seeEnd();
  };
  /** Where what was opened or closed still ends in sight, nothing has scrolled to say so: the
   * end is followed again, and no button offers to go there. */
  private seeEnd() {
    const log = this.log;
    if (!log?.clientHeight || this.following) return;
    if (log.scrollHeight - log.clientHeight - log.scrollTop > 1) return;
    this.following = true;
    this.scrollPositions.set(this.scrollKey, "end");
    this.rememberAnchor();
  }
  private setFold(keys: string[], open: boolean) {
    for (const key of keys) this.view.chosen.set(key, open);
    this.requestUpdate();
  }
  /** The turns of these events that are folded now. */
  private readFolds(
    events: TranscriptEvent[],
    slots?: ReturnType<typeof transcriptChats>,
  ) {
    const m = this.model,
      view = this.view,
      agent = m.agent,
      sub = subagentOf(m);
    // Of one with nothing in it yet, whatever ends from now on is new.
    if (view.since === undefined && m.answeredOpen)
      view.since = events.length ? newest(events) : Date.now();
    const last = Date.parse(events.at(-1)?.ts ?? "");
    // A turn that started after the last record is a later one, whose message isn't here yet.
    const running = sub
      ? !!sub.task
      : (agent?.status === "working" || agent?.status === "blocked") &&
        !(agent.turnStartedAt && agent.turnStartedAt > last);
    const tasks = agent?.background?.tasks ?? [];
    return folds(events, view, {
      running,
      runs: (call) => {
        const id = startedBy(m, call);
        return tasks.some((task) => task.call === call || task.id === id);
      },
      thinkingHidden: m.thinkingHidden,
      earlier: !!this.shown && !this.shown.fromStart,
      timed: !!m.page && isBoxTarget(m.page.m),
      cards: slots?.cards,
    });
  }
  /** Something is about to grow under the reader's finger: the end is no longer followed, so
   * that the rows in sight stay. */
  private hold = () => {
    this.following = false;
    this.rememberAnchor();
  };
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
    const drawn = [...this.querySelectorAll<HTMLElement>("[data-turn]")];
    const visible = edge
      ? drawn.filter((turn) => {
          const rect = turn.getBoundingClientRect();
          return rect.bottom > edge.top && rect.top < edge.bottom;
        })
      : [];
    let first = visible.length
      ? this.turnList.findIndex((turn) => turn.id === visible[0]!.dataset.turn)
      : indexAt(this.positions, top);
    let last = visible.length
      ? this.turnList.findIndex(
          (turn) => turn.id === visible.at(-1)!.dataset.turn,
        )
      : indexAt(this.positions, top + (log?.clientHeight ?? 844));
    // A jump can show the room left for rows that aren't drawn, beside ones that are: what
    // belongs there is found by its height.
    if (edge && visible.length) {
      const above = visible[0]!.getBoundingClientRect().top - edge.top,
        below = edge.bottom - visible.at(-1)!.getBoundingClientRect().bottom;
      if (above > 0 && visible[0] === drawn[0])
        first = indexAt(this.positions, this.positions[first]! - above);
      if (below > 0 && visible.at(-1) === drawn.at(-1))
        last = indexAt(this.positions, this.positions[last + 1]! + below);
    }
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
    // Under Screen it has no size and reads as at 0, and so as at its end: nothing to learn.
    if (
      !el?.clientHeight ||
      this.restoringScroll ||
      this.scrollKey !== this.previousKey
    )
      return;
    this.seenTop = el.scrollTop;
    const atEnd = el.scrollHeight - el.clientHeight - el.scrollTop <= 1;
    // A move to the end is told a frame later, and more may have come under it: that's no
    // one scrolling away.
    if (!atEnd && this.following && el.scrollTop === this.endTop) {
      this.scrollToEnd();
      return;
    }
    // Resuming early lets the next live update pull us through the remaining
    // gap, adding a jump to an otherwise native wheel step.
    this.following = atEnd;
    const up = el.scrollTop < this.lastTop;
    this.lastTop = el.scrollTop;
    // Near the top, the earlier messages are read before they're asked for. After a refusal
    // the button is left to the reader.
    if (
      up &&
      el.scrollTop < el.clientHeight / 2 &&
      !this.seek &&
      !this.model.earlierRefusal &&
      this.model.chat.filter !== "chat" &&
      !this.model.chatWithoutTranscript
    )
      this.model.earlier();
    this.scrollPositions.set(
      this.scrollKey,
      this.following ? "end" : el.scrollTop,
    );
    this.rememberAnchor();
    this.windowAt(el.scrollTop);
    this.updateQuestion();
  };
  private scrollToEnd() {
    const el = this.log;
    // Under Screen nothing scrolls, and the 0 it reads as isn't where its end is.
    if (!el?.clientHeight) return;
    el.scrollTop = el.scrollHeight;
    this.endTop = this.seenTop = el.scrollTop;
  }
  /** What's above has moved the transcript on the screen: `top` is where it scrolls to, for the
   * text to stay where it was. */
  scrollAt(top: number) {
    const log = this.log;
    if (!log) return;
    log.scrollTop = top;
    // Or the rows would be put back where they were in the transcript, as after a resize.
    this.rememberAnchor();
  }
  latest() {
    this.following = true;
    this.anchor = undefined;
    const end = this.turnList.length;
    // A window that reaches the end stays as it is: widening it would build older turns again,
    // for the scroll that follows to drop them.
    if (end && end !== this.end) {
      this.start = Math.max(0, end - 16);
      this.end = end;
      this.requestUpdate();
    }
    void this.updateComplete.then(() => {
      this.scrollToEnd();
    });
  }
  async jumpTo(id: string) {
    const line = this.folds.standsFor.get(this.placeOf(id));
    if (line) this.setFold(line.keys, true);
    if (this.seek) {
      this.seek = undefined;
      this.requestUpdate();
    }
    await this.updateComplete;
    this.following = false;
    this.anchor = undefined;
    this.showTurn((e) => e.id === id);
    await this.updateComplete;
    const item = [
      ...this.querySelectorAll<HTMLElement>("[data-event-id]"),
    ].find((el) => el.dataset.eventId === this.placeOf(id));
    // A row in a group of steps that's closed: the group opens too.
    const group = item?.closest<HTMLDetailsElement>("details.folded-steps");
    if (group) group.open = true;
    if (item && this.log) {
      this.log.scrollTop +=
        item.getBoundingClientRect().top -
        this.log.getBoundingClientRect().top -
        12;
      this.onScroll();
    }
  }
  protected willUpdate() {
    const key = this.scrollKey;
    if (key !== this.previousKey) {
      this.anchor = undefined;
      this.places = [];
      this.seek = undefined;
      // Opening a conversation again folds what has ended; what was chosen by hand stays.
      const view = this.kept.views.get(key);
      if (view) {
        view.since = undefined;
        view.live.clear();
        view.filled = false;
      }
      this.folds = noFolds;
      this.lastTop = 0;
      this.seenTop = -1;
      const { heights } = this.kept;
      this.heights = heights.get(key) ?? new Map<string, number>();
      heights.set(key, this.heights);
      // Another conversation's window says nothing about this one, though IDs may be the same.
      this.turnList = [];
      this.groupedEvents = undefined;
      this.start = this.end = 0;
      if (this.model.chat.on && !this.filterAnchor) {
        if (this.restoringScroll?.key !== key) {
          this.restoringScroll = {
            key,
            position: this.scrollPositions.get(key) ?? "end",
          };
        }
        this.following = this.restoringScroll.position === "end";
      } else {
        // The page may come later than this: until then nothing counts as the reader's scrolling.
        const position = this.scrollPositions.get(key);
        this.restoringScroll =
          typeof position === "number" ? { key, position } : undefined;
        if (this.restoringScroll) this.following = false;
      }
    } else {
      // A scroll the event hasn't told of yet is taken first: the place kept from before it
      // would put the reader back.
      const log = this.log;
      if (log && this.seenTop >= 0 && log.scrollTop !== this.seenTop)
        this.onScroll();
      if (this.restoreAnchor()) this.rememberAnchor();
      const page = this.model.page;
      if (
        page &&
        this.previousEvents &&
        page.events !== this.previousEvents &&
        this.model.chat.filter !== "chat"
      )
        this.findPlace(page);
    }
    const workingKey = `${this.model.route}:${this.model.entryVersion}:${this.model.online}`;
    const newRow = workingKey !== this.workingKey;
    this.workingKey = workingKey;
    if (this.model.agent?.status !== "working" || newRow) {
      this.workingSince = 0;
    }
    if (this.model.agent?.status === "working" && !this.workingSince)
      this.workingSince = Date.now();
    const goTo = this.endSeek();
    const events =
      this.model.chat.filter === "chat" ? undefined : this.shown?.events;
    const virtual =
      !!events &&
      events.length > 150 &&
      this.model.chat.filter === "all" &&
      !this.model.chat.on;
    const folded = this.folds.hidden.size;
    this.folds = events
      ? this.readFolds(
          events,
          this.model.chat.on && this.model.chat.filter !== "log"
            ? transcriptChats(this.model, events, this.model.chat.conversation)
            : undefined,
        )
      : noFolds;
    if (
      events !== this.groupedEvents ||
      virtual !== this.groupedVirtual ||
      // Heights not measured yet are reckoned by what's drawn.
      (virtual && folded !== this.folds.hidden.size)
    ) {
      this.groupedEvents = events;
      this.groupedVirtual = virtual;
      const oldTurns = this.turnList;
      const first = oldTurns[this.start]?.id;
      const last = oldTurns[this.end - 1]?.id;
      this.turnList = virtual ? turns(events!, this.folds) : [];
      if (!this.turnList.length) this.start = this.end = 0;
      const previous = new Map(oldTurns.map((turn) => [turn.id, turn]));
      for (const turn of this.turnList) {
        const old = previous.get(turn.id);
        if (
          !old ||
          old.events.length !== turn.events.length ||
          old.events.some((event, i) => !sameHeight(event, turn.events[i]!))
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
      const back = this.restoringScroll?.position;
      if (first === undefined && typeof back === "number") {
        // By the reader's row where it's known: folded turns aren't as high as they were.
        const row = this.kept.rows.get(key)?.anchor.id.replace(/^steps:/, "");
        const held = this.turnList.findIndex((turn) =>
          turn.events.some((e) => placeKey(e) === row),
        );
        const at = held >= 0 ? held : indexAt(this.positions, back);
        this.start = Math.max(0, at - 4);
        this.end = Math.min(this.turnList.length, at + 16);
      }
      if (this.following && this.turnList.length) {
        // Following, a window already at the end only grows, as `latest` has it, while it
        // stays small: a long catch-up isn't built whole.
        const atEnd =
          first !== undefined &&
          this.end >= oldTurns.length &&
          this.turnList.length - this.start <= 32 &&
          this.turnList[this.start]?.id === first;
        if (!atEnd) this.start = Math.max(0, this.turnList.length - 16);
        this.end = this.turnList.length;
      }
    }
    if (goTo) {
      // Where the search puts them is no move of theirs: nothing more is read for it.
      this.lastTop = 0;
      this.goTo(goTo);
    }
  }
  protected updated() {
    const chat = this.model.chat.filter === "chat";
    const events = chat ? undefined : this.model.page?.events,
      key = this.scrollKey;
    const changed = events !== this.previousEvents;
    const sent =
      this.model.sends.length + this.model.boxSends.of(this.model.agent).length;
    const pendingChanged = sent > this.previousPending;
    const navigation = key !== this.previousKey;
    this.previousKey = key;
    this.previousEvents = events;
    this.previousPage = chat ? undefined : this.model.page;
    this.previousPending = sent;
    // Sending jumps to the end, so what has ended folds now.
    if (pendingChanged && !navigation && events) {
      const view = this.view;
      view.since = newest(events);
      view.live.clear();
      this.requestUpdate();
    }
    if (this.toTop && this.log) this.log.scrollTop = 0;
    this.toTop = false;
    this.readOn();
    // Newly created hub-events render in their own Lit update. Keep the old
    // snapshot until those children can supply the same event again.
    const children = [...this.querySelectorAll("hub-event")];
    // While one is still to render, the height is asked for once, after it:
    // that is before any scroll event, and lays the page out one time less.
    const waiting =
      !navigation &&
      !this.restoringScroll &&
      children.some((event) => event.isUpdatePending);
    if (!waiting) {
      // Keep following through the parent layout before its scroll event can
      // mistake a spacer/window reflow for the user scrolling away.
      if (this.following) this.scrollToEnd();
      else if (this.restoreAnchor()) this.rememberAnchor();
    }
    const eventsReady = Promise.all(
      children.map((event) => event.updateComplete),
    );
    void eventsReady.then(() => {
      if (this.scrollKey !== key || this.restoringScroll) return;
      if (this.following) this.scrollToEnd();
      else this.restoreAnchor();
      this.rememberAnchor();
    });
    const restoration = this.restoringScroll;
    // A place in a transcript waits for the page, which after a reload comes after this element.
    const ready =
      this.scrollReady &&
      (chat ||
        typeof restoration?.position !== "number" ||
        !!this.model.page ||
        this.model.chatWithoutTranscript);
    if (chat) this.pageForHistoryAnchor();
    void Promise.all(
      [...this.querySelectorAll("hub-chat-message")].map(
        (card) => (card as unknown as LitElement).updateComplete,
      ),
    ).then(async () => {
      if (restoration) await eventsReady;
      if (this.scrollKey !== key) return;
      if (
        restoration &&
        restoration === this.restoringScroll &&
        ready &&
        this.log
      ) {
        // Child cards finish updating before paint. Until then, scroll events
        // from the loading row or content swap cannot save a tab position.
        this.restoringScroll = undefined;
        const log = this.log;
        const position = restoration.position;
        if (position === "end") this.scrollToEnd();
        else if (typeof position === "number") {
          log.scrollTop = position;
          // To the pixel by the rows themselves: heights above them may have been estimates.
          const rows = this.kept.rows.get(key);
          if (rows) ({ anchor: this.anchor, places: this.places } = rows);
          this.restoreAnchor();
        } else {
          const card = [
            ...log.querySelectorAll<HTMLElement>("[data-chat-msg]"),
          ].find((el) => el.dataset.chatMsg === position.msg);
          if (card)
            log.scrollTop +=
              card.getBoundingClientRect().top -
              log.getBoundingClientRect().top -
              position.offset;
          else this.scrollToEnd();
        }
        this.onScroll();
      }
      this.restoreFilterAnchor();
      this.fillOnce();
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
              this.model.chat.filter !== "log" &&
              !this.model.earlierRefusal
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
      if (navigation && this.model.chat.on) return;
      this.frame = requestAnimationFrame(() => {
        if (this.scrollKey !== key || this.restoringScroll || this.filterAnchor)
          return;
        if (navigation && this.log) {
          const saved = this.scrollPositions.get(key);
          if (saved === "end" || (saved === undefined && events?.length))
            this.latest();
          else {
            this.log.scrollTop = saved ?? 0;
            this.onScroll();
          }
        } else if (pendingChanged || (!navigation && this.following && changed))
          this.latest();
      });
    }
  }
  /** Folded turns may not fill the screen: one earlier page is read for that, and no more. */
  private fillOnce() {
    const log = this.log,
      view = this.view,
      page = this.model.page;
    if (
      view.filled ||
      !log?.clientHeight ||
      !page ||
      page.fromStart ||
      !this.model.canReadEarlier
    )
      return;
    view.filled = true;
    // One page and no more: a long turn's steps mustn't be read back to their start unasked.
    if (this.folds.hidden.size && log.scrollHeight <= log.clientHeight + 1)
      this.model.earlier(0);
  }
  private renderHistory() {
    const m = this.model;
    const all = m.chatWithoutTranscript;
    if (!all && this.waitingForHistoryAnchor)
      return html`<div class="col">
        <div class="chat-edge">${this.loadingChat()}</div>
      </div>`;
    const atTail = (row: ChatMessage) =>
      row.dir === "out" && row.delivery.state !== "read";
    const history = all ? m.chat.allHistory : m.chat.history;
    const rows = all ? history.filter((row) => !atTail(row)) : history;
    const unlisted = all
      ? [...history.filter(atTail), ...m.chat.localPending]
      : m.chat.localPending;
    const ready = all ? m.chat.allHistoryReady : m.chat.historyReady;
    const loading = all ? m.chat.loadingAllHistory : m.chat.loadingHistory;
    const more = all ? m.chat.allHistoryMore : m.chat.historyMore;
    let previousConv: string | undefined;
    return html`<div class="col">
      <div class="chat-edge">
        ${
          !ready
            ? this.loadingChat()
            : loading
              ? html`<span class="spinner" aria-hidden="true"></span>Loading
                  earlier messages…`
              : more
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
          const conv = row.conversation;
          const divider = conv && previousConv && conv !== previousConv;
          if (conv) previousConv = conv;
          const slot =
            all || m.agent?.transcript === false
              ? undefined
              : m.chat.contextSlot(row);
          return html`${divider ? html`<div class="chat-conversation-divider">New conversation</div>` : nothing}${chatBlock(row.msg, slot?.event ?? "", m, atTail(row), slot)}`;
        },
      )}
      ${all ? this.renderWorking() : nothing}
      ${
        unlisted.length
          ? html`<div class="chat-pending" data-testid="chat-pending">
              ${repeat(
                unlisted,
                (row) => row.msg,
                (row) => chatBlock(row.msg, "", m, true),
              )}
            </div>`
          : nothing
      }
      ${m.chat.localReceipts.map((row) => chatBlock(row.msg, "", m))}
      ${all ? inputNotice(m, "stop") : nothing}
    </div>`;
  }
  private loadingChat() {
    return html`<span role="status"
      ><span class="spinner" aria-hidden="true"></span>Loading chat…</span
    >`;
  }
  /** "Working", and under it what runs in the background. */
  private renderWorking() {
    const sub = subagentOf(this.model);
    if (sub?.task)
      return html`<div class="working working-row">
        ${subagentWorking(this.model, sub)}
      </div>`;
    return html`${this.renderTurn()}${taskLine(this.model)}${leftLine(this.model)}`;
  }
  private renderTurn() {
    const m = this.model,
      since = m.agent?.turnStartedAt ?? m.agent?.since;
    // A box's or the host's agent gets the time alone: what it does and writes stands right above.
    // The list's row keeps its line, where nothing else says it.
    const line = m.agent?.box
      ? ""
      : ((m.agent && line2Says(m.agent)) ?? "Waiting for output");
    const age =
      m.agent?.box && m.agent.stale
        ? asOf(m.agent)
        : since === undefined
          ? ""
          : html`<hub-age precise .since=${since} .now=${m.now}></hub-age>`;
    // Not of an agent that's ending: the header says it is.
    return m.agent?.status === "working" &&
      m.agent.driver?.state !== "stopping" &&
      !m.agentStops.underWay(m.agent)
      ? html`<div class="working working-row">
          <span class="mark mark--working" aria-hidden="true"></span
          ><span class="working-text"
            >Working${age ? html` · ${age}` : nothing}${line ? ` · ${line}` : nothing}</span
          >${
            // A box agent's Stop takes Send's place (app.ts).
            m.online && !boxHold(m, m.agent) && !isBoxTarget(m.agent.m)
              ? html`<button
                  type="button"
                  class="btn btn-quiet stop"
                  data-testid="stop"
                  data-once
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
      : this.folds.ended
        ? html`<div class="ended-room"></div>`
        : nothing;
  }
  private renderTranscript() {
    const m = this.model,
      agent = m.agent,
      page = this.shown,
      events = page?.events ?? [];
    // As drawn now: the events of a turn that began before what's loaded.
    const begins = page && !page.fromStart ? events.findIndex(starts) : 0;
    this.cut = new Set(
      (begins < 0 ? events : events.slice(0, begins)).map(placeKey),
    );
    const total = this.positions.at(-1) ?? 0;
    const waiting =
      agent &&
      !m.push.pending &&
      !events.length &&
      (!m.key ||
        agent.transcript === false ||
        page?.liveness.state === "pending" ||
        page?.liveness.state === "none");
    // With nothing said, why it didn't start is all there is to show (boxEnd).
    const unstarted = !events.length && agent?.driver?.state === "failed";
    // A message of the user's own stands there before the page does. Neither line that waits
    // for the page is said then: it would move the message as it went.
    const own = !!m.boxSends.of(agent).length;
    const away = m.away(),
      // A machine that isn't connected may be off on purpose: said as what can't be had.
      cannot =
        away &&
        (away[1] === "is unreachable"
          ? html`<span role="status"
              >${
                m.machine === "local"
                  ? "This conversation can't be opened now."
                  : `${away[0]} isn't connected, so this can't be opened now.`
              }</span
            >`
          : awayLine(away));
    if (m.chat.on && !page && !waiting)
      return html`<div class="col">
        <div class="chat-edge">${cannot ?? this.loadingChat()}</div>
      </div>`;
    const chat = m.chat.on && m.chat.filter !== "log";
    const rows = chat ? m.chat.conversation : [];
    const slots = transcriptChats(m, events, rows);
    const pending = chat ? [...slots.pending, ...m.chat.localPending] : [];
    const sub = page && !events.length ? subagentOf(m) : undefined;
    const opening = !page && !waiting && !unstarted && !cannot && !m.refusal;
    // Terminal Stop lives in the working row. Keep it available on a slow connection.
    const loading =
      opening && !own
        ? keyed(
            m.route,
            html`<div class="opening-page">
              <div
                class="chat-edge"
                role="status"
                aria-label="Loading conversation"
              >
                <span class="spinner" aria-hidden="true"></span>
              </div>
              ${agent && !agent.box && !isBoxTarget(agent.m) ? this.renderTurn() : nothing}
            </div>`,
          )
        : nothing;
    return html`<div class="col">
      ${sub ? subagentEmpty(m, sub) : nothing}
      ${page && !page.fromStart ? this.renderEarlier() : nothing}
      ${clearedAbove(m, page)}
      ${unstarted ? nothing : waiting ? (own && agent.transcript !== false ? nothing : html`<p class="skeleton" role="status">${agent.transcript !== false ? "No conversation yet." : agent.box ? `This version of noclip can't show conversations with ${agent.harnessName}. This one is kept, and shows again after an update.` : "Transcript unavailable for this agent. Use Screen to see its output."}</p>`) : !page && (cannot || m.refusal) ? html`<div class="skeleton">${cannot ?? m.refusal}</div>` : loading}
      ${
        this.turnList.length
          ? html`
              ${spacer(this.positions[this.start] ?? 0)}
              ${repeat(
                this.turnList.slice(this.start, this.end),
                (turn) => turn.id,
                (turn) =>
                  html`<div class="virtual-turn" data-turn=${turn.id}>
                    ${blocks(turn.events, m, slots, events, !!page && !page.fromStart, this.folds)}
                  </div>`,
              )}
              ${spacer(Math.max(0, total - (this.positions[this.end] ?? total)))}
            `
          : blocks(
              chatTimeline(events, slots, rows),
              m,
              slots,
              events,
              !!page && !page.fromStart,
              this.folds,
            )
      }
      ${closedQuestions(m)}
      ${repeat(
        m.sends
          .filter((p) => p.request.kind === "text" || p.request.kind === "raw")
          .filter((p) => {
            const { echo } = p;
            if (echo)
              carryOpen(m, `pending:${p.request.rid}`, (e) => e.id === echo);
            return !echoCovered(p, page);
          }),
        // Keyed: a row keeps its own Cancel, so the next one up is a different button.
        (p) => p.request.rid,
        (p) => pendingView(p, m),
      )}
      ${repeat(
        m.boxSends.of(m.agent),
        (row) => row.rid,
        (row) => boxPending(m, row, events),
      )}
      ${m.agent?.answered ? html`<div class="receipt" role="status" aria-live="polite" data-testid="ask-receipt"><span class="ok">✓</span><span>${receiptLead(m.receipt(m.agent.answered))} · ${time(m.agent.answered.at)}</span></div>` : nothing}
      ${opening ? nothing : this.renderWorking()}
      ${page?.liveness.reason === "limited" && m.online && !m.refusal ? html`<p class="skeleton" role="status">Live text is held back until the turn ends.</p>` : nothing}
      ${chat && !m.chat.tailReady && m.online ? this.loadingChat() : nothing}
      ${
        pending.length
          ? html`<div class="chat-pending" data-testid="chat-pending">
              ${repeat(
                pending,
                (row) => row.msg,
                (row) => chatBlock(row.msg, "", m, true),
              )}
            </div>`
          : nothing
      }
      ${m.chat.filter !== "log" ? m.chat.localReceipts.map((row) => chatBlock(row.msg, "", m)) : nothing}
      ${loginNotice(m)} ${boxEnd(m)} ${inputNotice(m, "stop")}
    </div>`;
  }
  protected render() {
    const m = this.model,
      page = this.shown,
      events = page?.events ?? [];
    const chatOnly = m.chat.filter === "chat";
    const loaded = this.scrollReady;
    return html`<div
      data-testid="transcript"
      role="log"
      aria-label="Conversation transcript"
      tabindex="0"
      data-event-count=${chatOnly ? 0 : events.length}
      @scroll=${this.onScroll}
    >
      ${chatOnly || m.chatWithoutTranscript ? this.renderHistory() : this.renderTranscript()}
      <div class="jumps">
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
                ▲ <bdi>${m.agent.label || m.agent.name}</bdi> asked you · Show
              </button>`
            : nothing
        }
        ${loaded && !this.following ? html`<button class="jump-latest" data-testid="jump-latest" @click=${() => this.latest()}>↓ Latest</button>` : nothing}
      </div>
    </div>`;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-transcript": HubTranscript;
  }
}
