/** Choosing the model and effort of a running agent (api.md §2.9, "Models"). The models and the
 * levels, and their words, are the harness's. */
import { html, nothing, type TemplateResult } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { repeat } from "lit/directives/repeat.js";
import type { Agent, BoxHarness, ModelChoice } from "../shared/protocol.ts";
import { uuid4 } from "../shared/uuid.ts";
import { atDesk } from "./enter.ts";
import { icon } from "./icons.ts";
import type { Uses } from "./agent-start.ts";
import { changesNextTurn, reportOf } from "./harness.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** The button in the message field's row that names a model, and opens the picker. `later` says
 * what of it holds only from the next turn on: a phone, which hasn't room for both, shows that. */
export function modelButton(
  {
    model,
    effort,
    later,
  }: { model?: string; effort?: string; later?: "model" | "effort" },
  open: () => void,
  said = `Model ${model}`,
  disabled = false,
) {
  const words = [
    said,
    ...(effort ? [`effort ${effort}`] : []),
    ...(later ? ["from the next turn"] : []),
  ];
  return html`<button
    type="button"
    class="btn btn-quiet model-button"
    data-testid="model-button"
    aria-haspopup="dialog"
    aria-expanded="false"
    aria-label="${words.join(", ")}. Change"
    ?disabled=${disabled}
    @click=${open}
  >
    <span class="model-name">${model}</span
    >${effort ? html`<span class="model-effort">&nbsp;· ${effort}</span>` : nothing}${later === "effort" ? html`<span class="model-level">Effort ${effort}</span>` : nothing}${later ? html`<span class="model-later"><span class="model-dot">&nbsp;· </span>next turn</span>` : nothing}
  </button>`;
}

/** The button for an agent that runs. What was picked for its next turn stands there at once, and
 * is marked while an earlier turn runs. */
export function agentModelButton(a: Agent, open: () => void) {
  const { model, effort } = a.nextModel ?? a;
  return modelButton(
    {
      model: model ?? "Model",
      ...(effort ? { effort } : {}),
      ...(a.nextModel && a.turn
        ? { later: model === a.model && effort ? "effort" : "model" }
        : {}),
    },
    open,
    model ? undefined : "Model",
  );
}

/** What a new agent is said to use where nothing is picked: not "Default", which is a choice of
 * the harness's own. */
export const usualModel = "Usual model";
/** The words for naming none. Some harnesses are said to be as set in their own settings. */
export const unnamedModel = (report: BoxHarness | undefined, name: string) =>
  report?.asSet ? `Model as set in ${name}` : usualModel;

type Press = {
  pressed: boolean;
  waiting?: boolean;
  disabled?: boolean;
  press: () => void;
};
function row(kind: string, at: Press, content: unknown) {
  return html`<button
    type="button"
    class=${kind}
    aria-pressed=${at.pressed}
    aria-busy=${!!at.waiting}
    ?disabled=${!!at.disabled}
    @click=${at.press}
  >
    ${content}${at.waiting ? html`<span class="spinner" aria-hidden="true"></span>` : at.pressed ? html`<span class="chosen">${icon("check")}</span>` : nothing}
  </button>`;
}
/** The one that has the focus keeps it as others come and go. `value` is "" for a row that isn't
 * of the list. */
function rows(
  models: { value: string; name: string; description?: string; at: Press }[],
) {
  return html`<div class="model-list" role="group" aria-label="Model">
    ${repeat(
      models,
      ({ value }) => value,
      ({ name, description, at }) =>
        row(
          "model-row",
          at,
          html`<span class="model-words"
            ><b>${name}</b
            >${description ? html`<small>${description}</small>` : nothing}</span
          >`,
        ),
    )}
  </div>`;
}
/** What stays in view below the models, however many there are: the marked one's levels of
 * effort, and what's said of a change. */
function end(
  levels: { name: string; at: Press }[],
  said: (TemplateResult | undefined)[] = [],
) {
  if (!levels.length && !said.some(Boolean)) return nothing;
  return html`<div class="sheet-end model-end">
    ${
      levels.length
        ? html`<h3 id="effort-label">Effort</h3>
            <div
              class="effort-list"
              role="group"
              aria-labelledby="effort-label"
            >
              ${levels.map(({ name, at }) => row("effort-choice", at, name))}
            </div>`
        : nothing
    }
    ${said.map((words) => words ?? nothing)}
  </div>`;
}

