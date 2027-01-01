import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { SignalWatcher } from "@lit-labs/signals";
import { attachmentName } from "../shared/files.ts";
import type { Box } from "../shared/protocol.ts";
import { startsItself } from "../shared/box-status.ts";
import {
  notThere,
  picks,
  firstPlace,
  mountedFrom,
  notMounted,
  recentPlaces,
  samePlace,
  shownFolder,
  takesAgents,
  takingBoxes,
  tooLong,
  type Place,
  newAgent,
  newDraft,
} from "./agent-start.ts";
import { mountLine } from "./bind-mounts.ts";
import { startFiles, startFilesHint } from "./box-files.ts";
import { boxName, boxNote, boxOffer, stoppedNote } from "./boxes.ts";
import { dropOverlay, startAttach, startTray } from "./attachment-controls.ts";
import { asksPicker } from "./composer-line.ts";
import "./folder-sheet.ts";
import { icon } from "./icons.ts";
import { modelButton, unnamedModel } from "./model-picker.ts";
import { startRefused, type Refusal } from "./start-refused.ts";
import { reportOf, reports } from "./harness.ts";
import type { HubStore } from "./model.ts";
import { atDesk, cameByItself, enterToSend } from "./enter.ts";

/** An empty conversation that says where its agent starts (app-start-agent-ux.md §1–3). */
@customElement("hub-new-agent")
export class HubNewAgent extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor back!: () => void;
  @property({ attribute: false }) accessor close!: () => void;
  /** Files are dragged over the page. */
  @property({ attribute: false }) accessor dragging = false;
  /** The box that "Another folder" was opened on, while it's open. It's the sheet's from then
   * on, whatever becomes of the ticked one. */
  @state() private accessor folder: string | undefined;
  @state() private accessor choosing = false;
  /** Said until the next Start: the one given up may have happened. */
  @state() private accessor gaveUp = false;
  /** This visit's rows, kept once the hub has said what there is. */
  private rows: Place[] = [];
  private held = false;
  protected createRenderRoot() {
    return this;
  }
  private startButton: HTMLButtonElement | undefined;
  private ticked = "";
  /** The remembered places have been looked over, once what there is was known. */
  private looked = false;
  /** How much of the list lay from the top of the screenful to its end, before a render. */
  private rest: number | undefined;
  @state() private accessor longRefusal: Refusal | undefined;
  private resized = new ResizeObserver(() => {
    this.reveal();
    this.fitRefusal();
  });
  // If the words outgrow the space above the message, use the sticky
  // notices above the places for this refusal, even after a resize.
  private fitRefusal() {
    const line = this.querySelector('.start-notes [role="alert"]');
    if (line && line.scrollHeight > line.clientHeight)
      this.longRefusal = this.model.agentStart.refusal;
  }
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
  /** Whose models were asked for. */
  private asked: string | undefined;
  protected willUpdate() {
    // A new list comes with opening this, with another harness, and after a lost connection.
    // Nothing here waits for it.
    const harness = this.model.online
      ? this.model.agentStart.pick(this.model)?.harness
      : undefined;
    if (harness && harness !== this.asked)
      void this.model.modelLists.ask(this.model, harness);
    this.asked = harness;
    if (!this.looked && this.model.ready && !this.model.agentStart.held) {
      this.looked = true;
      this.model.agentStart.forgetDead(this.model);
    }
    const list = this.querySelector(".places");
    this.rest = list ? list.scrollHeight - list.scrollTop : undefined;
  }
  protected updated() {
    // Rows rest on the dock and notices stand above them, so this keeps every row where it was,
    // in browsers that don't anchor the scroll themselves too.
    const list = this.querySelector(".places")!;
    if (this.rest !== undefined) list.scrollTop = list.scrollHeight - this.rest;
    // From then on it's as if the user had picked it.
    const first = !this.model.agentStart.choice.place && firstPlace(this.model);
    if (first) {
      this.model.agentStart.assume(this.model, { place: first });
      this.requestUpdate(); // a signal set during an update asks for none
    }
    const ticked = JSON.stringify(this.model.agentStart.place(this.model));
    // A keyboard press loses focus when Start box is disabled. Return it only
    // once the button goes away, and only if the user hasn't moved on.
    const button = this.startButton;
    if (button && (!button.isConnected || !button.disabled)) {
      this.startButton = undefined;
      if (
        !button.isConnected &&
        ticked === this.ticked &&
        document.activeElement === document.body
      ) {
        const field = this.querySelector("textarea")!;
        field.focus();
        cameByItself(field);
      }
    }
    if (ticked !== this.ticked) this.reveal();
    this.ticked = ticked;
    this.fitRefusal();
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.resized.disconnect();
    // They were said of this visit's words.
    this.model.agentStart.leaveBehind(0);
    this.model.agentStart.keepDraft(false);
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
  /** A place that turns up meanwhile waits for the next visit, so that no row moves under the
   * finger. What the user typed or ticked goes on top, where it moves nothing below. */
  private listed() {
    const m = this.model;
    const { place, typed } = m.agentStart.choice;
    if (!this.held) {
      this.rows = recentPlaces(m);
      this.held = m.ready && this.rows.length > 0;
    }
    for (const own of [place, typed])
      if (own && !this.rows.some((p) => samePlace(p, own)))
        this.rows = [own, ...this.rows];
    return this.rows.filter((p) =>
      m.boxes.some((b) => b.box === p.box && b.phase !== "deleting"),
    );
  }
  private submit() {
    const { agentStart, draft } = this.model;
    // Where there's a button for it, `/model` alone opens the picker and starts nothing.
    if (this.pickerAsked(agentStart.text ?? draft)) {
      this.choosing = true;
      this.model.setDraft("");
      return;
    }
    if (agentStart.ready(this.model, draft)) this.gaveUp = false;
    void agentStart.press(this.model, draft);
  }
  private pickerAsked(text: string) {
    const start = this.model.agentStart;
    return (
      !start.waiting && !start.saving && this.hasModel() && asksPicker(text)
    );
  }
  /** Whether there's a model to pick: where nothing can be started there's none to speak of.
   * The pick stays. */
  private hasModel() {
    const m = this.model;
    const start = m.agentStart;
    const box = m.boxes.find((b) => b.box === start.place(m)?.box);
    return (
      !!start.pick(m) &&
      (!box || picks(m, box).length > 0) &&
      start.takesModels(m)
    );
  }
  private placeNote(box: Box) {
    return takesAgents(this.model, box)
      ? ""
      : boxNote(box, !!this.model.boxSupport?.off);
  }
  private placeRow(place: Place) {
    const m = this.model;
    const box = m.boxes.find((b) => b.box === place.box)!;
    const host = box.kind === "host";
    const ticked = m.agentStart.place(m);
    const on = ticked?.box === place.box && ticked.folder === place.folder;
    const from = mountedFrom(box, place.folder);
    const name =
      from === "~"
        ? "Home"
        : ((from ?? place.folder).split("/").filter(Boolean).at(-1) ??
          (host ? "Home" : box.label));
    // Why it takes no agent now, as its heading says it.
    const note = this.placeNote(box);
    return html`<button
      type="button"
      class="place"
      aria-pressed=${on}
      ?disabled=${m.agentStart.held}
      @click=${() => m.agentStart.choose(m, { place })}
    >
      ${icon(host ? "host" : "box")}
      <span class="place-name"><bdi>${attachmentName(name)}</bdi></span>
      <span class="place-where"
        >${boxName(box)} ·
        ${from ? "mounted from " : notMounted(box, place.folder) ? "not mounted · " : nothing}<bdi>${attachmentName(from ?? shownFolder(place.folder))}</bdi>${note ? ` · ${note}` : ""}</span
      >
      <span class="place-tick" aria-hidden="true">${on ? "✓" : ""}</span>
    </button>`;
  }
  private noAnswer() {
    const m = this.model;
    return html`<div class="box-notice start-stalled" role="alert">
      <p>No answer. The agent may have started; look in the list.</p>
      <button
        type="button"
        class="btn"
        data-once
        ?disabled=${!m.online || !!m.boxSupport?.off}
        @click=${() => void m.agentStart.retry(m)}
      >
        Try again
      </button>
      <button
        type="button"
        class="text-button"
        data-once
        @click=${() => {
          m.agentStart.giveUp(m);
          this.gaveUp = true;
        }}
      >
        Give up
      </button>
    </div>`;
  }
  protected render() {
    const m = this.model;
    const start = m.agentStart;
    const place = start.place(m);
    const box = m.boxes.find((b) => b.box === place?.box);
    const selected = box?.kind === "host" ? undefined : box;
    const pick = start.pick(m);
    const harnesses = start.choices(m);
    // Said where "Choose where it should run." stands. What any box and harness would have said
    // there is in it unseen, so that nothing moves as the words come and go.
    const refused = notThere(m, box, pick?.harness, pick?.label);
    const stopped =
      !refused &&
      selected &&
      boxOffer(selected, !!m.boxSupport?.off)?.press === "start"
        ? selected
        : undefined;
    const refusal =
      !stopped && start.refusal
        ? startRefused(m, start.refusal, (place) =>
            start.choose(m, { place, typed: place }),
          )
        : nothing;
    // The box home warning has a path and can offer a button. It needs
    // more room than the note above the message without moving a place.
    const abovePlaces =
      start.refusal?.detail?.why === "box_home" ||
      this.longRefusal === start.refusal;
    const boxLine = (b: Box) =>
      html`${icon("box")}<span
          ><b>Box <bdi>${b.label}</bdi>.</b> ${
            this.placeNote(b) ||
            ["It has its own files and can use the internet.", mountLine(m, b)]
              .filter(Boolean)
              .join(" ")
          }</span
        >`;
    // Room for the longer lines of the other boxes, so that a tap doesn't move the places.
    const otherLines = m.boxes.filter(
      (b) => b !== selected && b.kind !== "host" && mountLine(m, b),
    );
    // One note for Host, and a longer one where a harness that can be picked runs what's in the
    // folder.
    const runsFolder = reports(m).filter(
      (h) =>
        h.folderPrograms &&
        h.places?.includes("host") &&
        harnesses.some(({ harness }) => harness === h.kind),
    );
    const runs = runsFolder.some((h) => h.kind === pick?.harness);
    const room = new Set(
      harnesses.flatMap(({ harness, label }) =>
        m.boxes.map((b) => notThere(m, b, harness, label)),
      ),
    );
    room.delete(refused);
    room.delete("");
    // Where nothing can be started, there's no model to speak of. The pick stays.
    const startable = !box || picks(m, box).length > 0;
    const uses = start.uses(m);
    const unnamed = unnamedModel(reportOf(m, pick?.harness), pick?.label ?? "");
    const chosen = start.offered(m)?.find((c) => c.value === uses.model);
    // One that isn't in the list keeps the name it was picked by.
    const named = chosen?.name ?? uses.modelName ?? uses.model;
    const effort = uses.effort ?? chosen?.defaultEffort;
    const text = start.text ?? m.draft;
    const stalled = start.stalled(m);
    const targets = takingBoxes(m).map((b) => b.box);
    const { held } = start;
    // What keeps the agent from starting at all goes before what's wrong with its files.
    const why = refused
      ? undefined
      : (start.commandTrouble(m, text)?.hint ?? startFilesHint(m, text));
    const tray = startTray(m, held);
    const offer = startFiles(m);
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
        <button
          class="icon-btn page-close"
          aria-label="Close new agent"
          title="Close"
          @click=${this.close}
        >
          ${icon("close")}
        </button>
      </header>
      <div
        class="places"
        @mousedown=${
          // A tap on a place leaves the cursor in the message, and a phone's keyboard up.
          (event: Event) => event.preventDefault()
        }
      >
        <div class="places-list" role="group" aria-labelledby="where">
          <div class="places-notes">
            ${abovePlaces ? refusal : nothing}
            ${
              start.filesLeft
                ? html`<p class="box-notice" role="status">
                    ${
                      start.filesLeft === 1
                        ? "1 file wasn't taken along. Attach it again once the agent has started."
                        : `${start.filesLeft} files weren't taken along. Attach them again once the agent has started.`
                    }
                  </p>`
                : nothing
            }
            ${
              start.draftKept &&
              (m.draft.trim() || m.boxFiles.of(newDraft).length)
                ? html`<p class="box-notice" role="status">
                    Your draft was kept. The failed agent's message is still in
                    its conversation.
                  </p>`
                : nothing
            }
            ${stopped && m.boxAsks.failure(stopped) ? html`<p class="box-notice" role="alert">${m.boxAsks.failure(stopped)}</p>` : nothing}
            ${tooLong(text.trim()) ? html`<p class="box-notice">That message is too long.</p>` : nothing}
            ${
              start.unsure
                ? html`<p class="box-notice" role="status">
                    May not have started: this device was paired again. Check
                    the list before starting it again.
                  </p>`
                : nothing
            }
            ${stalled ? this.noAnswer() : nothing}
            ${
              this.gaveUp
                ? html`<p class="box-notice" role="alert">
                    The agent may have started; look in the list.
                  </p>`
                : nothing
            }
            ${
              m.boxes.some(startsItself)
                ? html`<p class="box-notice">
                    Host stopped. It starts again with the next agent.
                  </p>`
                : nothing
            }
            ${m.online ? nothing : html`<p class="box-notice">Needs a live connection</p>`}
          </div>
          <h2 class="places-h" id="where">Where</h2>
          ${this.listed().map((p) => this.placeRow(p))}
          <button
            type="button"
            class="place place--more"
            ?disabled=${held || !targets.length}
            @click=${() =>
              (this.folder =
                targets.find((t) => t === place?.box) ?? targets[0])}
          >
            ${icon("folder")}<span class="place-name">Another folder…</span>
          </button>
        </div>
      </div>
      <div class="dock">
        <div class="dock-inner">
          <div class="start-notes">
            ${abovePlaces ? nothing : refusal}
            <p class="host-note" aria-live="polite">
              ${
                // Reserve room for the notes so a tap doesn't move the places.
                m.boxes.some((b) => b.kind === "host")
                  ? (runsFolder.length ? [false, true] : [false]).map(
                      (longer) =>
                        html`<span
                          ?data-unsaid=${box?.kind !== "host" || !!refused || longer !== runs}
                          >${icon("host")}<span
                            ><b>Host.</b> It can do anything you can, without
                            asking.${
                              longer
                                ? " Only use folders you trust: their files can run commands and send your messages and login elsewhere."
                                : nothing
                            }</span
                          ></span
                        >`,
                    )
                  : nothing
              }
              ${
                m.boxes.some((b) => b.kind !== "host")
                  ? html`<span
                      class="box-note"
                      ?data-unsaid=${!!refused || !selected || !!stopped || !!why}
                      >${
                        selected
                          ? boxLine(selected)
                          : html`${icon("box")}<span
                                >It has its own files and can use the
                                internet.</span
                              >`
                      }</span
                    >`
                  : nothing
              }
              ${otherLines.map((b) => html`<span data-unsaid>${boxLine(b)}</span>`)}
              ${
                stopped
                  ? html`<span
                      >${icon("box")}<span
                        >Box
                        <bdi>${stopped.label}</bdi>
                        ${stoppedNote(stopped)}</span
                      >
                      <button
                        type="button"
                        class="btn"
                        data-once
                        ?disabled=${held || !m.online || !!m.boxAsks.pending(stopped)}
                        @mousedown=${(event: Event) => event.preventDefault()}
                        @click=${(event: MouseEvent) => {
                          if (!event.detail && atDesk())
                            this.startButton =
                              event.currentTarget as HTMLButtonElement;
                          void m.boxAsks.send(m, stopped, "start");
                        }}
                      >
                        Start box
                      </button></span
                    >`
                  : nothing
              }
              <span ?data-unsaid=${!!place || !!refused}
                >Choose where it should run.</span
              >
              ${selected && tray === nothing && offer.why ? html`<span data-unsaid>${offer.why}</span>` : nothing}
              ${[...room].map((words) => html`<span data-unsaid>${words}</span>`)}
              <span
                ?data-unsaid=${!refused}
                role="status"
                data-testid="start-refusal"
                >${refused}</span
              >
            </p>
            ${
              // Its room is there as long as the files are: no place moves as the words change.
              why || tray !== nothing
                ? html`<p
                    class=${`start-why ${selected && !stopped ? "start-why--box" : ""}`}
                    role="status"
                    data-testid="start-why"
                  >
                    ${why ?? ""}
                  </p>`
                : nothing
            }
          </div>
          <form
            class="composer new-composer"
            @submit=${(event: Event) => {
              event.preventDefault();
              this.submit();
            }}
          >
            ${tray}
            <textarea
              class="field"
              aria-label="Message"
              placeholder="What should it do?"
              rows="2"
              enterkeyhint="enter"
              .value=${live(text)}
              ?readonly=${held}
              @input=${(event: Event) => {
                const { value } = event.target as HTMLTextAreaElement;
                m.setDraft(value);
              }}
              @keydown=${(event: KeyboardEvent) =>
                enterToSend(event, () => this.submit())}
            ></textarea>
            ${startAttach(m, held)}
            ${
              harnesses.length > 1
                ? html`<select
                    class="pick"
                    aria-label="Harness"
                    ?disabled=${held}
                    @change=${(event: Event) => {
                      const { selectedIndex } =
                        event.target as HTMLSelectElement;
                      start.choose(m, {
                        harness: harnesses[selectedIndex]!.harness,
                      });
                    }}
                  >
                    ${harnesses.map(
                      (o) =>
                        // `live`: the user's own tap moves the choice too, and lit must see it.
                        html`<option
                          .selected=${live(o.harness === pick?.harness)}
                        >
                          ${o.label}
                        </option>`,
                    )}
                  </select>`
                : nothing
            }
            ${
              pick && startable && !start.takesModels(m)
                ? html`<span class="model-set"
                    >Model as set in ${pick.label}</span
                  >`
                : pick && startable
                  ? modelButton(
                      {
                        model: named ?? unnamed,
                        ...(effort ? { effort } : {}),
                      },
                      () => (this.choosing = true),
                      named ? undefined : unnamed,
                      held,
                    )
                  : nothing
            }
            <button
              type="submit"
              class="btn btn-primary"
              data-once
              title=${`Start (${atDesk() ? "Enter" : "Ctrl+Enter"})`}
              ?disabled=${!start.ready(m, text) && !this.pickerAsked(text)}
            >
              ${start.waiting && !stalled && m.online ? html`<span class="spinner"></span>Starting…` : "Start"}
            </button>
          </form>
        </div>
      </div>
      ${
        this.dragging
          ? dropOverlay(
              !offer.why,
              !offer.why ? "Drop to attach" : "Can't send files",
              offer.below,
            )
          : nothing
      }
      ${
        this.choosing
          ? html`<hub-start-picker
              .model=${m}
              @close=${() => (this.choosing = false)}
            ></hub-start-picker>`
          : nothing
      }
      ${
        this.folder !== undefined
          ? html`<hub-folder-sheet
              .model=${m}
              .targets=${targets}
              .box=${this.folder}
              .ticked=${place && targets.includes(place.box) ? place.folder : ""}
              .places=${this.listed()}
              @close=${async () => {
                this.folder = undefined;
                await this.updateComplete;
                this.querySelector("textarea")?.focus();
              }}
              @place=${(event: CustomEvent<Place>) =>
                start.choose(m, {
                  place: event.detail,
                  typed: event.detail,
                })}
            ></hub-folder-sheet>`
          : nothing
      }
    </section>`;
  }
}
/** Nothing has run yet, and an agent can be started now or soon: the empty screens say how to
 * begin, and nothing else. With every box stopped or in trouble, their headings in the list say
 * what to press. */
export const firstAgent = (model: HubStore) =>
  model.ready &&
  !model.listed.length &&
  canStartAgents(model) &&
  model.boxes.some(
    (b) =>
      picks(model, b).length > 0 &&
      (takesAgents(model, b) ||
        (!b.reason && (b.phase === "starting" || b.router === "recovering"))),
  );
/** Off while Start would be, whatever is typed: offline, or no box takes an agent yet. */
export const firstAgentButton = (
  model: HubStore,
  navigate: (path: string) => void,
) =>
  html`<button
    class="btn btn-primary"
    ?disabled=${!model.online || !takingBoxes(model).length}
    @click=${() => navigate(newAgent)}
  >
    New agent<kbd class="hint-fine">Alt A</kbd>
  </button>`;
/** Whether there's anywhere to start an agent. */
export const canStartAgents = (model: HubStore) =>
  !model.boxSupport?.off && model.boxes.some((b) => picks(model, b).length > 0);
declare global {
  interface HTMLElementTagNameMap {
    "hub-new-agent": HubNewAgent;
  }
}
