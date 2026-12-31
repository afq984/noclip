import { html, nothing } from "lit";
import { live } from "lit/directives/live.js";
import { messagesWait, waitingNote } from "./agent-stop.ts";
import { customElement, property, state } from "lit/decorators.js";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import {
  beforeSendResumes,
  canDelete,
  boxNote,
  boxOffer,
  boxSheetWhy,
  stopWarning,
  type BoxOffer,
} from "./boxes.ts";
import { closeFirst } from "./elsewhere.ts";
import { icon } from "./icons.ts";
import { SheetElement } from "./sheet.ts";
import {
  copiesLogins,
  harnessName,
  loginTrouble,
  rereads,
} from "./box-login.ts";
import { boxWarnings } from "../shared/box-status.ts";
import { couldnt } from "./box-asks.ts";
import { harnessesToAdd, takesHarnesses } from "./box-harness.ts";
import type { BindMount } from "../shared/protocol.ts";
import {
  mountable,
  mountTrouble,
  restarts,
  type HubMountPicker,
} from "./bind-mounts.ts";

const stateOf = (box: Box) =>
  JSON.stringify([box.phase, box.router, box.reason]);
/** Whether a Start can be expected to follow a Stop: not where the box says why it waits. */
const restartable = (box: Box, offer?: BoxOffer) =>
  box.kind !== "host" &&
  box.phase === "running" &&
  offer?.press === "stop" &&
  !boxSheetWhy(box);

/** A box's actions (app-boxes-buttons-ux.md §1), and the Stop of a host that's stuck. Stop
 * is only here, so this is its confirmation. */
