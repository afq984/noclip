import { age } from "./age.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { recoveryText } from "../shared/recovery.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { inputNotice } from "./input-notice.ts";
import { guardPresses } from "./press-guard.ts";
import { icon } from "./icons.ts";
import { askBinding } from "./push-entry.ts";
import {
  exactQuestion,
  exactSubject,
  exactText,
  exactTitle,
} from "./exact-ask.ts";
import { time } from "./presentation.ts";
import type {
  Agent,
  Ask,
  AskAnswer,
  AskDetail,
  AskOption,
  AskQuestion,
  BoxQuestion,
  TranscriptEvent,
} from "../shared/protocol.ts";
import {
  asksByQuestions,
  boxAsk,
  openAgain,
  outcomeWords,
} from "./box-answer.ts";
import { readOnlyBody, readOnlyNote } from "./box-question.ts";
import { boxHold } from "./boxes.ts";
import { takesStop } from "./composer-line.ts";
import { answerKey, identity, type HubStore } from "./model.ts";

/** Whether the conversation has the question's or the plan's row with what was answered: that of
 * the last call that asks it, once it has a result. A question's words may be cut short on the
 * card. */
function answerShown(events: TranscriptEvent[], asked: BoxQuestion) {
  const words = asked.parts[0]?.question ?? "";
  const call = events.findLast(
    (e) =>
      e.kind === "call" &&
      (asked.kind === "plan"
        ? e.tool === "proposal"
        : e.tool === "question" &&
          (asked.clipped
            ? !!e.questions?.[0]?.question.startsWith(words)
            : e.questions?.[0]?.question === words)),
  );
  return (
    call?.kind === "call" &&
    events.some(
      (e) =>
        e.kind === "result" &&
        e.callId === call.callId &&
        e.status !== "running",
    )
  );
}

/** How long a prompt has waited; a time of 0 isn't known, and says nothing. */
const waited = (since: number, now: number) =>
  since ? html`waiting ${age(since, now)}` : nothing;

const modifiedEnter = (e: KeyboardEvent) =>
  e.key === "Enter" && (e.shiftKey || e.ctrlKey || e.altKey || e.metaKey);

