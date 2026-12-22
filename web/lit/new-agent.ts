import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { SignalWatcher } from "@lit-labs/signals";
import {
  picks,
  places,
  shownFolder,
  takesAgents,
  tooLong,
  type Place,
} from "./agent-start.ts";
import { boxName, boxNote } from "./boxes.ts";
import "./folder-sheet.ts";
import { icon } from "./icons.ts";
import { startRefused } from "./start-refused.ts";
import type { HubStore } from "./model.ts";

/** An empty conversation that says where its agent starts (app-start-agent-ux.md §1–3). */
@customElement("hub-new-agent")
export class HubNewAgent extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor back!: () => void;
  @state() private accessor folder = false;
  /** A place typed on this screen stays listed after another is picked. */
  @state() private accessor typed: Place | undefined;
  protected createRenderRoot() {
    return this;
  }
  private ticked = "";
  private resized = new ResizeObserver(() => this.reveal());
  protected firstUpdated() {
    this.querySelector("textarea")?.focus();
    // With a keyboard up there's room for few places.
    this.resized.observe(this.querySelector(".places")!);
  }
  /** The ticked place is never out of sight: an agent would start in the wrong project. */
  private reveal() {
    this.querySelector('.place[aria-pressed="true"]')?.scrollIntoView({
      block: "nearest",
    });
  }
  protected updated() {
    const ticked = JSON.stringify(this.model.agentStart.place(this.model));
    if (ticked !== this.ticked) this.reveal();
    this.ticked = ticked;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.resized.disconnect();
    // At a desk, what's typed next goes to the new agent.
    if (
      this.model.agentStart.takeArrival() &&
      matchMedia("(min-width: 900px) and (pointer: fine)").matches
    )
      requestAnimationFrame(() =>
        document
          .querySelector<HTMLElement>("[data-testid=composer-input]")
          ?.focus(),
      );
  }
  private submit() {
    void this.model.agentStart.press(this.model, this.model.draft);
  }
  private placeRow(place: Place) {
    const m = this.model;
    const box = m.boxes.find((b) => b.box === place.box)!;
    const host = box.kind === "host";
    const ticked = m.agentStart.place(m);
    const on = ticked?.box === place.box && ticked.folder === place.folder;
    const name =
      place.folder.split("/").filter(Boolean).at(-1) ??
      (host ? "Home" : box.label);
    // Why it takes no agent now, as its heading says it.
    const note = takesAgents(m, box) ? "" : boxNote(box, !!m.boxSupport?.off);
    return html`<button
      type="button"
      class="place"
      aria-pressed=${on}
      ?disabled=${m.agentStart.waiting}
      @click=${() => m.agentStart.choose(m, { place })}
    >
      ${icon(host ? "host" : "box")}
      <span class="place-name"><bdi>${name}</bdi></span>
      <span class="place-where"
        >${boxName(box)} ·
        <bdi>${shownFolder(place.folder)}</bdi>${note ? ` · ${note}` : ""}</span
      >
      <span class="place-tick" aria-hidden="true">${on ? "✓" : ""}</span>
    </button>`;
  }
  protected render() {
    const m = this.model;
    const start = m.agentStart;
    const place = start.place(m);
    const box = m.boxes.find((b) => b.box === place?.box);
    const pick = start.pick(m);
    const options = picks(
      m,
      box ?? m.boxes.find((b) => picks(m, b).length > 0),
    );
    const text = start.text ?? m.draft;
    const targets = m.boxes
      .filter((b) => takesAgents(m, b) && picks(m, b).length > 0)
      .map((b) => b.box);
    return html`<section class="new-agent conv-pane" data-testid="new-agent">
      <header class="pane-header">
        <button
          class="icon-btn new-agent-back"
          aria-label="Back to Agents"
          @click=${this.back}
        >
          ${icon("back")}
        </button>
        <h1>New agent</h1>
      </header>
      <div
        class="places"
        @mousedown=${
          // A tap on a place leaves the cursor in the message, and a phone's keyboard up.
          (event: Event) => event.preventDefault()
        }
      >
        <div class="places-list" role="group" aria-labelledby="where">
          <h2 class="places-h" id="where">Where</h2>
          ${places(m, this.typed, start.choice.place).map((p) => this.placeRow(p))}
          <button
            type="button"
            class="place place--more"
            ?disabled=${start.waiting || !targets.length}
            @click=${() => (this.folder = true)}
          >
            ${icon("folder")}<span class="place-name">Another folder…</span>
          </button>
        </div>
      </div>
      <div class="dock">
        <div class="dock-inner">
          <p class="host-note">
            ${
              // Both are there whatever is ticked, so that no place moves under the tap.
              m.boxes.some((b) => b.kind === "host")
                ? html`<span ?data-unsaid=${box?.kind !== "host"}
                    >${icon("host")}<span
                      ><b>Host.</b> It can do anything you can, without
                      asking.</span
                    ></span
                  >`
                : nothing
            }
            <span ?data-unsaid=${!!place}>Choose where it should run.</span>
          </p>
          ${
            start.refusal
              ? startRefused(m, start.refusal, (place) => {
                  this.typed = place;
                  start.choose(m, { place });
                })
              : nothing
          }
          ${tooLong(text.trim()) ? html`<p class="box-notice">That message is too long.</p>` : nothing}
          ${
            start.unsure
              ? html`<p class="box-notice" role="status">
                  May not have started: this device was paired again. Check the
                  list before starting it again.
                </p>`
              : nothing
          }
          ${m.online ? nothing : html`<p class="box-notice">Needs a live connection</p>`}
          <form
            class="composer new-composer"
            @submit=${(event: Event) => {
              event.preventDefault();
              this.submit();
            }}
          >
            <textarea
              class="field"
              aria-label="Message"
              placeholder="What should it do?"
              rows="2"
              enterkeyhint="enter"
              .value=${live(text)}
              ?readonly=${start.waiting}
              @input=${(event: Event) => {
                const { value } = event.target as HTMLTextAreaElement;
                m.setDraft(value);
                if (!value) start.forget(m);
              }}
              @keydown=${(event: KeyboardEvent) => {
                if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
                  event.preventDefault();
                  this.submit();
                }
              }}
            ></textarea>
            <select
              class="pick"
              aria-label="Harness and model"
              ?disabled=${start.waiting || !options.length}
              @change=${(event: Event) => {
                const chosen =
                  options[(event.target as HTMLSelectElement).selectedIndex]!;
                start.choose(m, {
                  harness: chosen.harness,
                  model: chosen.model,
                });
              }}
            >
              ${options.map(
                (o) =>
                  html`<option
                    ?selected=${o.harness === pick?.harness && o.model === pick.model}
                  >
                    ${o.label}
                  </option>`,
              )}
            </select>
            <button
              type="submit"
              class="btn btn-primary"
              data-once
              title="Start (Ctrl+Enter)"
              ?disabled=${!start.ready(m, text)}
            >
              ${start.waiting && m.online ? html`<span class="spinner"></span>Starting…` : "Start"}
            </button>
          </form>
        </div>
      </div>
      ${
        this.folder
          ? html`<hub-folder-sheet
              .model=${m}
              .targets=${targets}
              .box=${targets.find((t) => t === place?.box) ?? targets[0]!}
              @close=${async () => {
                this.folder = false;
                await this.updateComplete;
                this.querySelector("textarea")?.focus();
              }}
              @place=${(event: CustomEvent<Place>) => {
                this.typed = event.detail;
                start.choose(m, { place: event.detail });
              }}
            ></hub-folder-sheet>`
          : nothing
      }
    </section>`;
  }
}
/** Whether there's anywhere to start an agent. */
export const canStartAgents = (model: HubStore) =>
  !model.boxSupport?.off && model.boxes.some((b) => picks(model, b).length > 0);
declare global {
  interface HTMLElementTagNameMap {
    "hub-new-agent": HubNewAgent;
  }
}