@customElement("hub-box-sheet")
export class HubBoxSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor box = "";
  /** A harness kind: opened from a conversation whose login was rejected, at the step that
   * copies it. */
  @property() accessor copy = "";
  /** Opened at the box's bind-mounted folders. */
  @property({ type: Boolean }) accessor folders = false;
  @state() private accessor mounting = false;
  @state() private accessor picking = false;
  /** What's being asked of a folder, by its path: the access chosen, if that's what it is, and
   * the hub's row as it was then. */
  @state() private accessor asked = new Map<
    string,
    { write: boolean | undefined; row: string }
  >();
  @state() private accessor wrong = new Map<string, string>();
  @state() private accessor adding = false;
  @state() private accessor pickWrong = "";
  /** Counts the pickers left: an answer for one of them changes nothing here. */
  private left = 0;
  @state() private accessor copying = false;
  /** The ticks of the step. Unset: as it opened. */
  @state() private accessor ticked: string[] | undefined;
  /** The harness that the step on show adds. */
  @state() private accessor giving = "";
  /** The harness that's being asked for, or what went wrong with it. */
  @state() private accessor given: { kind: string; wrong?: string } | undefined;
  @state() private accessor asking = false;
  /** The step that restarts the box. */
  @state() private accessor restarting = false;
  private was = "";
  /** The box while it is as it was when the sheet opened: Start and Stop never swap in place. */
  private shown() {
    const box = this.model.boxes.find((b) => b.box === this.box);
    if (!box) return;
    this.was ||= stateOf(box);
    const offer = boxOffer(box, !!this.model.boxSupport?.off);
    const remove = canDelete(this.model, box);
    const copies = copiesLogins(this.model, box);
    // A copy goes on whatever else becomes of the box, and its sheet says what came of it.
    if (this.copying || this.copy)
      return copies ? { box, offer, remove } : undefined;
    if (this.giving)
      return takesHarnesses(this.model, box) &&
        !box.harnesses.includes(this.giving)
        ? { box, offer, remove }
        : undefined;
    if (this.restarting)
      return restartable(box, offer) ? { box, offer, remove } : undefined;
    // The folders stay whatever the box does: its state is shown with them.
    if (this.mounting)
      return mountable(this.model, box) ? { box, offer, remove } : undefined;
    if (
      this.asking
        ? remove
        : (offer ||
            remove ||
            mountable(this.model, box) ||
            takesHarnesses(this.model, box)) &&
          stateOf(box) === this.was
    )
      return { box, offer, remove };
  }
  protected willUpdate() {
    if (!this.hasUpdated && this.folders) this.mounting = true;
    // What was asked goes with the connection: the box's list then says what came of it.
    if (!this.model.online) {
      if (this.asked.size) this.asked = new Map();
      if (this.adding) void this.leavePicker();
    }
  }
  /** Asks for a folder to be mounted, or to have other access. */
  private async add(box: Box, path: string, write: boolean) {
    return this.model.askRequest({
      t: "box.bindMounts.add",
      id: this.model.id(),
      box: box.box,
      path,
      ...(write ? { write: true as const } : {}),
    });
  }
  /** A change of a row. It shows at once, and goes back with the words if the hub refuses. */
  private async change(
    box: Box,
    path: string,
    write: boolean | undefined,
    ask: () => ReturnType<HubStore["askRequest"]>,
    doing = "change",
  ) {
    const row = JSON.stringify(box.bindMounts?.find((x) => x.path === path));
    const mine = { write, row };
    this.asked = new Map(this.asked).set(path, mine);
    this.wrong = new Map([...this.wrong].filter(([p]) => p !== path));
    const reply = await ask();
    if (this.asked.get(path) !== mine) return;
    this.asked = new Map([...this.asked].filter(([p]) => p !== path));
    // A failure is said only where the hub says so. After a lost answer the list tells.
    if (reply?.t === "err" && reply.code !== "outcome_unknown")
      this.wrong = new Map(this.wrong).set(
        path,
        mountTrouble(this.model, reply, doing),
      );
  }
  private async pick(box: Box, path: string, write: boolean) {
    const mine = this.left;
    this.adding = true;
    this.pickWrong = "";
    const reply = await this.add(box, path, write);
    // Back was pressed meanwhile.
    if (mine !== this.left) return;
    this.adding = false;
    if (reply?.t === "err" && reply.code !== "outcome_unknown")
      this.pickWrong = mountTrouble(this.model, reply);
    else await this.leavePicker();
  }
  private async leavePicker() {
    this.left++;
    this.picking = this.adding = false;
    this.pickWrong = "";
    await this.updateComplete;
    this.querySelector<HTMLElement>(".mount-add")?.focus();
  }
  protected close() {
    if (this.picking) void this.leavePicker();
    else super.close();
  }
  protected escape() {
    if (!this.querySelector<HubMountPicker>("hub-mount-picker")?.closeField())
      this.close();
  }
  /** What a Stop of the box ends, and what to see to first. `why` is the box's reason. */
  private stopSays(box: Box, why = "") {
    const m = this.model;
    const agents = m.agents.filter((a) => a.box?.box === box.box);
    return html`<p>${stopWarning(box, agents)}</p>
      ${agents.some((a) => messagesWait(m, a)) ? html`<p>${waitingNote}</p>` : nothing}
      ${why ? html`<p>${why}</p>` : nothing}
      ${
        agents.some((a) => closeFirst(a))
          ? html`<p class="terminal-warning">
              Some agents are also open in a terminal. Close it first, or they
              can forget what they did meanwhile.
            </p>`
          : nothing
      }`;
  }
  /** Goes to the box's heading once the sheet has gone: what opened it goes while the box is
   * stopping. */
  private closeToHeading(box: Box) {
    this.from = document.querySelector(
      `[data-box="${CSS.escape(box.box)}"] .box-head .group-h`,
    );
    this.close();
  }
  private async showRestart() {
    this.restarting = true;
    await this.updateComplete;
    this.querySelector<HTMLElement>(".cancel")?.focus();
  }
  /** Gives the box a harness from its next start on, or takes that back. */
  private async give(box: Box, kind: string, on: boolean) {
    const m = this.model;
    const mine = { kind };
    this.given = mine;
    const reply = await m.askRequest({
      t: on ? "box.harnesses.add" : "box.harnesses.remove",
      id: m.id(),
      box: box.box,
      harness: kind,
    });
    if (this.given !== mine) return;
    // After a lost answer the box's rows tell.
    const wrong =
      reply?.t === "err" && reply.code !== "outcome_unknown"
        ? couldnt(on ? `add ${harnessName(m, kind)}` : "take it back", reply)
        : undefined;
    this.given = wrong ? { kind, wrong } : undefined;
    if (wrong) return;
    this.giving = "";
    await this.updateComplete;
    this.querySelector<HTMLElement>(".sheet-close")?.focus();
  }
  private giveStep(box: Box) {
    const m = this.model;
    const kind = this.giving;
    const name = harnessName(m, kind);
    const title = `Add ${name} to box ${box.label}?`;
    const wrong = this.given?.wrong;
    const running = !!this.given && !wrong;
    return this.sheet(
      title,
      html`<h2 class="box-sheet-title">${title}</h2>
        <p>
          ${boxWarnings.add(
            name,
            m.boxes.some((b) => b !== box && !b.kind),
          )}
        </p>
        ${wrong ? html`<p role="alert">${wrong}</p>` : nothing}
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        <div class="sheet-acts">
          <button class="btn cancel" @click=${() => this.close()}>
            Cancel
          </button>
          <button
            class="btn btn-primary"
            data-once
            ?disabled=${!m.online || running}
            @click=${() => void this.give(box, kind, true)}
          >
            ${running ? html`<span class="spinner"></span>Adding…` : `Add ${name}`}
          </button>
        </div>`,
    );
  }
  private giveRows(box: Box) {
    return harnessesToAdd(this.model, box).map(({ kind, name, next }) =>
      next
        ? html`<div class="harness-next">
              ${icon("plus")}<span>${name} · from the next start</span>
              <button
                type="button"
                class="icon-btn mount-remove"
                aria-label=${`Don't add ${name}`}
                ?disabled=${!this.model.online || (!!this.given && !this.given.wrong)}
                @click=${() => void this.give(box, kind, false)}
              >
                ${icon("close")}
              </button>
            </div>
            ${this.given?.kind === kind && this.given.wrong ? html`<p role="alert">${this.given.wrong}</p>` : nothing}`
        : html`<button
            type="button"
            class="btn btn-quiet"
            @click=${async () => {
              this.given = undefined;
              this.giving = kind;
              await this.updateComplete;
              this.querySelector<HTMLElement>(".cancel")?.focus();
            }}
          >
            ${icon("plus")}Add ${name}…
          </button>`,
    );
  }
  private restartStep(box: Box) {
    const m = this.model;
    const title = `Restart box ${box.label}?`;
    const agents = m.agents.filter((a) => a.box?.box === box.box);
    // Nothing to resume where the warning says that nothing runs.
    const idle = /^(No agents running\. )?Files stay\.$/.test(
      stopWarning(box, agents),
    );
    return this.sheet(
      title,
      html`<h2 class="box-sheet-title">${title}</h2>
        ${this.stopSays(box)}
        ${
          idle
            ? nothing
            : html`<p>
                Agents stop
                too.${beforeSendResumes(m) ? "" : " A message resumes each one."}
              </p>`
        }
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        <div class="sheet-acts">
          <button class="btn cancel" @click=${() => this.close()}>
            Cancel
          </button>
          <button
            class="btn btn-primary"
            data-once
            ?disabled=${!m.online || m.boxAsks.pending(box) === "stop"}
            @click=${() => {
              m.catchUps.cancelBox(box.box);
              void m.boxAsks.restart(m, box);
              this.closeToHeading(box);
            }}
          >
            Restart box
          </button>
        </div>`,
    );
  }
  private mountStep(box: Box, offer?: BoxOffer) {
    const stop = offer?.press === "stop";
    const restart = restartable(box, offer);
    const m = this.model;
    const mounts: BindMount[] = (box.bindMounts ?? []).map((mount) => {
      // The choice shows at once, for as long as the hub's row is what it was.
      const asked = this.asked.get(mount.path);
      const write = asked?.write;
      if (write === undefined || asked!.row !== JSON.stringify(mount))
        return mount;
      const { write: _, ...rest } = mount;
      return write ? { ...rest, write: true } : rest;
    });
    if (this.picking)
      return this.sheet(
        "Add folder",
        html`<h2>Add folder</h2>
          <hub-mount-picker
            .model=${m}
            .have=${mounts.filter((x) => x.state !== "removed").map((x) => x.path)}
            .last=${mounts.findLast((x) => x.state !== "removed")?.path ?? ""}
            .wrong=${this.pickWrong}
            .busy=${this.adding}
            @pick=${(event: CustomEvent<{ path: string; write: boolean }>) =>
              void this.pick(box, event.detail.path, event.detail.write)}
          ></hub-mount-picker>`,
      );
    const title = `Bind-mounted folders of box ${box.label}`;
    return this.sheet(
      title,
      html`<h2 class="box-sheet-title">${title}</h2>
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        <hub-mount-list
          .mounts=${mounts}
          .words=${this.wrong}
          .asked=${new Set(this.asked.keys())}
          .unsure=${[...this.asked.values()].some((x) => x.write !== undefined)}
          .disabled=${!m.online}
          @mount-write=${(
            event: CustomEvent<{ path: string; write: boolean }>,
          ) => {
            const { path, write } = event.detail;
            void this.change(box, path, write, () =>
              this.add(box, path, write),
            );
          }}
          @mount-keep=${(event: CustomEvent<BindMount>) => {
            const { path, write } = event.detail;
            void this.change(box, path, undefined, () =>
              this.add(box, path, !!write),
            );
          }}
          @mount-remove=${(event: CustomEvent<string>) => {
            const path = event.detail;
            void this.change(
              box,
              path,
              undefined,
              () =>
                m.askRequest({
                  t: "box.bindMounts.remove",
                  id: m.id(),
                  box: box.box,
                  path,
                }),
              "remove",
            );
          }}
          @mount-add=${() => (this.picking = true)}
        ></hub-mount-list>
        ${mounts.length ? html`<p class="muted">In the box they're under /host.</p>` : nothing}
        ${
          mounts.some(restarts)
            ? html`<div class="mounts-foot">
                <p>
                  ${restart ? "Restart required." : "Restart required: stop the box and start it again."}
                </p>
                ${
                  restart
                    ? html`<button
                        type="button"
                        class="btn btn-primary box-sheet-act mount-restart"
                        @click=${this.showRestart}
                      >
                        Restart box…
                      </button>`
                    : stop
                      ? html`<button
                          type="button"
                          class="btn box-sheet-act mount-stop"
                          @click=${async () => {
                            // The Stop is in the box's actions, with its warning.
                            this.mounting = false;
                            this.was = "";
                            await this.updateComplete;
                            this.querySelector<HTMLElement>(
                              ".box-sheet-act",
                            )?.focus();
                          }}
                        >
                          Stop box…
                        </button>`
                      : nothing
                }
              </div>`
            : nothing
        }`,
    );
  }
  /** The step that copies logins again, what is on its way, and what came of it. */
  private copyStep(box: Box) {
    const m = this.model;
    const ask = m.boxLogins.of(box.box);
    const kinds = this.copy ? [this.copy] : box.harnesses;
    const many = box.harnesses.length > 1;
    // Of several none is ticked for the user: each copy can log out other agents of its harness.
    const ticked =
      ask?.asked ?? this.ticked ?? (this.copy || !many ? kinds : []);
    const names = (of: string[]) => of.map((kind) => harnessName(m, kind));
    const stopped = boxOffer(box, false)?.press === "start";
    const done = ask?.done;
    const failed = ask?.asked.filter((kind) => done?.[kind] !== "copied") ?? [];
    const copied = ask?.asked.filter((kind) => done?.[kind] === "copied") ?? [];
    // Nothing can be copied into a box that has to start again first.
    const again = failed.filter((kind) => done?.[kind] !== "restart");
    const troubles = new Set(
      done ? failed.map((kind) => loginTrouble(m, box, kind, done[kind]!)) : [],
    );
    // The title covers every harness while none is ticked.
    const named = ticked.length ? ticked : kinds;
    // Only a recorded success tells us a copy has happened, including after a reload.
    const repeat = named.every((kind) => box.loginCopied?.[kind]);
    const title = `Copy login${named.length > 1 ? "s" : ""} into box ${box.label}${repeat ? " again" : ""}?`;
    const leave = () => {
      m.boxLogins.clear(box.box);
      this.close();
    };
    if (done)
      return this.sheet(
        title,
        html` ${copied.map(
          (kind) =>
            html`<p role="status">
                <strong
                  >${harnessName(m, kind)} login copied into box
                  ${box.label}.</strong
                >
              </p>
              <p>${rereads(m, kind)}</p>`,
        )}
        ${[...troubles].map((said) => html`<p role="alert">${said}</p>`)}
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        ${
          again.length
            ? html`<div class="sheet-acts">
                <button class="btn cancel" @click=${leave}>Done</button>
                <button
                  class="btn btn-primary"
                  data-once
                  ?disabled=${!m.online}
                  @click=${() => void m.boxLogins.copy(m, box, again)}
                >
                  Try again
                </button>
              </div>`
            : html`<button class="btn box-sheet-act" @click=${leave}>
                Done
              </button>`
        }`,
      );
    const running = !!ask;
    const others = m.boxes.some((b) => b !== box && !b.kind);
    return this.sheet(
      title,
      html`<h2 class="box-sheet-title">${title}</h2>
        <p>
          ${ticked.length ? boxWarnings.create(names(ticked), others) : boxWarnings.choose(others)}
        </p>
        <p>
          ${named.length > 1 ? "They replace those in the box, if there are any." : "It replaces the one in the box, if there is one."}
          ${ticked.length ? `This helps only if ${new Intl.ListFormat("en").format(names(ticked))} still ${ticked.length > 1 ? "work" : "works"} on Host.` : "Only copy logins that still work on Host."}
        </p>
        ${
          many
            ? html`<fieldset class="box-harnesses" ?disabled=${running}>
                <legend class="sr-only">Harnesses</legend>
                ${box.harnesses.map(
                  (kind) =>
                    html`<label class="setting-row"
                      ><input
                        type="checkbox"
                        .checked=${live(ticked.includes(kind))}
                        @change=${(event: Event) => {
                          const on = (event.target as HTMLInputElement).checked;
                          this.ticked = box.harnesses.filter((k) =>
                            k === kind ? on : ticked.includes(k),
                          );
                        }}
                      /><span>${harnessName(m, kind)}</span></label
                    >`,
                )}
              </fieldset>`
            : nothing
        }
        ${stopped ? html`<p>Start the box to copy logins.</p>` : nothing}
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        <div class="sheet-acts">
          <button class="btn cancel" @click=${() => this.close()}>
            Cancel
          </button>
          <button
            class="btn btn-primary"
            data-once
            ?disabled=${!m.online || running || stopped || !ticked.length}
            @click=${() => void m.boxLogins.copy(m, box, ticked)}
          >
            ${running ? html`<span class="spinner"></span>Copying…` : `Copy login${ticked.length > 1 ? "s" : ""}`}
          </button>
        </div>`,
    );
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  protected render() {
    const shown = this.shown();
    if (!shown) return nothing;
    const { box, offer, remove } = shown;
    const m = this.model;
    if (this.copying || this.copy) return this.copyStep(box);
    if (this.giving) return this.giveStep(box);
    if (this.restarting) return this.restartStep(box);
    if (this.mounting) return this.mountStep(box, offer);
    // One removed while the box runs counts until the box stops: it's still mounted.
    const chosen = box.bindMounts?.length ?? 0;
    const foldersRow = mountable(m, box)
      ? html`<button
          type="button"
          class="btn btn-quiet"
          @click=${async () => {
            this.mounting = true;
            await this.updateComplete;
            this.querySelector<HTMLElement>(".sheet-close")?.focus();
          }}
        >
          ${icon("folder")}Bind-mounted folders · ${chosen || "None"}
        </button>`
      : nothing;
    // Off, with why, for a box that isn't running.
    const off = offer?.press === "start";
    const repeat = box.harnesses.every((kind) => box.loginCopied?.[kind]);
    const copyRow = copiesLogins(m, box)
      ? html`<button
            type="button"
            class="btn btn-quiet"
            ?disabled=${off}
            @click=${async () => {
              // The box may have started again while this app was away.
              m.boxLogins.forgetRestart(box.box);
              this.copying = true;
              await this.updateComplete;
              this.querySelector<HTMLElement>(
                ".cancel, .box-sheet-act",
              )?.focus();
            }}
          >
            ${icon("copy")}${`Copy login${box.harnesses.length > 1 ? "s" : ""}${repeat ? " again" : ""}…`}
          </button>
          ${off ? html`<p>Start the box to copy logins.</p>` : nothing}`
      : nothing;
    const restartRow = restartable(box, offer)
      ? html`<button
          type="button"
          class="btn btn-quiet"
          @click=${this.showRestart}
        >
          ${icon("refresh")}Restart box…
        </button>`
      : nothing;
    const giveRows = this.giveRows(box);
    const rows =
      foldersRow === nothing &&
      copyRow === nothing &&
      !giveRows.length &&
      restartRow === nothing
        ? nothing
        : html`<div class="sheet-changes">
            ${foldersRow}${copyRow}${giveRows}${restartRow}
          </div>`;
    const button = html`<button
      class="btn ${this.asking ? "" : "btn-quiet "}delete-box"
      data-once
      ?disabled=${!m.online}
      @click=${async () => {
        if (this.asking) {
          void m.boxAsks.remove(m, box);
          this.close();
        } else {
          this.asking = true;
          await this.updateComplete;
          this.querySelector<HTMLElement>(".cancel")?.focus();
        }
      }}
    >
      ${this.asking ? "Delete box" : "Delete box…"}
    </button>`;
    if (this.asking) {
      const title = `Delete box ${box.label}?`;
      const agents = m.agents.filter((a) => a.box?.box === box.box);
      const names = agents.map((a) => a.label || a.name).join(", ");
      const warning = stopWarning(box, agents, true);
      return this.sheet(
        title,
        html`<h2 class="box-sheet-title">${title}</h2>
          ${m.boxes.some((b) => b !== box && b.label === box.label) ? html`<p>${names ? "Its agents: " + names : "It has no agents."}</p>` : nothing}
          ${warning ? html`<p>${warning}</p>` : nothing}
          <p>
            Its files, its agents and their conversations are deleted, and any
            logins copied into it. They can't be brought back.
          </p>
          ${agents.some((a) => messagesWait(m, a)) ? html`<p>Messages that haven't gone in are deleted too.</p>` : nothing}
          <p class="muted">Nothing on Host is deleted.</p>
          ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
          <div class="sheet-acts">
            <button class="btn cancel" @click=${() => this.close()}>
              Cancel
            </button>
            ${button}
          </div>`,
      );
    }
    const deletion = remove
      ? html`<div class="sheet-end">${button}</div>`
      : nothing;
    if (!offer)
      return this.sheet(
        `Box ${box.label}`,
        html`<h2 class="box-sheet-title">${box.label} · ${boxNote(box)}</h2>
          ${foldersRow === nothing && !giveRows.length ? nothing : html`<div class="sheet-changes">${foldersRow}${giveRows}</div>`}
          ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}${deletion}`,
      );
    const pending = m.online ? m.boxAsks.pending(box) : undefined;
    const why = boxSheetWhy(box);
    const host = box.kind === "host";
    return this.sheet(
      host ? "Host" : `Box ${box.label}`,
      html`<h2 class="box-sheet-title">
          ${host ? "Host" : box.label} · ${boxNote(box) || "Running"}
        </h2>
        ${rows}
        ${offer.press === "stop" ? this.stopSays(box, why) : why ? html`<p>${why}</p>` : nothing}
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        <button
          class="btn ${offer.press === "start" ? "btn-primary " : ""}box-sheet-act"
          data-once
          ?disabled=${!m.online || pending === "stop" || pending === offer.press}
          @click=${async () => {
            if (offer.press === "stop") m.catchUps.cancelBox(box.box);
            const sent = m.boxAsks.send(m, box, offer.press);
            if (offer.press === "stop") this.closeToHeading(box);
            await sent;
            // Said under the box's heading, which the sheet would cover.
            if (
              m.boxAsks.failure(m.boxes.find((b) => b.box === this.box) ?? box)
            )
              this.close();
          }}
        >
          ${offer.press === "stop" ? (host ? "Stop host" : "Stop box") : pending ? html`<span class="spinner"></span>Starting…` : "Start"}</button
        >${deletion}`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-box-sheet": HubBoxSheet;
  }
}