/** Instead of a list that can't be shown yet, or that couldn't be had. */
const loading = html`<span
  class="spinner"
  role="status"
  aria-label="Loading models"
></span>`;
const couldntLoad = (online: boolean, again: () => void) =>
  html`<p role="alert">Couldn't load the models.</p>
    <button type="button" class="btn" ?disabled=${!online} @click=${again}>
      Retry
    </button>`;

/** How long no press counts after the models, or a model's levels, changed places: it was on its
 * way to another. */
const settling = 600;

/** At a desk it stands above the button that opens it (style.css). It keeps the height that its
 * list needs, so no model moves under a finger as the levels go and come.
 *
 * It keeps the marked model in view: when the picker opens, amid its neighbours; when the mark
 * moves; and when the end of the sheet grows over it. The title and × stay above the models. */
class PickerSheet extends SheetElement {
  /** The field that the button is beside. */
  protected field = "[data-testid=composer-input]";
  private button: HTMLElement | null | undefined;
  /** Another class for the backdrop, where there's a button to stand at. */
  protected kind = "";
  private marked: Element | null = null;
  /** How much of the sheet its end covered. */
  private covered = 0;
  connectedCallback() {
    super.connectedCallback();
    this.button = document
      .querySelector(this.field)
      ?.closest(".composer")
      ?.querySelector<HTMLElement>("[data-testid=model-button]");
    this.kind = this.button?.offsetWidth ? "sheet-backdrop--above" : "";
    this.button?.setAttribute("aria-expanded", "true");
    this.addEventListener("click", this.early, true);
    window.addEventListener("resize", this.place);
  }
  disconnectedCallback() {
    this.button?.setAttribute("aria-expanded", "false");
    window.removeEventListener("resize", this.place);
    // At a desk the cursor goes back to what was being typed, however the picker was opened.
    if (atDesk()) this.from = document.querySelector(this.field) ?? this.from;
    super.disconnectedCallback();
  }
  protected firstUpdated() {
    super.firstUpdated();
    const sheet = this.querySelector<HTMLElement>(".sheet")!;
    sheet.tabIndex = -1;
    // Where there's no ×.
    if (!sheet.contains(document.activeElement)) sheet.focus();
    this.place();
  }
  private place = () => {
    const at = this.button?.getBoundingClientRect();
    if (at) {
      this.style.setProperty("--picker-left", `${at.left}px`);
      this.style.setProperty("--picker-top", `${at.top}px`);
    }
    // Only another width takes another height; a keyboard that goes gives more room.
    if (this.wide !== innerWidth) this.kept = 0;
    this.wide = innerWidth;
    if (this.shown) this.keepHeight();
  };
  /** The models as they were last shown, in order; the marked one; and its levels. */
  private models = "";
  private markedName = "";
  private levels = "";
  /** What stands in the place of more models, with them. */
  private shown = "";
  private hold(list: Element) {
    clearTimeout(this.holding.get(list));
    list.ariaDisabled = "true";
    this.holding.set(
      list,
      setTimeout(() => (list.ariaDisabled = null), settling),
    );
  }
  private holding = new WeakMap<Element, ReturnType<typeof setTimeout>>();
  /** Also Enter on a model or level. */
  private early = (event: Event) => {
    if (!(event.target as Element).closest("[role=group][aria-disabled]"))
      return;
    event.preventDefault();
    event.stopPropagation();
  };
  private wide = 0;
  private kept = 0;
  private keepHeight() {
    this.style.removeProperty("--picker-height");
    const { height } = this.querySelector(".sheet")!.getBoundingClientRect();
    this.kept = Math.max(this.kept, height);
    this.style.setProperty("--picker-height", `${this.kept}px`);
  }
  /** ↑ and ↓ go through the rows and the levels, from the marked one on; ← and → through the
   * levels, which stand side by side. */
  protected keys(event: KeyboardEvent) {
    const across = event.key === "ArrowLeft" || event.key === "ArrowRight";
    if (!across && event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
    if (across && !document.activeElement?.matches(".effort-choice")) return;
    event.preventDefault();
    const all = [
      ...this.querySelectorAll<HTMLElement>(
        `:is(${across ? "" : ".model-row, "}.effort-choice):not(:disabled)`,
      ),
    ];
    const at = all.indexOf(document.activeElement as HTMLElement);
    const next =
      at < 0
        ? Math.max(0, all.indexOf(this.marked as HTMLElement))
        : at + (/Down|Right/.test(event.key) ? 1 : -1);
    all.at(next % all.length)?.focus();
  }
  protected updated() {
    const words = (of: string) =>
      [...this.querySelectorAll(of)].map((e) => e.textContent).join("\n");
    const models = words(".model-row"),
      markedName = words(".model-row[aria-pressed=true] b"),
      levels = words(".effort-choice");
    const trouble = this.querySelector(".model-picker > [role=alert]");
    const shown = models && `${models}\n${trouble?.textContent}`;
    if (shown && shown !== this.shown) this.keepHeight();
    // Where there was nothing, no press was meant for another. And another model's levels are
    // there because it was picked.
    if (models && this.models && models !== this.models)
      this.hold(this.querySelector(".model-list")!);
    if (
      markedName === this.markedName &&
      levels &&
      this.levels &&
      levels !== this.levels
    )
      this.hold(this.querySelector(".effort-list")!);
    this.models = models;
    this.markedName = markedName;
    this.levels = levels;
    this.shown = shown;
    const sheet = this.querySelector<HTMLElement>(".sheet")!,
      end = this.querySelector<HTMLElement>(".model-end")?.offsetHeight ?? 0,
      head = this.querySelector<HTMLElement>(".model-title")!.offsetHeight,
      row = this.querySelector(".model-row[aria-pressed=true]");
    // For style.css: also the row that Tab goes to stops above the end.
    sheet.style.setProperty("--model-end", `${end}px`);
    sheet.style.setProperty("--model-head", `${head}px`);
    if (row) {
      const { top, bottom } = sheet.getBoundingClientRect(),
        at = row.getBoundingClientRect();
      const seen = at.top >= top + head && at.bottom <= bottom - this.covered;
      if (!this.marked) row.scrollIntoView({ block: "center" });
      else if (row !== this.marked || seen)
        row.scrollIntoView({ block: "nearest" });
    }
    this.marked = row;
    this.covered = end;
  }
}

type Change = { model?: string; effort?: string };
const unanswered = "No answer. It may have changed anyway.";

@customElement("hub-model-picker")
export class HubModelPicker extends PickerSheet {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor m = "";
  @property() accessor term = "";
  @state() private accessor choices: ModelChoice[] | undefined;
  /** The entry that's marked, and the effort in use, or those picked for the next turn. */
  @state() private accessor value: string | undefined;
  @state() private accessor effort: string | undefined;
  /** The list couldn't be had. */
  @state() private accessor failed = false;
  /** A model that was pressed and needs an effort, which only the user can pick. */
  @state() private accessor needs: string | undefined;
  /** The change that was asked for and isn't answered. */
  @state() private accessor pending: Change | undefined;
  @state() private accessor trouble:
    { text: string; again?: Change } | undefined;
  /** The request for the list that is under way. */
  private loading: object | undefined;
  /** Another was wanted meanwhile. */
  private stale = false;
  private away = false;
  /** What the record said when the list was asked for. */
  private seen: string | undefined;

