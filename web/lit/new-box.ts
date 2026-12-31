import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { boxLimits, encodedBytes } from "../shared/box-budget.ts";
import { boxWarnings } from "../shared/box-status.ts";
import {
  mountTrouble,
  nested,
  nestedWords,
  type HubMountPicker,
} from "./bind-mounts.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** A name and harnesses, then Create box (app-boxes-buttons-ux.md §2). */
@customElement("hub-new-box")
export class HubNewBox extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  private appeared: number | undefined;
  @state() private accessor picking = false;
  /** The hub is looking at the folder that was picked. */
  @state() private accessor checking = false;
  @state() private accessor pickWrong = "";
  /** Counts the pickers left: an answer for one of them changes nothing. */
  private left = 0;
  /** A folder is only looked at here: it's mounted with Create box. */
  private async pick(path: string, write: boolean) {
    const m = this.model;
    const mine = this.left;
    this.checking = true;
    this.pickWrong = "";
    const reply = await m.askRequest({
      t: "box.bindMounts.add",
      id: m.id(),
      path,
      ...(write ? { write: true as const } : {}),
    });
    // Back was pressed meanwhile, or the sheet is gone, by the browser's Back too.
    if (mine !== this.left || !this.isConnected) return;
    this.checking = false;
    if (reply?.t !== "ok") {
      this.pickWrong = mountTrouble(m, reply);
      return;
    }
    const at = reply.path ?? path;
    // The hub only looked at this one folder: the list is here until Create box.
    const other = m.boxCreate.mounts.find((x) => nested(x.path, at));
    if (other) {
      this.pickWrong = nestedWords(at, other.path);
      return;
    }
    m.boxCreate.mount({
      path: at,
      ...(write ? { write: true as const } : {}),
      ...(reply.keys?.length ? { keys: reply.keys } : {}),
    });
    await this.leavePicker();
  }
  private async leavePicker() {
    this.left++;
    this.picking = this.checking = false;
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
  protected updated() {
    // The box is in the list: nothing more to wait for here.
    this.appeared ??= this.model.boxCreate.appeared;
    if (this.model.boxCreate.appeared !== this.appeared) this.close();
  }
  protected render() {
    const m = this.model;
    const off = m.boxSupport?.off;
    const title = html`<h2>New box</h2>`;
    if (off)
      return this.sheet(
        "New box",
        html`${title}
          <p>Boxes are off: ${off}</p>`,
      );
    const create = m.boxCreate;
    // Its choices are fixed from the press until the hub answers: they go with its key.
    const waiting = !!create.waiting;
    const fixed = waiting || create.saving;
    const listed = create.offered(m);
    const picked = create.picked(m);
    // A retry can name harnesses the hub no longer offers for a new box.
    const logins = picked.map(
      (kind) =>
        m.boxSupport?.harnesses.find((h) => h.kind === kind)?.name ?? kind,
    );
    const label = create.label;
    const long = encodedBytes(label.trim()) - 2 > boxLimits.label;
    const mounts = create.mounts;
    if (this.picking)
      return this.sheet(
        "Add folder",
        html`<h2>Add folder</h2>
          <hub-mount-picker
            .model=${m}
            .have=${mounts.map((x) => x.path)}
            .last=${mounts.at(-1)?.path ?? ""}
            .wrong=${this.pickWrong}
            .busy=${this.checking}
            @pick=${(event: CustomEvent<{ path: string; write: boolean }>) =>
              void this.pick(event.detail.path, event.detail.write)}
          ></hub-mount-picker>`,
      );
    // Why a folder isn't taken stands on its row, where there is one.
    const refusal = create.folderRefusal;
    const why = refusal && mountTrouble(m, refusal);
    const at = refusal?.t === "err" ? refusal.detail?.folder : undefined;
    const onRow = mounts.some((x) => x.path === at);
    return this.sheet(
      "New box",
      html`${title}
        <form
          class="new-box-form"
          @submit=${(event: Event) => {
            event.preventDefault();
            if (!long) void create.press(m);
          }}
        >
          ${m.boxes.some((b) => !b.kind) ? nothing : html`<p class="muted">A box is a separate place on the hub's computer where agents work.</p>`}
          <label class="label" for="box-name">Name</label>
          <input
            id="box-name"
            autocomplete="off"
            .value=${live(label)}
            ?disabled=${fixed}
            @input=${(event: Event) => create.type((event.target as HTMLInputElement).value)}
          />
          ${long ? html`<p>That name is too long.</p>` : nothing}
          ${
            // With only one there's nothing to choose.
            listed.length < 2
              ? nothing
              : html`<fieldset class="box-harnesses" ?disabled=${fixed}>
                  <legend class="sr-only">Harnesses</legend>
                  ${listed.map(
                    (h) =>
                      html`<label class="setting-row"
                        ><input
                          type="checkbox"
                          .checked=${live(picked.includes(h.kind))}
                          @change=${(event: Event) => create.pick(m, h.kind, (event.target as HTMLInputElement).checked)}
                        /><span>${h.name}</span></label
                      >`,
                  )}
                </fieldset>`
          }
          ${!listed.length ? html`<p>The hub can't start any agents in a box.</p>` : nothing}
          ${
            logins.length
              ? html`<p>
                  ${boxWarnings.create(
                    logins,
                    m.boxes.some((b) => !b.kind),
                  )}
                </p>`
              : nothing
          }
          ${m.boxSupport?.delete ? nothing : html`<p>A box can't be deleted yet.</p>`}
          ${
            m.boxSupport?.bindMounts
              ? html`<h3 class="folder-h">Bind-mounted folders</h3>
                  <hub-mount-list
                    brief
                    .mounts=${mounts}
                    .words=${new Map(why && onRow ? [[at!, why]] : [])}
                    .disabled=${fixed || !m.online}
                    @mount-write=${(
                      event: CustomEvent<{ path: string; write: boolean }>,
                    ) => {
                      const { path, write } = event.detail;
                      const { write: _, ...rest } = mounts.find(
                        (x) => x.path === path,
                      )!;
                      create.mount(write ? { ...rest, write } : rest);
                    }}
                    @mount-remove=${(event: CustomEvent<string>) => create.unmount(event.detail)}
                    @mount-add=${() => (this.picking = true)}
                  ></hub-mount-list>`
              : nothing
          }
          <div class="new-box-foot">
            ${create.failure ? html`<p role="alert">${create.failure}</p>` : nothing}
            ${why && !onRow ? html`<p role="alert">${why}</p>` : nothing}
            ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
            <button
              class="btn btn-primary box-sheet-act"
              type="submit"
              data-once
              ?disabled=${!m.online || waiting || long || !label.trim() || !picked.length}
            >
              ${waiting && m.online ? html`<span class="spinner"></span>Creating…` : "Create box"}
            </button>
          </div>
        </form>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-new-box": HubNewBox;
  }
}
