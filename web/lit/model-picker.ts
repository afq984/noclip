/** Choosing the model and effort of a running agent (api.md §2.9, "Models"). The models and the
 * levels, and their words, are the harness's. */
import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import type { Agent, BoxHarness, ModelChoice } from "../shared/protocol.ts";
import { uuid4 } from "../shared/uuid.ts";
import { atDesk } from "./enter.ts";
import { reportOf } from "./harness.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** The button in the message field's row that names a model, and opens the picker. */
export function modelButton(
  { model, effort }: { model?: string; effort?: string },
  open: () => void,
  said = `Model ${model}`,
  disabled = false,
) {
  return html`<button
    type="button"
    class="btn btn-quiet model-button"
    data-testid="model-button"
    aria-haspopup="dialog"
    aria-label=${effort ? `${said}, effort ${effort}. Change` : `${said}. Change`}
    ?disabled=${disabled}
    @click=${open}
  >
    <span class="model-name">${model}</span
    >${effort ? html`<span class="model-effort">&nbsp;· ${effort}</span>` : nothing}
  </button>`;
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
    ${content}${at.waiting ? html`<span class="spinner" aria-hidden="true"></span>` : nothing}
  </button>`;
}
/** A row for each model, and below them the marked one's levels of effort. */
function rows(
  models: { name: string; description?: string; at: Press }[],
  levels: { name: string; at: Press }[],
) {
  return html`<div class="model-list" role="group" aria-label="Model">
      ${models.map(({ name, description, at }) =>
        row(
          "model-row",
          at,
          html`<span class="model-words"
            ><b>${name}</b
            >${description ? html`<small>${description}</small>` : nothing}</span
          >`,
        ),
      )}
    </div>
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
    }`;
}

type Change = { model?: string; effort?: string };
const unanswered = "No answer. It may have changed anyway.";

@customElement("hub-model-picker")
export class HubModelPicker extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor m = "";
  @property() accessor term = "";
  @state() private accessor choices: ModelChoice[] | undefined;
  /** The entry that's marked, and the effort in use. */
  @state() private accessor value: string | undefined;
  @state() private accessor effort: string | undefined;
  /** The list couldn't be had. */
  @state() private accessor failed = false;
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
    // At a desk the cursor goes back to what was being typed, however the picker was opened.
    if (atDesk())
      this.from =
        document.querySelector("[data-testid=composer-input]") ?? this.from;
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
    const says = `${a?.model}\n${a?.effort}`;
    // Changed from elsewhere, or found out after no answer: ask what holds.
    const changed = this.seen !== undefined && this.seen !== says;
    if (this.away || this.seen === undefined || (changed && !this.pending)) {
      this.away = false;
      this.seen = says;
      if (changed) this.trouble = undefined;
      void this.load();
    }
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
  private list(choices: ModelChoice[]) {
    const marked = choices.find((choice) => choice.value === this.value);
    return rows(
      choices.map((choice) => ({
        ...choice,
        at: this.at(choice === marked, this.pending?.model === choice.value, {
          model: choice.value,
        }),
      })),
      (marked?.efforts ?? []).map((level) => ({
        name: level,
        at: this.at(level === this.effort, this.pending?.effort === level, {
          effort: level,
        }),
      })),
    );
  }
  render() {
    const a = this.agent,
      online = this.model.online;
    const again = this.trouble?.again;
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
              ? this.list(this.choices)
              : this.failed
                ? html`<p role="alert">Couldn't load the models.</p>
                    <button
                      type="button"
                      class="btn"
                      ?disabled=${!online}
                      @click=${() => void this.load()}
                    >
                      Retry
                    </button>`
                : online
                  ? html`<span
                      class="spinner"
                      role="status"
                      aria-label="Loading models"
                    ></span>`
                  : nothing
          }
          ${
            this.trouble
              ? html`<p class="model-trouble" role="alert">
                    ${this.trouble.text}
                  </p>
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
                  }`
              : nothing
          }
          ${
            a?.turn
              ? html`<p class="model-note">
                  The agent is working. A new model starts with its next step, a
                  new effort after this turn.
                </p>`
              : nothing
          }
        </div>`,
    );
  }
}

/** The picker on "New agent": a pick is only kept, for the start to name. */
@customElement("hub-start-picker")
export class HubStartPicker extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;

  disconnectedCallback() {
    // At a desk the cursor goes back to the message, however the picker was opened.
    if (atDesk())
      this.from = document.querySelector(".new-composer textarea") ?? this.from;
    super.disconnectedCallback();
  }
  render() {
    const start = this.model.agentStart;
    // The harness's own "default" isn't offered beside the usual one.
    const choices = (start.offered(this.model) ?? []).filter(
      (choice) => choice.value !== "default",
    );
    const uses = start.uses(this.model);
    const marked = choices.find((choice) => choice.value === uses.model);
    const effort = uses.effort ?? marked?.defaultEffort;
    const use = (next: { model?: string; effort?: string }) =>
      start.use(this.model, next);
    const pick = start.pick(this.model);
    const report = reportOf(this.model, pick?.harness);
    return this.sheet(
      "Model",
      html`<h2 class="model-title">Model</h2>
        <div class="model-picker">
          ${rows(
            [
              {
                name: unnamedModel(report, pick?.label ?? ""),
                // Words that say where it's set need no more said under them.
                ...(report?.asSet
                  ? {}
                  : {
                      description: `As set in ${pick?.label}, or its own default`,
                    }),
                at: { pressed: !marked, press: () => use({}) },
              },
              ...choices.map((choice) => ({
                ...choice,
                at: {
                  pressed: choice === marked,
                  // A picked level stays, if the other model has it.
                  press: () => use({ ...uses, model: choice.value }),
                },
              })),
            ],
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
          )}
          ${
            choices.length
              ? nothing
              : html`<p class="model-note">
                  Other models show here once an agent has run in this place.
                  You can also change the model while the agent runs.
                </p>`
          }
        </div>`,
    );
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-model-picker": HubModelPicker;
    "hub-start-picker": HubStartPicker;
  }
}
