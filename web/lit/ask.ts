import "./age.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { recoveryText } from "../shared/recovery.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { inputNotice } from "./input-notice.ts";
import { icon } from "./icons.ts";
import type { Ask, AskOption } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

@customElement("hub-ask")
export class HubAsk extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ type: Boolean }) accessor composerFocused = false;
  @state() accessor collapsed = false;
  @state() accessor promptChanged = false;
  private collapseStates = new Map<string, boolean>();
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
  @state() accessor selected = "";
  @state() accessor inertUntil = 0;
  private feedbackRID = "";
  private entryVersion = -1;
  private awaitingSuccessor = false;
  private wizardStep = false;
  private deliveredRID = "";
  private pendingChange = "";
  private ready = false;
  private route = "";
  private dialog = "";
  private hash = "";
  private inertTimer: ReturnType<typeof setTimeout> | undefined;
  protected createRenderRoot() {
    return this;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    clearTimeout(this.inertTimer);
  }
  protected willUpdate() {
    const ask =
      this.model.push.pending &&
      this.model.push.value?.route === this.model.route
        ? this.model.push.value.ask
        : this.model.agent?.ask;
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
    if (navigating || ask?.id !== this.dialog || ask?.hash !== this.hash) {
      if (!navigating && this.ready && this.model.ready && ask && this.dialog) {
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
      this.hash = ask?.hash ?? "";
      this.selected = "";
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
    const kind = this.model.agent?.kind;
    return (
      (kind === "claude" || kind === "codex") &&
      ask.kind === "question" &&
      ask.parsed
    );
  }
  private choose(ask: Ask, option: AskOption) {
    if (
      this.model.push.checking ||
      this.model.askLocked ||
      (option.needsText && (!this.supportsText(ask) || option.clipped)) ||
      Date.now() < this.inertUntil
    )
      return;
    this.selected = option.n;
    this.promptChanged = false;
  }
  private submit(ask: Ask) {
    const option = ask.options.find((o) => o.n === this.selected);
    if (
      !option ||
      (option.needsText &&
        (!this.text.trim() ||
          new TextEncoder().encode(this.text).length > 16384)) ||
      this.model.askLocked ||
      this.model.push.checking ||
      Date.now() < this.inertUntil
    )
      return;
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
  private keydown(event: KeyboardEvent, ask: Ask) {
    if (event.ctrlKey || event.altKey || event.metaKey || event.isComposing)
      return;
    if (
      (event.target as HTMLElement).closest(
        "input, textarea, [contenteditable]",
      )
    )
      return;
    if (event.key === "Escape") {
      event.preventDefault();
      this.collapse();
      void this.updateComplete.then(() =>
        this.querySelector<HTMLButtonElement>(".ask-head")?.focus(),
      );
      return;
    }
    if (this.collapsed) return;
    const radios = ask.options;
    const arrow =
      event.key === "ArrowDown" ? 1 : event.key === "ArrowUp" ? -1 : 0;
    const radio = (event.target as HTMLElement).closest<HTMLElement>(
      '[role="radio"]',
    );
    if (arrow && !radio) return;
    const option = arrow
      ? radios[
          (radios.findIndex((o) => o.n === radio?.dataset.option) +
            arrow +
            radios.length) %
            radios.length
        ]
      : radios.find((o) => o.n === event.key || o.key === event.key);
    if (option) {
      event.preventDefault();
      this.choose(ask, option);
      if (this.selected === option.n) {
        const target =
          option.needsText && !arrow
            ? this.querySelector<HTMLElement>("[data-testid=ask-text]")
            : this.querySelector<HTMLElement>(`[data-option="${option.n}"]`);
        target?.focus();
      }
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
      if (focused && focused.dataset.option !== this.selected) {
        const row = ask.options.find((o) => o.n === focused.dataset.option);
        if (row) this.choose(ask, row);
      } else this.submit(ask);
    }
  }
  protected render() {
    const m = this.model,
      a = m.agent,
      ask =
        m.push.pending && m.push.value?.route === m.route
          ? m.push.value.ask
          : a?.ask;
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
    const state = pending
      ? pending.state === "held"
        ? "held"
        : "sending"
      : this.promptChanged
        ? "changed"
        : failure
          ? "refused"
          : "ready";
    const locked =
      m.askLocked || m.push.checking || this.inertUntil > Date.now();
    const selected = ask?.options.find((o) => o.n === this.selected);
    const call = m.page?.events.find(
      (e) => e.kind === "call" && e.callId === ask?.callId,
    );
    const kind =
      ask?.kind === "question"
        ? "Question"
        : ask?.kind === "permission"
          ? a?.kind === "codex"
            ? "Codex · exec"
            : `Permission · ${call?.kind === "call" ? call.name : "Bash"}`
          : ask?.kind
            ? ask.kind[0]!.toUpperCase() + ask.kind.slice(1)
            : "Permission";
    const bar =
      state === "sending"
        ? "Sending…"
        : state === "held"
          ? "Held"
          : state === "changed"
            ? "Changed"
            : state === "refused"
              ? "Not sent"
              : "";
    const disabled =
      !selected ||
      (selected.needsText &&
        (!this.text.trim() ||
          new TextEncoder().encode(this.text).length > 16384)) ||
      locked;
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
              data-collapsed=${this.collapsed}
              data-state=${state}
              role="group"
              aria-label=${ask.title}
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
                <span class="mark mark--blocked" aria-hidden="true"></span
                ><span class="kind"
                  >${this.collapsed ? kind.split(" · ")[0] : kind}</span
                >
                ${this.collapsed ? html`<span class="title">${(!ask.parsed ? ask.title : (ask.question ?? ask.title)) || "Can't show this prompt as buttons"}</span><span class=${`bar-status ${state === "changed" ? "bar-status--attention" : state === "refused" ? "bar-status--danger" : ""}`} data-testid="ask-bar-status">${state === "sending" ? html`<span class="spinner"></span>` : nothing}${bar || html`<hub-age .since=${ask.openedAt} .now=${m.now}></hub-age>`}</span>` : html`<span class="wait">waiting <hub-age .since=${ask.openedAt} .now=${m.now}></hub-age></span>`}
                ${icon(this.collapsed ? "chev-up" : "chev-down")}
              </button>
              <div
                class="ask-body"
                id=${`ask-body-${ask.id}`}
                ?hidden=${this.collapsed}
              >
                ${!ask.parsed && (ask.title ?? "").replace(/\.$/, "") === "Can't show this prompt as buttons" ? nothing : html`<p class="ask-q" id="ask-title">${m.push.pending || !ask.parsed ? ask.title : (ask.question ?? ask.title)}</p>`}
                ${m.push.checking ? html`<p role="status">Checking it’s still waiting…</p>` : nothing}
                ${ask.subject && ask.kind !== "question" ? html`<pre class="ask-subject">${ask.subject}</pre>` : nothing}
                ${this.promptChanged ? html`<p class="ask-note ask-note--attention" role="alert">The prompt changed. Nothing was pressed.</p>` : nothing}
                ${failure?.result?.state === "done" ? html`<p class="ask-note ask-note--danger" role="alert">${recoveryText(failure.result)}</p>` : nothing}
                ${
                  ask.parsed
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
                            ><kbd>${o.key || o.n}</kbd>`;
                          const why =
                            o.clipped && o.needsText
                              ? "The full terminal value could not be shown. Use Screen."
                              : o.needsText && !this.supportsText(ask)
                                ? "For this field, use Screen and Keys."
                                : o.hint;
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
                                  ${pick}<span class="sr-only">${o.label}</span>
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
                                  @pointerdown=${() => this.choose(ask, o)}
                                  @input=${(e: Event) => {
                                    this.choose(ask, o);
                                    const field =
                                      e.target as HTMLTextAreaElement;
                                    this.text = field.value.replace(
                                      /[\r\n]+/g,
                                      " ",
                                    );
                                    field.value = this.text;
                                    field.style.height = "auto";
                                    field.style.height = `${Math.min(field.scrollHeight + 2, 116)}px`;
                                  }}
                                  @keydown=${(e: KeyboardEvent) => {
                                    if (e.isComposing) return;
                                    if (e.key === "Enter") {
                                      e.preventDefault();
                                      if (!e.shiftKey) this.submit(ask);
                                    } else if (e.key === "Escape") {
                                      e.preventDefault();
                                      e.stopPropagation();
                                      this.querySelector<HTMLElement>(
                                        `[data-option="${o.n}"]`,
                                      )?.focus();
                                    }
                                  }}
                                ></textarea>
                                ${why ? html`<p class="why">${why}</p>` : nothing}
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
                                >${o.def ? html`<span class="tag">Enter</span>` : html`<span></span>`}${why ? html`<span class="why">${why}</span>` : nothing}${this.selected === o.n && o.role === "approve_always" ? html`<span class="why why--widen">Widens permissions: Claude stops asking for this command</span>` : nothing}${this.selected === o.n && o.role === "deny_feedback" ? html`<span class="why">Sends No, then your next message tells Claude what to do instead</span>` : nothing}
                              </button>`;
                        })}
                      </div>`
                    : html`<div class="notice notice--muted">
                        Can't show this prompt as buttons.
                      </div>`
                }
                ${state === "held" ? html`<p class="ask-note ask-note--muted">Offline · held on this device · expires in 5 min</p>` : nothing}
                <div class="ask-actions">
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
                        : html` ${m.view !== "screen" ? html`<button class="btn btn-quiet" aria-label="Show screen" @click=${() => m.setView("screen")}>Screen</button>` : nothing}
                          ${ask.footerKeys?.includes("Escape") ? html`<button class="btn btn-quiet" aria-label="Send Escape: cancel the prompt" ?disabled=${locked || !m.online || m.interruptPending} @click=${() => m.keypress("Escape", "ask")}>Esc</button>` : nothing}
                          ${!ask.parsed ? html`<button class="btn btn-quiet" aria-label="Keys: open the key pad on the screen" @click=${() => this.dispatchEvent(new CustomEvent("open-keys", { bubbles: true }))}>Keys</button>` : nothing}`
                  }
                  <span class="spacer"></span>
                  ${ask.parsed ? html`<button class="btn btn-primary" data-testid="ask-send" ?disabled=${disabled} @click=${() => this.submit(ask)}>${m.push.checking ? "Checking…" : state === "sending" ? html`<span class="spinner"></span>Sending…` : state === "held" ? "Held" : selected?.needsText ? "Send answer" : "Send"}<kbd class="hint-fine">↵</kbd></button>` : nothing}
                </div>
                ${inputNotice(m, "ask")}
                ${m.push.value?.phase === "unconfirmed" ? html`<p role="status">Can’t confirm it’s still waiting. Answers will be held.<button @click=${() => m.refreshPush()}>Retry</button></p>` : nothing}
              </div>
              ${this.collapsed && this.promptChanged ? html`<p class="sr-only" role="alert">The prompt changed. Nothing was pressed.</p>` : nothing}
              ${this.collapsed && failure?.result?.state === "done" ? html`<p class="sr-only" role="alert">${recoveryText(failure.result)}</p>` : nothing}
            </section>`
          : nothing
      }
      ${!ask && refused && refused.result?.state === "done" ? html`<p class="refusal" role="alert" aria-live="assertive">${recoveryText(refused.result)}</p>` : nothing}
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-ask": HubAsk;
  }
}