  private get agent() {
    return this.model.agents.find(
      (a) => a.m === this.m && a.term === this.term,
    );
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    // Not while the app is drawing, which may be what takes this away.
    queueMicrotask(() => {
      if (!this.isConnected) this.model.picking.set(undefined);
    });
  }
  protected willUpdate() {
    const a = this.agent;
    if (!this.model.online) {
      this.away = true;
      // What was asked over the lost connection isn't waited for.
      this.loading = undefined;
      return;
    }
    const says = JSON.stringify([a?.model, a?.effort, a?.nextModel]);
    // Changed from elsewhere, or found out after no answer: ask what holds.
    const changed = this.seen !== undefined && this.seen !== says;
    const opened = this.away || this.seen === undefined;
    if (opened || (changed && !this.pending)) {
      this.away = false;
      this.seen = says;
      if (changed) this.trouble = undefined;
      void (opened ? this.refresh() : this.load());
    }
  }
  /** An agent that takes a pick for its next turn is answered for by the hub, from the list that
   * the harness told last: so the harness is asked for a new one. */
  private async refresh() {
    void this.load();
    const a = this.agent;
    if (!a?.kind || !changesNextTurn(this.model, a)) return;
    if (await this.model.modelLists.ask(this.model, a.kind)) void this.load();
  }
  private async load() {
    const box = this.agent?.box;
    if (!box) return;
    if (this.loading) {
      // The answer on its way may be of before what this one is wanted for.
      this.stale = true;
      return;
    }
    const asked = (this.loading = {});
    this.stale = false;
    this.failed = false;
    const reply = await this.model.askRequest({
      t: "agent.models",
      id: this.model.id(),
      box,
    });
    if (this.loading !== asked) return;
    this.loading = undefined;
    if (reply?.t === "ok" && reply.models) {
      this.choices = reply.models;
      this.needs = undefined;
      this.value = reply.value;
      this.effort = reply.effort;
    } else if (!this.choices) this.failed = true;
    if (this.stale) void this.load();
  }
  private async configure(change: Change) {
    const a = this.agent;
    if (!a?.box || !a.driver?.run || this.pending) return;
    this.pending = change;
    this.trouble = undefined;
    // Another model than the one that was to get an effort.
    if (change.model !== this.needs) this.needs = undefined;
    const reply = await this.model.askRequest({
      t: "agent.configure",
      id: this.model.id(),
      key: uuid4(),
      box: a.box,
      run: a.driver.run,
      ...change,
    });
    this.pending = undefined;
    if (reply?.t === "ok") {
      this.needs = undefined;
      this.value = reply.value;
      this.effort = reply.effort;
    } else if (
      reply?.t !== "err" ||
      reply.code === "outcome_unknown" ||
      reply.code === "internal"
    )
      this.trouble = { text: unanswered, again: change };
    // Only a refusal of the harness's own comes with its words.
    else if (reply.code === "harness_refused")
      this.trouble = { text: reply.msg };
    else {
      this.trouble = { text: "Couldn't change it.", again: change };
      // The list may no longer be what the harness offers.
      if (reply.code === "not_supported") void this.load();
    }
  }
  private at(pressed: boolean, waiting: boolean, change: Change): Press {
    return {
      pressed,
      waiting,
      disabled: !this.model.online || !!this.pending,
      press: () => {
        if (!pressed) void this.configure(change);
      },
    };
  }
  private atModel(
    { value, name, efforts, defaultEffort }: ModelChoice,
    marked: boolean,
  ): Press {
    const at = this.at(marked, this.pending?.model === value, { model: value });
    if (value === this.value)
      return { ...at, press: () => (this.needs = undefined) };
    // Nothing is asked before an effort is picked too, where none goes with it by itself.
    const needs =
      changesNextTurn(this.model, this.agent) &&
      name !== this.agent?.model &&
      !!efforts?.length &&
      !defaultEffort &&
      !efforts.includes(this.effort ?? "");
    return needs ? { ...at, press: () => (this.needs = value) } : at;
  }
  render() {
    const a = this.agent,
      online = this.model.online,
      asking = this.model.modelLists.state(a?.kind) === "asking";
    const again = this.trouble?.again;
    const needs = this.choices?.find((choice) => choice.value === this.needs);
    const marked =
      needs ?? this.choices?.find((choice) => choice.value === this.value);
    // The way back to a model that the harness doesn't list, as one set by hand.
    const own =
      a?.model &&
      changesNextTurn(this.model, a) &&
      !this.choices?.some((choice) => choice.name === a.model)
        ? [
            {
              value: "",
              name: a.model,
              description: `In use, not in ${a.harnessName ?? "the agent"}'s list`,
              at: this.at(!marked, this.pending?.model === a.model, {
                model: a.model,
              }),
            },
          ]
        : [];
    return this.sheet(
      "Model",
      html`<h2 class="model-title">Model</h2>
        <div class="model-picker">
          ${
            online
              ? nothing
              : html`<p role="status">
                  Offline. You can change this when you reconnect.
                </p>`
          }
          ${
            this.choices
              ? rows([
                  ...own,
                  ...this.choices.map((choice) => ({
                    ...choice,
                    at: this.atModel(choice, choice === marked),
                  })),
                ])
              : this.failed && !asking
                ? couldntLoad(online, () => void this.refresh())
                : online
                  ? loading
                  : nothing
          }
        </div>
        ${end(
          (marked?.efforts ?? []).map((level) => ({
            name: level,
            at: this.at(level === this.effort, this.pending?.effort === level, {
              ...(needs ? { model: needs.value } : {}),
              effort: level,
            }),
          })),
          [
            needs &&
              html`<p class="model-note" role="status">Pick an effort too.</p>`,
            this.trouble &&
              html`<div class="model-trouble">
                <p role="alert">${this.trouble.text}</p>
                ${
                  again
                    ? html`<button
                        type="button"
                        class="btn"
                        ?disabled=${!online}
                        @click=${() => void this.configure(again)}
                      >
                        Retry
                      </button>`
                    : nothing
                }
              </div>`,
            // What waits may be a command, which goes without the pick: only this is so in every
            // state, also offline.
            a?.turn
              ? html`<p class="model-note">
                  ${
                    changesNextTurn(this.model, a)
                      ? "The change applies to the next message that starts a turn."
                      : "The agent is working. A new model starts with its next step, a new effort after this turn."
                  }
                </p>`
              : undefined,
          ],
        )}`,
      this.kind,
    );
  }
}

/** The picker on "New agent": a pick is only kept, for the start to name. */
@customElement("hub-start-picker")
export class HubStartPicker extends PickerSheet {
  @property({ attribute: false }) accessor model!: HubStore;
  protected field = ".new-composer textarea";

