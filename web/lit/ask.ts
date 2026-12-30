import { age } from "./age.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { guardPresses } from "./press-guard.ts";
import { icon } from "./icons.ts";
import type {
  Agent,
  AskAnswer,
  AskDetail,
  AskQuestion,
  BoxQuestion,
  TranscriptEvent,
} from "../shared/protocol.ts";
import { asksByQuestions, openAgain, outcomeWords } from "./box-answer.ts";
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
  private collapseStates = new Map<string, boolean>();
  constructor() {
    super();
    guardPresses(this, () => JSON.stringify([this.dialog, this.choices]));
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
  @state() accessor choices: {
    picks: number[];
    typing: boolean;
    text: string;
  }[] = [];
  @state() accessor detail: AskDetail | undefined;
  @state() accessor askError = "";
  private requestFor = "";
  /** The card is too short to pin its head over an option: the head scrolls with the body. The
   * actions never leave the card's bottom edge, so no choice moves Send. */
  @state() private accessor tight = false;
  private fit?: ResizeObserver;
  private card: HTMLElement | null = null;
  /** Why a typed answer's Enter sent nothing, in that field's `.why` line, until the next choice
   * or edit. `question` is the one it belongs to. */
  @state() accessor prompt: { question: number; text: string } | undefined;
  /** Enter on an option that is already chosen no longer sends: say what does, until the next
   * choice, edit or send. */
  @state() accessor hint = false;
  @state() accessor inertUntil = 0;
  /** The row last chosen: the pinned head and actions must not cover it. */
  private chosenRow: (() => Element | null | undefined) | undefined;
  /** The keys down since a press on the card, with where each press began. */
  private held = new Map<
    string,
    { target: EventTarget | null; dialog: string }
  >();
  private entryVersion = -1;
  private route = "";
  private dialog = "";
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
    this.fit?.disconnect();
    this.card = null;
  }

  private current() {
    return this.model.boxAnswers.current(this.model.agent);
  }
  protected willUpdate() {
    const ask = this.current();
    this.fillAfterResume();
    const navigating =
      this.route !== this.model.route ||
      this.entryVersion !== this.model.entryVersion;
    this.entryVersion = this.model.entryVersion;
    if (navigating) {
      this.collapseStates.clear();
      this.collapsed = false;
    } else if (ask && ask.id !== this.dialog) {
      this.collapsed =
        this.collapseStates.get(ask.id) ??
        (this.dialog
          ? this.collapsed
          : !!this.model.draft ||
            (this.composerFocused && matchMedia("(pointer: coarse)").matches));
      this.collapseStates.set(ask.id, this.collapsed);
    }
    if (navigating || !ask) {
      this.inertUntil = 0;
      clearTimeout(this.inertTimer);
    }
    if (navigating || (ask?.id ?? "") !== this.dialog) {
      this.detail = undefined;
      this.askError = "";
      this.requestFor = "";
      this.choices = [];

      if (!navigating && ask) this.makeInert();
      this.route = this.model.route;
      this.dialog = ask?.id ?? "";
      this.prompt = undefined;
      this.hint = false;
      this.chosenRow = undefined;
    }
    this.restore(ask, navigating);
  }
  /** Puts back what was written for the prompt now on the card: after a reload, or on coming
   * back to it. The option chosen returns only if the prompt still reads as it did. */
  private restore(ask: BoxQuestion | undefined, navigating: boolean) {
    // A card taken off the page goes on updating, with nothing written on it: it must keep nothing.
    const agent = this.isConnected ? this.model.agent : undefined;
    const key = ask && agent ? answerKey(agent, ask.id) : "";
    if (!navigating && key === this.kept) return;
    this.kept = key;
    const saved = this.model.drafts[key];
    if (!saved) return;
    const answer = JSON.parse(saved);
    this.choices = answer.choices;
  }
  private keep() {
    const { model, kept, choices } = this;
    if (!kept) return;
    const written = choices.length
      ? { choices, run: model.agent?.driver?.run, said: this.said() }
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
  /** After Resume, what was picked or typed for the run that ended goes into the field, if that's
   * empty. It's never sent by itself. */
  private fillAfterResume() {
    const m = this.model,
      a = m.agent;
    if (!asksByQuestions(a) || a.driver?.state !== "live") return;
    for (const [key, value] of Object.entries(m.drafts)) {
      if (!key.startsWith(`ask:${identity(a)}/`)) continue;
      const { run, said } = JSON.parse(value) as {
        run?: string;
        said?: string;
      };
      if (!run || run === a.driver.run) continue;
      // Outside this update, which watches the drafts that the writes change.
      queueMicrotask(() => {
        if (said && !m.draft) m.setDraft(said);
        m.keepAnswer(key);
      });
    }
  }
  protected updated() {
    this.keep();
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

    const ask = this.current();
    if (
      !this.collapsed &&
      this.model.online &&
      ask &&
      (ask.clipped || ask.moreParts) &&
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
  /** Keep the chosen row and its field between the pinned head and the actions,
   * also when the hint appears. */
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
  private async fetch(ask: BoxQuestion) {
    const at = this.model.agent?.box;
    if (!at) return;
    this.requestFor = ask.id;
    const model = this.model;
    const result = await model.askRequest({
      t: "ask.fetch",
      id: model.id(),
      ...at,
      dialog: ask.id,
    });
    if (this.requestFor !== ask.id) return;
    if (result?.t === "ask.detail" && result.dialog === ask.id) {
      this.detail = result;
      return;
    }
    this.askError =
      ask.kind === "plan"
        ? "Couldn’t load the whole plan."
        : "Couldn’t load the whole question.";
  }

  private questions(ask: BoxQuestion): AskQuestion[] {
    return (
      this.detail?.questions ??
      ask.parts.map((part) => ({
        ...(part.header ? { header: part.header } : {}),
        question: part.question,
        multiSelect: !!part.multiple,
        options: part.options ?? [],
      }))
    );
  }
  private answers(ask: BoxQuestion): AskAnswer[] {
    return this.questions(ask).flatMap((_, q) => {
      const choice = this.choices[q];
      const typing = choice?.typing;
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
      }
    } else if (question.multiSelect && current.picks.includes(pick)) {
      next.picks = current.picks.filter((value) => value !== pick);
    } else {
      next.picks = question.multiSelect ? [...current.picks, pick] : [pick];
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
  private questionBlocks(ask: BoxQuestion, locked: boolean) {
    return this.questions(ask).map((q, index) => {
      const id = `question-${ask.id}-${index}`;
      const choice = this.choices[index];
      const preview = q.options[choice?.picks.at(-1) ?? 0];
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
            <div class="opt opt--text">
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
                  const row = (e.target as HTMLElement).closest(".opt--text");
                  this.fieldKeys(e, ask, {
                    question: index,
                    checked: !!choice?.typing,
                    text: choice?.text ?? "",
                    radio: () => row?.querySelector("input"),
                  });
                }}
              ></textarea>
              ${this.prompt?.question === index ? html`<p class="why" role="status">${this.prompt.text}</p>` : nothing}
            </div>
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
    ask: BoxQuestion,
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
  private makeInert() {
    this.inertUntil = Date.now() + 600;
    clearTimeout(this.inertTimer);
    this.inertTimer = setTimeout(() => {
      this.inertUntil = 0;
    }, 600);
  }
  private submit(ask: BoxQuestion) {
    this.hint = false;
    const questions = this.questions(ask);
    const answers = this.answers(ask);
    const box = this.model.boxAnswers.current(this.model.agent);
    // Not before every question is here.
    if (!box || box.id !== ask.id || (box.moreParts && !this.detail)) return;
    if (
      questions.length &&
      answers.length === questions.length &&
      Date.now() >= this.inertUntil
    ) {
      // The receipt names the options picked. Typed text stays out of it.
      const chose = answers.flatMap((answer) =>
        answer.picks.map(
          (pick) => questions[answer.q]?.options[pick]?.label ?? "",
        ),
      );
      this.model.boxAnswers.press(
        this.model,
        this.model.agent!,
        box,
        { answers },
        chose,
      );
    }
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

  private keydown(event: KeyboardEvent) {
    // A modified Enter never chooses and never sends, on any control of the card: cancelling it
    // also stops a button's own click.
    if (modifiedEnter(event) && !event.isComposing) {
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
  }
  /** A plan, or anything else that waits and can't be answered here: the card, to read. A plan
   * can be approved on it; what to change is written in the field. */
  private renderReadOnly(a: Agent, q: BoxQuestion) {
    const m = this.model;
    const plan = q.kind === "plan";

    const parts = this.questions(q);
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
      @keydown=${(e: KeyboardEvent) => this.keydown(e)}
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
                    void this.fetch(q);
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
      ask = this.current();
    if (!a) return nothing;
    if (!ask) return this.renderOutcome(a);
    if (ask.kind !== "ask")
      return html`${this.renderOutcome(a)}${this.renderReadOnly(a, ask)}`;
    const sent = m.boxAnswers.pending(a);
    const answer = m.boxAnswers.of(a);
    const unused =
      answer?.question.id === ask.id && openAgain(answer)
        ? outcomeWords(answer)?.lead
        : undefined;

    const state = sent ? "sending" : unused ? "refused" : "ready";
    const locked = !!sent || this.inertUntil > Date.now();
    const questions = this.questions(ask),
      answerCount = this.answers(ask).length;
    const kind =
      questions.length > 1 ? `Question · ${questions.length}` : "Question";
    const first = ask.parts[0]?.question ?? "";
    const title =
      ask.parts.length > 1 ? `${ask.parts.length} questions · ${first}` : first;
    const bar = sent ? "Sending…" : unused ? "Not sent" : "";
    const disabled =
      locked ||
      !m.online ||
      !questions.length ||
      answerCount !== questions.length ||
      (!!ask.moreParts && !this.detail);
    return html`<section
        class="ask ask-card"
        data-testid="ask-card"
        data-dialog=${ask.id}
        data-collapsed=${this.collapsed}
        data-tight=${this.tight}
        data-state=${state}
        role="group"
        aria-label=${title || kind}
        @keydown=${(e: KeyboardEvent) => this.keydown(e)}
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
          <span class="mark mark--blocked" aria-hidden="true"></span
          ><span class="kind"
            >${this.collapsed ? kind.split(" · ")[0] : kind}</span
          >

          ${this.collapsed ? html`<span class="title">${title || "Can't show this prompt as buttons"}</span><span class=${`bar-status ${unused ? "bar-status--danger" : ""}`} data-testid="ask-bar-status">${sent ? html`<span class="spinner"></span>` : nothing}${bar || age(ask.since, m.now)}</span>` : html`<span class="wait">${waited(ask.since, m.now)}</span>`}
          ${icon(this.collapsed ? "chev-up" : "chev-down")}
        </button>
        <div
          class="ask-body"
          id=${`ask-body-${ask.id}`}
          ?hidden=${this.collapsed}
        >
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
          ${unused ? html`<p class="ask-note ask-note--danger ask-note--above" role="alert">${unused}</p>` : nothing}
          ${sent && m.boxAnswers.unconfirmed(sent) ? html`<p class="ask-note ask-note--muted" role="status">Not confirmed yet</p>` : nothing}
          ${!m.online && !sent ? html`<p class="ask-note ask-note--muted" role="status">Offline. You can send this when you reconnect.</p>` : nothing}
          ${this.questionBlocks(ask, locked)}
        </div>
        <div
          class="ask-actions"
          data-testid="ask-actions"
          ?hidden=${this.collapsed}
        >
          <span class="ask-more" aria-hidden="true">${icon("chev-down")}</span>
          <span class="spacer"></span>
          <span class="ask-hint" role="status"
            >${this.hint ? "Press Send to answer" : ""}</span
          >
          ${questions.length > 1 ? html`<span class="count">${answerCount} of ${questions.length} answered</span>` : nothing}

          <button
            class="btn btn-primary"
            data-testid="ask-send"
            ?disabled=${disabled}
            @click=${() => this.submit(ask)}
          >
            ${sent ? html`<span class="spinner"></span>Sending…` : questions.length > 1 ? "Send answers" : "Send answer"}
          </button>
        </div>
      </section>
      ${this.renderOutcome(a)} `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-ask": HubAsk;
  }
}