@customElement("hub-ask")
export class HubAsk extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ type: Boolean }) accessor composerFocused = false;
  @state() accessor collapsed = false;
  @state() accessor promptChanged = false;
  private collapseStates = new Map<string, boolean>();
  constructor() {
    super();
    guardPresses(this, () =>
      JSON.stringify([
        this.dialog,
        this.inputSha,
        this.selected,
        this.text,
        this.reason,
        this.choices,
      ]),
    );
  }
  collapse() {
    if (this.dialog) {
      this.collapsed = true;
      this.collapseStates.set(this.dialog, true);
    }
  }
  private toggle() {
    this.collapsed = !this.collapsed;
    this.collapseStates.set(this.dialog, this.collapsed);
    if (!this.collapsed) this.makeInert();
  }
  @state() accessor text = "";
  @state() accessor reason = "";
  @state() accessor choices: {
    picks: number[];
    typing: boolean;
    text: string;
    active?: number | undefined;
  }[] = [];
  @state() accessor expanded = false;
  @state() accessor overflow = false;
  @state() accessor detail: AskDetail | undefined;
  @state() accessor loading = false;
  @state() accessor releasing = false;
  @state() accessor askError = "";
  private requestFor = "";
  private inputSha: string | undefined;
  private resize?: ResizeObserver;
  private clips: Element[] = [];
  /** The card is too short to pin its head over an option: the head scrolls with the body. The
   * actions never leave the card's bottom edge, so no choice moves Send. */
  @state() private accessor tight = false;
  private fit?: ResizeObserver;
  private card: HTMLElement | null = null;
  @state() accessor selected = "";
  /** Why a typed answer's Enter sent nothing, in that field's `.why` line, until the next choice
   * or edit. `question` is the one it belongs to (-1: the single-choice card). */
  @state() accessor prompt: { question: number; text: string } | undefined;
  /** Enter on an option that is already chosen no longer sends: say what does, until the next
   * choice, edit or send. */
  @state() accessor hint = false;
  @state() accessor inertUntil = 0;
  private feedbackRID = "";
  /** The row last chosen: the pinned head and actions must not cover it. */
  private chosenRow: (() => Element | null | undefined) | undefined;
  /** The keys down since a press on the card, with where each press began. */
  private held = new Map<
    string,
    { target: EventTarget | null; dialog: string }
  >();
  private entryVersion = -1;
  private awaitingSuccessor = false;
  private wizardStep = false;
  private deliveredRID = "";
  private pendingChange = "";
  private ready = false;
  private route = "";
  private dialog = "";
  private hash = "";
  /** The draft key of the prompt on the card. */
  private kept = "";
  private inertTimer: ReturnType<typeof setTimeout> | undefined;
  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    // Capture: the guard runs before the fields' own handlers and the browser's defaults.
    this.addEventListener("keydown", this.guardKeydown, true);
    this.addEventListener("keyup", this.guardKeyup, true);
    this.addEventListener("focusout", this.forgetHeld);
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.removeEventListener("keydown", this.guardKeydown, true);
    this.removeEventListener("keyup", this.guardKeyup, true);
    this.removeEventListener("focusout", this.forgetHeld);
    this.held.clear();
    clearTimeout(this.inertTimer);
    this.resize?.disconnect();
    this.fit?.disconnect();
    this.card = null;
    this.clips = [];
  }
  /** The question on the card: a terminal's, a tapped notification's, or a box agent's. */
  private current(): Ask | undefined {
    const m = this.model;
    if (asksByQuestions(m.agent)) {
      // One that is only read too (a plan): the card's state is kept by the question's id.
      const q = this.model.boxAnswers.current(this.model.agent);
      return q && boxAsk(q);
    }
    return m.push.pending && m.push.value?.route === m.route
      ? m.push.value.ask
      : m.agent?.ask;
  }
  protected willUpdate() {
    const ask = this.current();
    this.fillFromEndedRun();
    const navigating =
      this.route !== this.model.route ||
      this.entryVersion !== this.model.entryVersion;
    this.entryVersion = this.model.entryVersion;
    if (!ask && this.dialog && this.wizardStep) this.awaitingSuccessor = true;
    if (navigating) {
      this.collapseStates.clear();
      this.awaitingSuccessor = false;
      this.collapsed = false;
      this.promptChanged = false;
    } else if (ask && ask.id !== this.dialog) {
      this.collapsed =
        this.collapseStates.get(ask.id) ??
        (this.dialog || (this.awaitingSuccessor && !!ask.multi)
          ? this.collapsed
          : !!this.model.draft ||
            (this.composerFocused && matchMedia("(pointer: coarse)").matches));
      this.collapseStates.set(ask.id, this.collapsed);
      this.awaitingSuccessor = false;
    }
    const delivered = this.model.sends.findLast(
      (p) =>
        p.request.kind === "ask" &&
        p.result?.state === "done" &&
        p.result.outcome === "delivered",
    );
    if (delivered && delivered.request.rid !== this.deliveredRID) {
      this.text = "";
      this.deliveredRID = delivered.request.rid;
    }
    if (navigating || !ask) {
      this.inertUntil = 0;
      clearTimeout(this.inertTimer);
      this.pendingChange = "";
      if (!ask) this.promptChanged = false;
    }
    if (this.pendingChange) {
      const pending = this.model.sends.find(
        (p) => p.request.rid === this.pendingChange,
      );
      if (pending?.result?.state === "done") {
        if (pending.result.outcome !== "delivered") this.changed();
        this.pendingChange = "";
      }
    }
    if (
      navigating ||
      ask?.id !== this.dialog ||
      ask?.inputSha !== this.inputSha
    ) {
      this.detail = undefined;
      this.loading = false;
      this.releasing = false;
      this.askError = "";
      this.requestFor = "";
      this.expanded = false;
      this.overflow = false;
      this.reason = "";
      this.choices = [];
      this.inputSha = ask?.inputSha;
      if (ask?.state === "fallback" && !navigating) this.changed();
    }
    const binding = askBinding(ask);
    if (
      navigating ||
      ask?.id !== this.dialog ||
      (binding ?? "") !== this.hash
    ) {
      // A box agent's next question is a new card, not a changed one: it takes no tap at first.
      if (!navigating && ask && asksByQuestions(this.model.agent)) {
        if (ask.id !== this.dialog) this.makeInert();
      } else if (
        !navigating &&
        this.ready &&
        this.model.ready &&
        ask &&
        this.dialog
      ) {
        const own = this.model.sends.findLast(
          (p) =>
            p.request.kind === "ask" && p.request.aim.dialog === this.dialog,
        );
        if (
          own?.result?.state === "done" &&
          own.result.outcome === "delivered"
        ) {
          this.inertUntil = 0;
          clearTimeout(this.inertTimer);
        } else if (own?.state === "sending")
          this.pendingChange = own.request.rid;
        else this.changed();
      }
      if (navigating || ask?.id !== this.dialog) this.text = "";
      this.route = this.model.route;
      this.dialog = ask?.id ?? "";
      this.hash = binding ?? "";
      this.selected = "";
      this.prompt = undefined;
      this.hint = false;
      this.chosenRow = undefined;
    }
    const feedback = this.model.sends.find(
      (p) => p.request.rid === this.feedbackRID,
    );
    if (feedback?.result?.state === "done") {
      if (feedback.result.outcome === "delivered")
        this.dispatchEvent(
          new CustomEvent("answer-feedback", { bubbles: true }),
        );
      this.feedbackRID = "";
    }
    if (ask) this.wizardStep = !!ask.multi && ask.multi[0] < ask.multi[1];
    this.ready = this.model.ready;
    this.restore(ask, navigating);
  }
  /** Puts back what was written for the prompt now on the card: after a reload, or on coming
   * back to it. The option chosen returns only if the prompt still reads as it did. */
  private restore(ask: Ask | undefined, navigating: boolean) {
    // A card taken off the page goes on updating, with nothing written on it: it must keep nothing.
    const agent = this.isConnected ? this.model.agent : undefined;
    const key = ask && agent ? answerKey(agent, ask.id, ask.inputSha) : "";
    if (!navigating && key === this.kept) return;
    this.kept = key;
    const saved = this.model.drafts[key];
    if (!saved) return;
    const answer = JSON.parse(saved);
    if (answer.hash === this.hash) this.selected = answer.selected;
    this.text = answer.text;
    this.reason = answer.reason;
    this.choices = answer.choices;
  }
  private keep() {
    const { model, kept, hash, selected, text, reason, choices } = this;
    if (!kept) return;
    const a = model.agent;
    const written =
      selected || text || reason || choices.length
        ? {
            hash,
            selected,
            text,
            reason,
            choices,
            // For a box's: what would go into the field if its run ended first.
            ...(asksByQuestions(a)
              ? { run: a.driver?.run, said: this.said() }
              : {}),
          }
        : undefined;
    // Outside this update, which watches the drafts that the write changes.
    queueMicrotask(() => model.keepAnswer(kept, written));
  }
  /** What's picked and typed, each with its question: "Which color? Blue". */
  private said() {
    const ask = this.current();
    if (!ask) return "";
    const questions = this.questions(ask);
    return this.answers(ask)
      .map((answer) => {
        const q = questions[answer.q]!;
        const chose = answer.picks.map((pick) => q.options[pick]?.label ?? "");
        return `${q.question} ${[...chose, answer.text].filter(Boolean).join(", ")}`;
      })
      .join("\n");
  }
  /** Once a run has ended, what was picked or typed for its question goes into the field, when
   * that's empty: until then it's kept. It's never sent by itself. */
  private fillFromEndedRun() {
    const m = this.model,
      a = m.agent;
    if (!asksByQuestions(a)) return;
    const state = a.driver?.state;
    const ended = state === "stopped" || state === "failed";
    if (!ended && state !== "live") return;
    for (const [key, value] of Object.entries(m.drafts)) {
      if (!key.startsWith(`ask:${identity(a)}/`)) continue;
      const { run, said } = JSON.parse(value) as {
        run?: string;
        said?: string;
      };
      if (!run || (!ended && run === a.driver!.run)) continue;
      // Outside this update, which watches the drafts that the writes change.
      queueMicrotask(() => {
        if (said) {
          if (m.draft) return;
          m.setDraft(said);
        }
        m.keepAnswer(key);
      });
    }
  }
  protected updated() {
    this.keep();
    this.resize ??= new ResizeObserver(() => this.measure());
    const clips = [...this.querySelectorAll(".xs .clip")];
    if (
      clips.length !== this.clips.length ||
      clips.some((node, i) => node !== this.clips[i])
    ) {
      this.resize.disconnect();
      this.clips = clips;
      for (const node of clips) this.resize.observe(node);
    }
    this.measure();
    const card = this.querySelector<HTMLElement>(".ask");
    if (card !== this.card) {
      this.fit?.disconnect();
      this.card?.removeEventListener("scroll", this.fadeEdges);
      this.card?.removeEventListener("compositionend", this.composed);
      this.card = card;
      if (card) {
        card.addEventListener("scroll", this.fadeEdges, { passive: true });
        card.addEventListener("compositionend", this.composed);
        this.fit ??= new ResizeObserver(() => this.fitCard());
        this.fit.observe(card);
      }
    }
    this.fitCard();
    const q = this.model.boxAnswers.current(this.model.agent);
    const ask = asksByQuestions(this.model.agent)
      ? q && boxAsk(q)
      : this.model.agent?.ask;
    if (
      !this.collapsed &&
      this.model.online &&
      ask?.tool?.kind === "question" &&
      ask.more &&
      this.requestFor !== ask.id
    ) {
      void this.fetch(ask);
    }
  }
  /** The part of the card that shows what scrolls: under the head while that is pinned, and over
   * the actions. */
  private room(card: HTMLElement) {
    const view = card.getBoundingClientRect();
    const head = card.querySelector(".ask-head")?.getBoundingClientRect();
    const actions = card.querySelector(".ask-actions")?.getBoundingClientRect();
    return {
      top:
        card.dataset.tight === "true" ? view.top : (head?.bottom ?? view.top),
      bottom: Math.min(view.bottom, actions?.top || view.bottom),
    };
  }
  /** Marks the edges of the card that have more behind them, as T3 Code's scroll fade does
   * (its ScrollArea `scrollFade`): the style fades a band at each marked edge. The fade gives way
   * to the chosen row, which would otherwise have to move out of it; `data-more`, which draws the
   * chevron over the actions, does not. */
  private fadeEdges = () => {
    const card = this.card;
    if (!card) return;
    const more = card.scrollHeight - card.clientHeight;
    const row = this.chosenRow?.()?.getBoundingClientRect();
    const { top, bottom } = this.room(card);
    const band = 24;
    card.dataset.fadeTop = String(
      more > 1 &&
        card.scrollTop > 1 &&
        !(row && row.top < top + band && row.bottom > top),
    );
    // The last 12 px are no more than the card's padding.
    const below = more > 1 && card.scrollTop < more - 12;
    card.dataset.more = String(below);
    card.dataset.fadeBottom = String(
      below && !(row && row.bottom > bottom - band && row.top < bottom),
    );
  };
  private fitCard() {
    const card = this.card;
    if (!card) return;
    this.fadeEdges();
    const head =
      card.querySelector<HTMLElement>(".ask-head")?.offsetHeight ?? 0;
    const actions =
      card.querySelector<HTMLElement>(".ask-actions")?.offsetHeight ?? 0;
    // What the browser scrolls into view, for focus say, stops above the pinned actions.
    card.style.scrollPaddingBottom = `${actions}px`;
    // Too short to pin the head over an option, or over the whole chosen row: the head scrolls.
    const row = this.chosenRow?.()?.getBoundingClientRect().height ?? 0;
    const tight =
      !this.collapsed && card.clientHeight < head + actions + Math.max(44, row);
    if (tight !== this.tight) this.tight = tight;
  }
  /** Scrolls the card just enough that the chosen row, its label, warning and reason field
   * included, is between the head and the actions: an answer is not sent unseen
   * (docs/decisions.md, Select, then Send). Called after a choice, and when the hint or the reason
   * field appears. */
  private reveal(row: () => Element | null | undefined) {
    this.chosenRow = row;
    // After the redraw, and after any focus() the same press makes, which scrolls too.
    void this.updateComplete.then(() =>
      requestAnimationFrame(() => void this.showChosen()),
    );
  }
  private async showChosen() {
    this.fitCard();
    await this.updateComplete;
    const card = this.card,
      row = this.chosenRow?.();
    if (!card || !row || this.collapsed) return;
    // The card only: scrolling the dock would move Send. And the least that shows the whole row,
    // so that nothing moves under a finger without need; a row taller than the room shows from its
    // top, where its label is.
    const { top, bottom } = this.room(card);
    const box = row.getBoundingClientRect();
    if (box.top < top) card.scrollTop -= top - box.top;
    else if (box.bottom > Math.min(bottom, window.innerHeight))
      card.scrollTop += Math.min(
        box.bottom - Math.min(bottom, window.innerHeight),
        box.top - top,
      );
    this.fadeEdges();
  }
  private rowOf(option: string) {
    return this.querySelector(`[data-option="${option}"]`)?.closest(".opt");
  }
  private measure() {
    if (!this.collapsed && !this.expanded) {
      this.overflow = this.clips.some(
        (node) =>
          node.clientHeight > 0 && node.scrollHeight > node.clientHeight,
      );
    }
  }
  private async fetch(ask: Ask) {
    this.requestFor = ask.id;
    this.loading = true;
    const model = this.model;
    const at = asksByQuestions(model.agent) ? model.agent!.box : undefined;
    const result = await model.askRequest({
      t: "ask.fetch",
      id: model.id(),
      ...(at ? { box: at.box, agent: at.agent } : {}),
      dialog: ask.id,
    });
    if (this.requestFor !== ask.id) return false;
    this.loading = false;
    if (
      result?.t === "ask.detail" &&
      result.dialog === ask.id &&
      result.inputSha === ask.inputSha
    ) {
      this.detail = result;
      return true;
    }
    this.askError = !at
      ? "Couldn’t load the full prompt. Check Screen."
      : this.model.boxAnswers.current(model.agent)?.kind === "plan"
        ? "Couldn’t load the whole plan."
        : "Couldn’t load the whole question.";
    return false;
  }
  private async showAll(ask: Ask) {
    if (this.expanded) {
      this.expanded = false;
      return;
    }
    if (ask.more && !this.detail && !(await this.fetch(ask))) return;
    if (this.dialog === ask.id) this.expanded = true;
  }
  private async release(ask: Ask) {
    this.releasing = true;
    const m = this.model;
    const reply = await m.askRequest({
      t: "ask.release",
      id: m.id(),
      dialog: ask.id,
    });
    if (this.dialog !== ask.id) return;
    this.releasing = false;
    if (reply?.t !== "ok") this.askError = "Couldn’t release the prompt.";
  }
  private questions(ask: Ask) {
    return this.detail?.questions ?? ask.questions ?? [];
  }
  private answers(ask: Ask): AskAnswer[] {
    const supportsText = this.supportsText(ask);
    return this.questions(ask).flatMap((_, q) => {
      const choice = this.choices[q];
      const typing = supportsText && choice?.typing;
      const text = typing ? choice.text.trim() : "";
      const picks = choice?.picks ?? [];
      if ((!picks.length && !text) || (typing && !text)) return [];
      return [{ q, picks, ...(text ? { text } : {}) }];
    });
  }
  private selectQuestion(
    question: AskQuestion,
    q: number,
    pick: number | "text",
    text?: string,
  ) {
    const current = this.choices[q] ?? { picks: [], typing: false, text: "" };
    const next = { ...current };
    if (pick === "text") {
      next.typing =
        text !== undefined || !question.multiSelect || !current.typing;
      if (text !== undefined) next.text = text;
      if (!question.multiSelect) {
        next.picks = [];
        next.active = undefined;
      }
    } else if (question.multiSelect && current.picks.includes(pick)) {
      next.picks = current.picks.filter((value) => value !== pick);
      next.active = next.picks.at(-1);
    } else {
      next.picks = question.multiSelect ? [...current.picks, pick] : [pick];
      next.active = pick;
      if (!question.multiSelect) next.typing = false;
    }
    const choices = this.choices.slice();
    choices[q] = next;
    this.choices = choices;
    this.prompt = undefined;
    this.hint = false;
    this.reveal(() => {
      const block = this.querySelectorAll(".qblock")[q];
      return pick === "text"
        ? block?.querySelector(".opt--text")
        : block?.querySelectorAll(".options > label.opt")[pick];
    });
  }
  private questionBlocks(ask: Ask, locked: boolean) {
    return this.questions(ask).map((q, index) => {
      const id = `question-${ask.id}-${index}`;
      const choice = this.choices[index];
      const preview = q.options[choice?.active ?? 0];
      const hasPreview = q.options.some((option) => !!option.preview);
      return html`<div class="qblock">
        <p class="ask-q" id=${id}>
          ${q.header ? html`<span class="qchip">${q.header}</span>` : nothing}${q.question}
          ${q.multiSelect ? html`<span class="qhint">Choose any</span>` : nothing}
        </p>
        <div class=${hasPreview ? "qgrid qgrid--preview" : "qgrid"}>
          <div
            class="options"
            role=${q.multiSelect ? "group" : "radiogroup"}
            aria-labelledby=${id}
          >
            ${q.options.map(
              (option, pick) =>
                html`<label class="opt">
                  <input
                    type=${q.multiSelect ? "checkbox" : "radio"}
                    name=${id}
                    .checked=${!!choice?.picks.includes(pick)}
                    ?disabled=${locked}
                    data-testid="ask-option"
                    @change=${() => this.selectQuestion(q, index, pick)}
                  />
                  <span></span><span class="label">${option.label}</span
                  ><span></span>
                  ${option.description ? html`<span class="desc">${option.description}</span>` : nothing}
                </label>`,
            )}
            ${
              this.supportsText(ask)
                ? html`<div class="opt opt--text">
                    <label class="opt-pick">
                      <input
                        type=${q.multiSelect ? "checkbox" : "radio"}
                        name=${id}
                        .checked=${!!choice?.typing}
                        ?disabled=${locked}
                        data-testid="ask-option"
                        @change=${() => this.selectQuestion(q, index, "text")}
                      />
                      <span class="sr-only">Type an answer…</span>
                    </label>
                    <textarea
                      class="answer"
                      data-testid="ask-text"
                      rows="1"
                      enterkeyhint="send"
                      placeholder="Type an answer…"
                      aria-label="Type an answer"
                      .value=${choice?.text ?? ""}
                      ?disabled=${locked}
                      @input=${(e: InputEvent) =>
                        this.selectQuestion(
                          q,
                          index,
                          "text",
                          this.fieldText(
                            e.target as HTMLTextAreaElement,
                            e.isComposing,
                          ),
                        )}
                      @keydown=${(e: KeyboardEvent) => {
                        const row = (e.target as HTMLElement).closest(
                          ".opt--text",
                        );
                        this.fieldKeys(e, ask, {
                          question: index,
                          checked: !!choice?.typing,
                          text: choice?.text ?? "",
                          radio: () => row?.querySelector("input"),
                        });
                      }}
                    ></textarea>
                    ${this.prompt?.question === index ? html`<p class="why" role="status">${this.prompt.text}</p>` : nothing}
                  </div>`
                : nothing
            }
          </div>
          ${
            hasPreview && preview?.preview
              ? html`<div
                  class="preview"
                  data-testid="ask-preview"
                  aria-live="polite"
                >
                  <div class="preview-head">
                    Preview · <b>${preview.label}</b>
                  </div>
                  <pre>${preview.preview}</pre>
                </div>`
              : nothing
          }
        </div>
      </div>`;
    });
  }
  private focusOption(n: string) {
    this.querySelector<HTMLElement>(`[data-option="${n}"]`)?.focus();
  }
  /** Says what sends, when Enter found an option already chosen and Send is ready. */
  private pointToSend(row: () => Element | null | undefined) {
    const send = this.querySelector<HTMLButtonElement>(
      '[data-testid="ask-send"]',
    );
    if (!send || send.disabled) return;
    this.hint = true;
    this.reveal(row);
  }
  private say(text: string, question: number) {
    this.prompt = { question, text };
  }
  /** The keys of a typed answer's field, on every card: the rule is the same for each question. */
  private fieldKeys(
    e: KeyboardEvent,
    ask: Ask,
    field: {
      question: number;
      checked: boolean;
      text: string;
      radio: () => HTMLElement | null | undefined;
    },
  ) {
    // While composing, the keys belong to the input method.
    if (e.isComposing) return;
    if (e.key === "Enter") {
      // Never a line break. A modified Enter does nothing at all; plain Enter sends only the
      // checked answer.
      e.preventDefault();
      if (modifiedEnter(e)) return;
      if (!field.checked) this.say("Select this answer first", field.question);
      else if (!field.text.trim()) this.say("Enter an answer", field.question);
      else this.submit(ask);
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      field.radio()?.focus();
    }
  }
  /** A line break left in an answer by an input method is normalised once it has committed, by
   * the same `input` handling as any edit. Without one there is nothing to do: a composition that
   * ends changes no choice. */
  private composed = (e: Event) => {
    const field = e.target as HTMLTextAreaElement;
    if (field.matches("textarea.answer") && /[\r\n]/.test(field.value))
      field.dispatchEvent(new InputEvent("input", { bubbles: true }));
  };
  /** A typed answer is one line: breaks pasted or dropped into it become spaces, with the caret
   * kept where it was. While an input method is composing, the text is its to edit; the breaks
   * go when it commits (`compositionend`). */
  private fieldText(field: HTMLTextAreaElement, composing = false) {
    const raw = field.value;
    const flat = (text: string) => text.replace(/[\r\n]+/g, " ");
    if (!composing && flat(raw) !== raw) {
      const start = flat(raw.slice(0, field.selectionStart)).length,
        end = flat(raw.slice(0, field.selectionEnd)).length;
      field.value = flat(raw);
      field.setSelectionRange(start, end);
    }
    field.style.height = "auto";
    field.style.height = `${Math.min(field.scrollHeight + 2, 116)}px`;
    return field.value;
  }
  private sendOnEnter(e: KeyboardEvent, ask: Ask) {
    if (e.key === "Escape" && !e.isComposing) {
      e.preventDefault();
      e.stopPropagation();
      (e.target as HTMLElement)
        .closest(".opt")
        ?.querySelector<HTMLElement>("[data-option]")
        ?.focus();
      return;
    }
    if (e.key === "Enter" && !e.isComposing && !modifiedEnter(e)) {
      e.preventDefault();
      this.submit(ask);
    }
  }
  private changed() {
    this.promptChanged = true;
    this.makeInert();
  }
  private makeInert() {
    this.inertUntil = Date.now() + 600;
    clearTimeout(this.inertTimer);
    this.inertTimer = setTimeout(() => {
      this.inertUntil = 0;
    }, 600);
  }
  private supportsText(ask: Ask) {
    const a = this.model.agent;
    return (
      !!(asksByQuestions(a) || a?.capabilities?.typedAnswers) &&
      ask.kind === "question" &&
      ask.parsed
    );
  }
  private choose(ask: Ask, option: AskOption) {
    if (
      ask.state === "unknown" ||
      ask.state === "sending" ||
      this.model.push.checking ||
      this.model.askLocked ||
      (option.needsText && (!this.supportsText(ask) || option.clipped)) ||
      Date.now() < this.inertUntil
    )
      return;
    // A row with a reason is redrawn when chosen or left: focus stays on the chosen option.
    const focused = document.activeElement?.matches(
      `[data-option="${option.n}"]`,
    );
    this.selected = option.n;
    this.prompt = undefined;
    this.hint = false;
    this.reveal(() => this.rowOf(option.n));
    if (focused)
      void this.updateComplete.then(() => {
        if (!this.contains(document.activeElement)) this.focusOption(option.n);
      });
    this.promptChanged = false;
  }
  private submit(ask: Ask) {
    this.hint = false;
    if (ask.state === "unknown" || ask.state === "sending" || this.releasing)
      return;
    if (ask.tool?.kind === "question") {
      const questions = this.questions(ask);
      const answers = this.answers(ask);
      const box = this.model.boxAnswers.current(this.model.agent);
      // Not before every question is here.
      if (box?.moreParts && !this.detail) return;
      if (
        questions.length &&
        answers.length === questions.length &&
        !this.model.askLocked &&
        !this.model.push.checking &&
        Date.now() >= this.inertUntil
      ) {
        // The receipt names the options picked. Typed text stays out of it.
        const chose = answers.flatMap((answer) =>
          answer.picks.map(
            (pick) => questions[answer.q]?.options[pick]?.label ?? "",
          ),
        );
        if (box)
          this.model.boxAnswers.press(
            this.model,
            this.model.agent!,
            box,
            { answers },
            chose,
          );
        else void this.model.answerQuestions(ask, answers, chose);
      }
      return;
    }
    const option = ask.options.find((o) => o.n === this.selected);
    if (
      !option ||
      (option.needsText &&
        (!this.supportsText(ask) ||
          !this.text.trim() ||
          new TextEncoder().encode(this.text).length > 16384)) ||
      this.model.askLocked ||
      this.model.push.checking ||
      Date.now() < this.inertUntil
    )
      return;
    if (ask.source === "hook") {
      const reason = option.reason ? this.reason.trim() : "";
      if (new TextEncoder().encode(reason).length <= 16384) {
        void this.model.answerExact(
          ask,
          { option: option.n, ...(reason ? { reason } : {}) },
          option.label,
        );
      }
      return;
    }
    void this.model
      .answer(
        ask,
        option.n,
        option.needsText ? this.text.trim() : option.label,
        option.needsText ? this.text.trim() : undefined,
      )
      ?.then((p) => {
        if (option.role === "deny_feedback")
          this.feedbackRID = p?.request.rid ?? "";
        this.requestUpdate();
      });
  }
  /** A key answers only by the press that made it, on the control it began on (council session
   * 029): no held key both chooses and sends. A repeating Enter does nothing. A repeating space,
   * digit or letter only types, and only in the text field where the press began. */
  private guardKeydown = (event: KeyboardEvent) => {
    if (event.isComposing) return;
    if (!event.repeat) {
      this.held.set(event.code, { target: event.target, dialog: this.dialog });
      return;
    }
    // A repeating Escape does nothing: one press, one step.
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    // Backspace and Delete write in a field as a letter does, and editing one chooses its answer.
    const writes =
      event.key.length === 1 ||
      event.key === "Backspace" ||
      event.key === "Delete";
    const types =
      writes &&
      this.began(event) &&
      (event.target as Element).matches("textarea");
    if (event.key === "Enter" || (writes && !types)) {
      event.preventDefault();
      event.stopPropagation();
    }
  };
  /** Space activates a button, radio or box when released: only the one its press began on, in
   * the same card. */
  private guardKeyup = (event: KeyboardEvent) => {
    // A composing key's release is the input method's: let it through, and only forget the press.
    if (!event.isComposing && event.key === " " && !this.began(event)) {
      event.preventDefault();
      event.stopPropagation();
    }
    this.held.delete(event.code);
  };
  private began(event: KeyboardEvent) {
    const press = this.held.get(event.code);
    return (
      !!press && press.target === event.target && press.dialog === this.dialog
    );
  }
  /** A press that leaves the card is over for it, wherever it is released. */
  private forgetHeld = (event: FocusEvent) => {
    if (!this.contains(event.relatedTarget as Node | null)) this.held.clear();
  };
  private keydown(event: KeyboardEvent, ask: Ask) {
    // A modified Enter never chooses and never sends, on any control of the card: cancelling it
    // also stops a button's own click. The deny reason keeps Shift+Enter for a new line.
    if (modifiedEnter(event) && !event.isComposing) {
      if (!(event.target as HTMLElement).matches("textarea.reason"))
        event.preventDefault();
      return;
    }
    if (event.ctrlKey || event.altKey || event.metaKey || event.isComposing)
      return;
    // Enter on an option only chooses or toggles it, as Space does: it never sends.
    const box = (event.target as HTMLElement).closest<HTMLInputElement>(
      'input[type="radio"], input[type="checkbox"]',
    );
    if (event.key === "Enter" && box) {
      event.preventDefault();
      if (box.type === "radio" && box.checked)
        this.pointToSend(() => box.closest(".opt"));
      else box.click();
      return;
    }
    // Escape collapses the card from any option or button. A text field handles its own: the
    // first press goes to the field's option.
    if (
      event.key === "Escape" &&
      !(event.target as HTMLElement).matches("textarea")
    ) {
      event.preventDefault();
      this.collapse();
      void this.updateComplete.then(() =>
        this.querySelector<HTMLButtonElement>(".ask-head")?.focus(),
      );
      return;
    }
    if (
      (event.target as HTMLElement).closest(
        "input, textarea, [contenteditable]",
      )
    )
      return;
    if (this.collapsed) return;
    const radios = ask.options;
    if (!radios.length) return;
    // Left and Right choose as Up and Down do, on every pick-one group.
    const arrow =
      event.key === "ArrowDown" || event.key === "ArrowRight"
        ? 1
        : event.key === "ArrowUp" || event.key === "ArrowLeft"
          ? -1
          : 0;
    const radio = (event.target as HTMLElement).closest<HTMLElement>(
      '[role="radio"]',
    );
    if (arrow && !radio) return;
    // Arrows skip an option that cannot be chosen.
    const usable = radios.filter(
      (o) => !(o.needsText && (!this.supportsText(ask) || o.clipped)),
    );
    // A number or letter counts only where the row prints its keycap: not on an exact card.
    const option = arrow
      ? usable[
          (usable.findIndex((o) => o.n === radio?.dataset.option) +
            arrow +
            usable.length) %
            usable.length
        ]
      : ask.source === "hook"
        ? undefined
        : radios.find((o) => (o.key || o.n) === event.key);
    if (option) {
      event.preventDefault();
      this.choose(ask, option);
      if (this.selected === option.n)
        void this.updateComplete.then(() => {
          if (option.needsText && !arrow)
            this.querySelector<HTMLElement>("[data-testid=ask-text]")?.focus();
          else this.focusOption(option.n);
        });
    } else if (
      event.key === "Enter" &&
      (event.target as HTMLElement).closest(
        '[role="radio"], [data-testid="ask-send"]',
      )
    ) {
      event.preventDefault();
      const focused = (event.target as HTMLElement).closest<HTMLElement>(
        '[role="radio"]',
      );
      // Enter on an option only chooses it; on Send it activates Send.
      if (focused) {
        if (focused.dataset.option === this.selected)
          this.pointToSend(() => this.rowOf(this.selected));
        else {
          const row = ask.options.find((o) => o.n === focused.dataset.option);
          if (row) this.choose(ask, row);
        }
      } else this.submit(ask);
    }
  }
  /** A plan, or anything else that waits and can't be answered here: the card, to read. A plan
   * can be approved on it; what to change is written in the field. */
  private renderReadOnly(a: Agent, q: BoxQuestion) {
    const m = this.model;
    const plan = q.kind === "plan";
    const ask = boxAsk(q);
    const parts = this.detail?.questions ?? ask.questions!;
    // Once all of it is here, nothing is said of what the list left out.
    const whole = !!this.detail && !this.detail.truncated;
    const { clipped, moreParts, ...uncut } = q;
    // Folded, the bar names it by its first line, a plan's without the heading's marks.
    const title = parts[0]?.question
      .trim()
      .split("\n")[0]!
      .replace(/^#+\s*/, "");
    const kind = plan ? "Plan" : "Question";
    return html`<section
      class="ask ask-card ask-read"
      data-testid="ask-card"
      data-dialog=${q.id}
      data-collapsed=${this.collapsed}
      data-tight=${this.tight}
      role="group"
      aria-label=${kind}
      @keydown=${(e: KeyboardEvent) => this.keydown(e, ask)}
    >
      <button
        type="button"
        class="ask-head"
        data-testid="ask-toggle"
        aria-expanded=${!this.collapsed}
        aria-controls=${`ask-body-${q.id}`}
        title=${this.collapsed ? "Show the prompt" : "Hide the prompt; it keeps waiting"}
        @click=${() => this.toggle()}
      >
        <span class="mark mark--blocked" aria-hidden="true"></span
        ><span class="kind">${kind}</span>
        ${
          this.collapsed
            ? html`<span class="title">${title}</span
                ><span class="bar-status">${age(q.since, m.now)}</span>`
            : html`<span class="wait">${waited(q.since, m.now)}</span>`
        }
        ${icon(this.collapsed ? "chev-up" : "chev-down")}
      </button>
      <div class="ask-body" id=${`ask-body-${q.id}`} ?hidden=${this.collapsed}>
        ${readOnlyBody(plan, parts, whole ? uncut : q, !!this.detail?.truncated)}
        ${
          this.askError
            ? html`<p class="ask-note ask-note--muted" role="status">
                ${this.askError}
                <button
                  type="button"
                  class="btn btn-quiet"
                  ?disabled=${!m.online}
                  @click=${() => {
                    this.askError = "";
                    void this.fetch(ask);
                  }}
                >
                  Try again
                </button>
              </p>`
            : nothing
        }
        ${
          plan
            ? this.planNotes(a, q)
            : html`<p class="ask-note ask-note--muted">
                ${readOnlyNote(q, takesStop(a, boxHold(m, a)))}
              </p>`
        }
      </div>
      ${plan ? this.planActions(a, q) : nothing}
    </section>`;
  }
  /** What is to be said of the last try at this plan. */
  private planNotes(a: Agent, q: BoxQuestion) {
    const m = this.model;
    const sent = m.boxAnswers.pending(a);
    const last = m.boxAnswers.of(a);
    const unused =
      last?.question.id === q.id && openAgain(last)
        ? outcomeWords(last)?.lead
        : undefined;
    return html`${unused ? html`<p class="ask-note ask-note--danger" role="alert">${unused}</p>` : nothing}
    ${sent && m.boxAnswers.unconfirmed(sent) ? html`<p class="ask-note ask-note--muted" role="status">Not confirmed yet</p>` : nothing}
    ${!m.online && !sent ? html`<p class="ask-note ask-note--muted" role="status">Offline. You can send this when you reconnect.</p>` : nothing}`;
  }
  private planActions(a: Agent, q: BoxQuestion) {
    const m = this.model;
    const sent = m.boxAnswers.pending(a);
    // A plan that the list cut is never approved before the rest of it has come.
    const disabled =
      !!sent ||
      !m.online ||
      (!!q.clipped && !this.detail) ||
      this.inertUntil > Date.now() ||
      !!boxHold(m, a) ||
      m.agentStops.underWay(a);
    return html`<div
      class="ask-actions"
      data-testid="ask-actions"
      ?hidden=${this.collapsed}
    >
      <span class="ask-more" aria-hidden="true">${icon("chev-down")}</span>
      <span class="spacer"></span>
      <button
        type="button"
        class="btn btn-primary"
        data-testid="ask-approve"
        ?disabled=${disabled}
        @click=${() => {
          if (Date.now() < this.inertUntil) return;
          m.boxAnswers.press(m, a, q, { approve: true });
        }}
      >
        ${sent && "approve" in sent.payload ? html`<span class="spinner"></span>Sending…` : "Approve plan"}
      </button>
    </div>`;
  }
  /** What became of the last answer, where its card was, until the turn is over or something else
   * is sent. One that reached the agent says this only until the conversation does. */
  private renderOutcome(a: Agent) {
    const m = this.model;
    const last = m.boxAnswers.of(a);
    // Nor under its own question's card, when that is back.
    if (
      !last ||
      openAgain(last) ||
      m.boxAnswers.current(a)?.id === last.question.id
    )
      return nothing;
    const words = outcomeWords(last);
    if (
      last.outcome?.state === "done" &&
      last.outcome.outcome === "delivered" &&
      answerShown(m.page?.events ?? [], last.question)
    )
      return nothing;
    const reason =
      last.outcome?.state === "done" ? last.outcome.reason : undefined;
    if (
      !words ||
      (a.turn &&
        a.turn !== last.turn &&
        reason !== "run_changed" &&
        reason !== "agent_gone") ||
      m.boxSends.of(a).some((sent) => sent.createdAt > last.createdAt)
    )
      return nothing;
    return html`<p class="ask-receipt" role="status" data-testid="ask-receipt">
      ${words.lead}${words.label ? html`<b>${words.label}</b>` : nothing}
    </p>`;
  }
  protected render() {
    const m = this.model,
      a = m.agent,
      box = this.model.boxAnswers.current(this.model.agent),
      ask = this.current();
    if (a && box && box.kind !== "ask")
      return html`${this.renderOutcome(a)}${this.renderReadOnly(a, box)}`;
    const sent = m.boxAnswers.pending(a);
    const answer = m.boxAnswers.of(a);
    const unused =
      box && answer?.question.id === box.id && openAgain(answer)
        ? outcomeWords(answer)?.lead
        : undefined;
    const refused = m.sends.findLast(
      (p) =>
        p.request.kind === "ask" &&
        p.result?.state === "done" &&
        p.result.outcome !== "delivered",
    );
    const detail = refused?.result?.detail;
    const pending = m.sends.findLast(
      (p) =>
        p.request.kind === "ask" &&
        p.request.aim.dialog === ask?.id &&
        p.state !== "done",
    );
    const failure =
      refused?.request.kind === "ask" && refused.request.aim.dialog === ask?.id
        ? refused
        : undefined;
    const unknown = ask?.state === "unknown" || !!(ask?.hold && a?.stale);
    const state = unknown
      ? "unknown"
      : sent
        ? "sending"
        : ask?.state === "sending"
          ? "sending"
          : pending
            ? pending.state === "held"
              ? "held"
              : "sending"
            : this.promptChanged
              ? "changed"
              : failure || unused
                ? "refused"
                : "ready";
    const locked =
      unknown ||
      !!sent ||
      state === "sending" ||
      this.releasing ||
      m.askLocked ||
      m.push.checking ||
      this.inertUntil > Date.now();
    const selected = ask?.options.find((o) => o.n === this.selected);
    const call = m.page?.events.find(
      (e) => e.kind === "call" && e.callId === ask?.callId,
    );
    const exact = ask?.source === "hook";
    const harness = a?.harnessName ?? "the agent";
    const reasonPlaceholder = `Tell ${harness} what to do instead`;
    const exactPreview =
      exact && !a?.box && m.push.pending && m.push.value?.route === m.route;
    const exactQuestions =
      exact && !exactPreview && ask?.tool?.kind === "question";
    const questions = ask && exactQuestions ? this.questions(ask) : [];
    const answerCount = ask && exactQuestions ? this.answers(ask).length : 0;
    const machine = m.machines.find((entry) => entry.m === a?.m);
    const disconnected = a?.stale || (machine && machine.state !== "up");
    const kind =
      ask?.kind === "question"
        ? exactQuestions && questions.length > 1
          ? `Question · ${questions.length}`
          : "Question"
        : ask?.kind === "permission"
          ? (ask.badge ??
            `Permission · ${ask.tool?.name ?? (call?.kind === "call" ? (call.label ?? call.name) : "Bash")}`)
          : ask?.kind
            ? ask.kind[0]!.toUpperCase() + ask.kind.slice(1)
            : "Permission";
    const bar =
      state === "unknown"
        ? "Unknown"
        : ask?.state === "fallback"
          ? "Changed"
          : state === "sending"
            ? "Sending…"
            : state === "held"
              ? "Held"
              : state === "changed"
                ? "Changed"
                : state === "refused"
                  ? "Not sent"
                  : "";
    const offline = asksByQuestions(a) && !m.online;
    const disabled =
      locked ||
      offline ||
      (exactQuestions
        ? !questions.length ||
          answerCount !== questions.length ||
          (!!box?.moreParts && !this.detail)
        : !selected ||
          (selected.needsText &&
            (!this.text.trim() ||
              new TextEncoder().encode(this.text).length > 16384)) ||
          (selected.reason &&
            new TextEncoder().encode(this.reason).length > 16384));
    return html`
      ${
        m.push.value?.route === m.route && m.push.value.phase === "new-session"
          ? html`<p role="status">
              This pane has a new session.
              <button
                @click=${() => {
                  const entry = m.push.value!;
                  const machine = entry.route.split("/")[2];
                  m.navigate(`/c/${machine}/${entry.key}`);
                }}
              >
                Open the old conversation
              </button>
            </p>`
          : nothing
      }
      ${m.push.value?.route === m.route && (m.push.value.phase === "gone" || m.push.value.phase === "ended") ? html`<p role="status">${m.push.value.phase === "ended" ? "This agent ended." : "No longer waiting"}</p>` : nothing}
      ${detail?.by && !a?.answered ? html`<div class="ask-receipt" role="status" aria-live="polite" data-testid="ask-receipt">Already answered from ${detail.by}</div>` : nothing}
      ${
        ask
          ? html`<section
              class="ask ask-card"
              data-testid="ask-card"
              data-dialog=${ask.id}
              data-source=${ask.source ?? "screen"}
              data-collapsed=${this.collapsed}
              data-tight=${this.tight}
              data-state=${state}
              role="group"
              aria-label=${(exact && !exactPreview ? exactTitle(ask) : ask.title) || kind}
              @keydown=${(e: KeyboardEvent) => this.keydown(e, ask)}
            >
              <button
                type="button"
                class="ask-head"
                data-testid="ask-toggle"
                aria-expanded=${!this.collapsed}
                aria-controls=${`ask-body-${ask.id}`}
                title=${this.collapsed ? "Show the prompt" : "Hide the prompt; it keeps waiting"}
                @click=${() => this.toggle()}
              >
                <span
                  class=${`mark ${unknown ? "mark--unknown" : "mark--blocked"}`}
                  aria-hidden="true"
                ></span
                ><span class="kind"
                  >${this.collapsed ? kind.split(" · ")[0] : kind}</span
                >
                ${this.collapsed ? html`<span class="title">${(exact && !exactPreview ? exactTitle(ask) : exactPreview || !ask.parsed ? ask.title : (ask.question ?? ask.title)) || "Can't show this prompt as buttons"}</span><span class=${`bar-status ${state === "changed" ? "bar-status--attention" : state === "refused" ? "bar-status--danger" : ""}`} data-testid="ask-bar-status">${state === "sending" ? html`<span class="spinner"></span>` : nothing}${bar || age(ask.openedAt, m.now)}</span>` : html`<span class="wait">${waited(ask.openedAt, m.now)}</span>`}
                ${icon(this.collapsed ? "chev-up" : "chev-down")}
              </button>
              <div
                class="ask-body"
                id=${`ask-body-${ask.id}`}
                ?hidden=${this.collapsed}
              >
                ${exactQuestions ? nothing : exact && !exactPreview ? html`<p class="ask-q" id="ask-title">${exactQuestion(ask)}</p>` : !ask.parsed && (ask.title ?? "").replace(/\.$/, "") === "Can't show this prompt as buttons" ? nothing : html`<p class="ask-q" id="ask-title">${m.push.pending || !ask.parsed ? ask.title : (ask.question ?? ask.title)}</p>`}
                ${m.push.checking ? html`<p role="status">Checking it’s still waiting…</p>` : nothing}
                ${exactPreview && ask.subject ? html`<pre class="ask-subject">${exactText(ask.subject)}</pre>` : exact && !exactQuestions && !exactPreview ? exactSubject(ask, this.detail, this.expanded, this.overflow, this.loading, () => void this.showAll(ask)) : !exact && ask.subject && ask.kind !== "question" ? html`<pre class="ask-subject">${exactText(ask.subject)}</pre>` : nothing}
                ${unknown && (disconnected || failure?.result?.state !== "done") ? html`<p class="ask-note ask-note--muted" role="status">${disconnected ? `Lost contact with ${machine?.label ?? a?.m} at ${time(machine?.since ?? ask.asOf)}. This prompt may already be answered; it updates when ${machine?.label ?? a?.m} is back.` : "This prompt may already be answered."}</p>` : nothing}
                ${ask.state === "fallback" ? html`<p class="ask-note ask-note--muted" role="status">The hub lost its direct link to this prompt${ask.fallbackCause ? "" : " (the hook timed out)"}. Answer through the screen now.</p>` : nothing}
                ${
                  !exact
                    ? html`<p class="prov">
                        <span
                          ><b>From the screen</b> · long commands may be cut;
                          check Screen.</span
                        >
                      </p>`
                    : nothing
                }
                ${
                  this.askError
                    ? html`<p class="ask-note ask-note--muted" role="status">
                        ${this.askError}
                        ${
                          asksByQuestions(a)
                            ? html`<button
                                type="button"
                                class="btn btn-quiet"
                                ?disabled=${!m.online}
                                @click=${() => {
                                  this.askError = "";
                                  void this.fetch(ask);
                                }}
                              >
                                Try again
                              </button>`
                            : nothing
                        }
                      </p>`
                    : nothing
                }
                ${unused ? html`<p class="ask-note ask-note--danger ask-note--above" role="alert">${unused}</p>` : nothing}
                ${sent && m.boxAnswers.unconfirmed(sent) ? html`<p class="ask-note ask-note--muted" role="status">Not confirmed yet</p>` : nothing}
                ${offline && !sent ? html`<p class="ask-note ask-note--muted" role="status">Offline. You can send this when you reconnect.</p>` : nothing}
                ${this.promptChanged && ask.state !== "fallback" ? html`<p class="ask-note ask-note--attention" role="alert">The prompt changed. Nothing was pressed.</p>` : nothing}
                ${failure?.result?.state === "done" ? html`<p class="ask-note ask-note--danger" role="alert">${recoveryText(failure.result)}</p>` : nothing}
                ${
                  exactQuestions
                    ? this.questionBlocks(ask, locked)
                    : ask.parsed
                      ? html`<div
                          class="options"
                          role="radiogroup"
                          aria-label="Answer"
                        >
                          ${ask.options.map((o) => {
                            const unavailable =
                              !!o.needsText &&
                              (!this.supportsText(ask) || !!o.clipped);
                            const pick = html`<span
                                class="radio"
                                aria-hidden="true"
                              ></span
                              >${exact ? html`<span></span>` : html`<kbd>${o.key || o.n}</kbd>`}`;
                            const why =
                              o.clipped && o.needsText
                                ? "The full terminal value could not be shown. Use Screen."
                                : o.needsText && !this.supportsText(ask)
                                  ? "For this field, use Screen and Keys."
                                  : o.hint;
                            if (o.reason && this.selected === o.n)
                              return html`<div class="opt" data-selected="true">
                                <button
                                  class="opt-reason-pick"
                                  type="button"
                                  role="radio"
                                  aria-checked="true"
                                  data-option=${o.n}
                                  data-testid="ask-option"
                                  ?disabled=${locked}
                                  @click=${() => this.choose(ask, o)}
                                >
                                  ${pick}<span class="label">${o.label}</span>
                                </button>
                                <textarea
                                  class="reason"
                                  rows="1"
                                  data-testid="ask-reason"
                                  placeholder=${reasonPlaceholder}
                                  aria-label=${reasonPlaceholder}
                                  enterkeyhint="send"
                                  .value=${this.reason}
                                  ?disabled=${locked}
                                  @input=${(e: Event) => {
                                    this.hint = false;
                                    this.reason = (
                                      e.target as HTMLTextAreaElement
                                    ).value;
                                  }}
                                  @keydown=${(e: KeyboardEvent) => this.sendOnEnter(e, ask)}
                                ></textarea>
                                <span class="why"
                                  >Optional · ${harness} gets it with the
                                  ${o.label}</span
                                >
                              </div>`;
                            return o.needsText
                              ? html`<div
                                  class="opt opt--text"
                                  data-selected=${this.selected === o.n}
                                >
                                  <button
                                    class="opt-pick"
                                    role="radio"
                                    data-testid="ask-option"
                                    data-option=${o.n}
                                    aria-checked=${this.selected === o.n}
                                    ?disabled=${locked || unavailable}
                                    @click=${() => this.choose(ask, o)}
                                  >
                                    ${pick}<span class="sr-only"
                                      >${o.label}</span
                                    >
                                  </button>
                                  <textarea
                                    class="answer"
                                    data-testid="ask-text"
                                    rows="1"
                                    enterkeyhint="send"
                                    placeholder=${o.label}
                                    aria-label="Type an answer"
                                    .value=${this.text}
                                    ?disabled=${locked || unavailable}
                                    @input=${(e: InputEvent) => {
                                      this.choose(ask, o);
                                      this.prompt = undefined;
                                      this.text = this.fieldText(
                                        e.target as HTMLTextAreaElement,
                                        e.isComposing,
                                      );
                                    }}
                                    @keydown=${(e: KeyboardEvent) =>
                                      this.fieldKeys(e, ask, {
                                        question: -1,
                                        checked: this.selected === o.n,
                                        text: this.text,
                                        radio: () =>
                                          this.querySelector(
                                            `[data-option="${o.n}"]`,
                                          ),
                                      })}
                                  ></textarea>
                                  ${
                                    this.prompt?.question === -1
                                      ? html`<p class="why" role="status">
                                          ${this.prompt.text}
                                        </p>`
                                      : why
                                        ? html`<p class="why">${why}</p>`
                                        : nothing
                                  }
                                </div>`
                              : html`<button
                                  class="opt"
                                  data-testid="ask-option"
                                  data-option=${o.n}
                                  role="radio"
                                  aria-checked=${this.selected === o.n}
                                  ?disabled=${locked}
                                  @click=${() => this.choose(ask, o)}
                                >
                                  ${pick}<span class="label">${o.label}</span
                                  >${o.def ? html`<span class="tag">Default</span>` : html`<span></span>`}${why ? html`<span class="why">${why}</span>` : nothing}${this.selected === o.n && o.role === "approve_always" ? html`<span class="why why--widen">Widens permissions: ${harness} stops asking for this command</span>` : nothing}${this.selected === o.n && o.role === "deny_feedback" ? html`<span class="why">Sends No, then your next message tells ${harness} what to do instead</span>` : nothing}
                                </button>`;
                          })}
                        </div>`
                      : html`<div class="notice notice--muted">
                          Can't show this prompt as buttons.
                        </div>`
                }
                ${state === "held" ? html`<p class="ask-note ask-note--muted">Offline · held on this device · expires in 5 min</p>` : nothing}
                ${inputNotice(m, "ask")}
                ${m.push.value?.phase === "unconfirmed" ? html`<p role="status">Can’t confirm it’s still waiting. Answers will be held.<button @click=${() => m.refreshPush()}>Retry</button></p>` : nothing}
              </div>
              <div
                class="ask-actions"
                data-testid="ask-actions"
                ?hidden=${this.collapsed}
              >
                <span class="ask-more" aria-hidden="true"
                  >${icon("chev-down")}</span
                >
                ${
                  state === "held"
                    ? html`<button
                        class="btn btn-quiet"
                        @click=${() => {
                          if (pending) m.cancel(pending);
                        }}
                      >
                        Cancel
                      </button>`
                    : state === "sending"
                      ? nothing
                      : a?.box
                        ? nothing
                        : html` ${m.view !== "screen" ? html`<button class="btn btn-quiet" aria-label="Show screen" @click=${() => m.setView("screen")}>Screen</button>` : nothing}
                          ${!unknown && ask.footerKeys?.includes("Escape") ? html`<button class="btn btn-quiet" aria-label="Send Escape: cancel the prompt" ?disabled=${locked || !m.online || m.interruptPending} @click=${() => m.keypress("Escape", "ask")}>Esc</button>` : nothing}
                          ${!unknown && !ask.parsed ? html`<button class="btn btn-quiet" aria-label="Keys: open the key pad on the screen" @click=${() => this.dispatchEvent(new CustomEvent("open-keys", { bubbles: true }))}>Keys</button>` : nothing}`
                }
                <span class="spacer"></span>
                ${ask.hold && !unknown && state !== "sending" && state !== "held" ? html`<button class="btn btn-quiet ask-release" data-testid="ask-release" ?disabled=${!m.online || locked} @click=${() => void this.release(ask)}>Answer at the terminal</button>` : nothing}
                <span class="ask-hint" role="status"
                  >${this.hint ? "Press Send to answer" : ""}</span
                >
                ${exactQuestions && questions.length > 1 ? html`<span class="count">${answerCount} of ${questions.length} answered</span>` : nothing}
                ${ask.parsed ? html`<button class="btn btn-primary" data-testid="ask-send" data-widest=${!exactQuestions && !m.push.checking && state !== "sending" && ask.options.some((o) => o.needsText) ? "Send answer" : nothing} ?disabled=${disabled} @click=${() => this.submit(ask)}>${m.push.checking ? "Checking…" : state === "sending" ? html`<span class="spinner"></span>Sending…` : state === "held" ? "Held" : exactQuestions ? (questions.length > 1 ? "Send answers" : "Send answer") : selected?.needsText ? "Send answer" : "Send"}</button>` : nothing}
              </div>
              ${this.collapsed && this.promptChanged ? html`<p class="sr-only" role="alert">The prompt changed. Nothing was pressed.</p>` : nothing}
              ${this.collapsed && failure?.result?.state === "done" ? html`<p class="sr-only" role="alert">${recoveryText(failure.result)}</p>` : nothing}
            </section>`
          : nothing
      }
      ${!ask && !refused?.retired && refused?.result?.state === "done" ? html`<p class="refusal" role="alert" aria-live="assertive">${recoveryText(refused.result)}</p>` : nothing}
      ${asksByQuestions(a) ? this.renderOutcome(a) : nothing}
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-ask": HubAsk;
  }
}