  /** A pick that the list lacks. Its row stays as long as this is open, also once another model is
   * picked: the way back to it. */
  private own: Uses | undefined;

  protected willUpdate() {
    const uses = this.model.agentStart.uses(this.model);
    if (uses.model && !this.choices.some((c) => c.value === uses.model))
      this.own = uses;
  }
  private get choices() {
    // The harness's own "default" isn't offered beside the usual one.
    return (this.model.agentStart.offered(this.model) ?? []).filter(
      (choice) => choice.value !== "default",
    );
  }
  render() {
    const { choices, model } = this;
    const start = model.agentStart;
    const uses = start.uses(model);
    const marked = choices.find((choice) => choice.value === uses.model);
    const effort = uses.effort ?? marked?.defaultEffort;
    const use = (next: Uses) => start.use(model, next);
    const pick = start.pick(model);
    const report = reportOf(model, pick?.harness);
    const own = choices.some((c) => c.value === this.own?.model)
      ? undefined
      : this.own;
    const state = choices.length
      ? undefined
      : model.modelLists.state(pick?.harness);
    return this.sheet(
      "Model",
      html`<h2 class="model-title">Model</h2>
        <div class="model-picker">
          ${rows([
            {
              value: "",
              name: unnamedModel(report, pick?.label ?? ""),
              // Words that say where it's set need no more said under them.
              ...(report?.asSet
                ? {}
                : {
                    description: `As set in ${pick?.label}, or its own default`,
                  }),
              at: { pressed: !uses.model, press: () => use({}) },
            },
            ...(own
              ? [
                  {
                    value: own.model!,
                    name: own.modelName ?? own.model!,
                    // Without a list there's nothing it isn't in.
                    ...(choices.length
                      ? { description: `Picked, not in ${pick?.label}'s list` }
                      : {}),
                    at: {
                      pressed: own.model === uses.model,
                      press: () => use(own),
                    },
                  },
                ]
              : []),
            ...choices.map((choice) => ({
              ...choice,
              at: {
                pressed: choice === marked,
                // A picked level stays, if the other model has it.
                press: () => use({ ...uses, model: choice.value }),
              },
            })),
          ])}
          ${
            state === "asking"
              ? loading
              : state === "failed"
                ? couldntLoad(
                    model.online,
                    () => void model.modelLists.ask(model, pick!.harness),
                  )
                : nothing
          }
        </div>
        ${end(
          (marked?.efforts ?? []).map((level) => ({
            name: level,
            at: {
              pressed: level === effort,
              // The model's default is what goes without a pick.
              press: () =>
                use({
                  model: marked!.value,
                  ...(level === uses.effort || level === marked!.defaultEffort
                    ? {}
                    : { effort: level }),
                }),
            },
          })),
        )}`,
      this.kind,
    );
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-model-picker": HubModelPicker;
    "hub-start-picker": HubStartPicker;
  }
}
