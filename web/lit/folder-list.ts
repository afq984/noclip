import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { boxMachine } from "../shared/box-address.ts";
import { attachmentName } from "../shared/chat.ts";
import type { FolderRow, HubMessage } from "../shared/protocol.ts";
import { homeRelative, shownFolder } from "./agent-start.ts";
import { fileSize } from "./attachments.ts";
import { boxWait } from "./box-wait.ts";
import { boxName } from "./boxes.ts";
import { fileDelay, inBox } from "./host-file.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import { dayOrTime } from "./presentation.ts";

/** A folder is written here as the hub lists it: "~", "~/d" or "/data". */
const under = (folder: string, name: string) =>
  folder === "/" ? `/${name}` : `${folder}/${name}`;
/** The names of a folder's path, each with the folder it goes to. */
export function crumbs(folder: string) {
  const [first, ...names] = folder.split("/");
  let at = first || "/";
  return [
    { name: at, folder: at },
    ...names.filter(Boolean).map((name) => ({
      name,
      folder: (at = under(at, name)),
    })),
  ];
}

type Listed = {
  folder: string;
  rows: FolderRow[];
  total?: number;
  hidden: number;
  left: number;
  next?: string;
  cut?: true;
  /** With files listed, the folder as `file.open` takes it. */
  path?: string;
};
/** Why a folder couldn't be read or made, in words, and whether asking again may help. `wait`:
 * the box will answer soon. `older`: the box can't list folders at all, as it runs. */
export type Trouble = {
  words: string;
  again?: boolean;
  boxHome?: boolean;
  wait?: boolean;
  older?: boolean;
};

/** The refusals of a new folder that are about the folder around it. */
const outerRefusals = ["missing", "not_folder", "box_home", "noclip_home"];

const badName = `A name can't have "/" or a line break, and can't be "." or "..".`;
/** What keeps a name from being a new folder's, in words. */
export function nameTrouble(name: string) {
  if (name === "." || name === ".." || /[/\p{Cc}\u2028\u2029]/u.test(name))
    return badName;
  if (new TextEncoder().encode(name).length > 255)
    return "This name is too long.";
  return "";
}

/** The words for a box's listing that was refused, or wasn't answered. The line above names the
 * box, but of the box itself they name it. */
function boxTrouble(box: string, reply: HubMessage | undefined): Trouble {
  const err = reply?.t === "err" ? reply : undefined;
  if (err?.code === "box_unavailable")
    return err.detail?.reason === "restart"
      ? {
          words: `${box} was started before noclip could open its folders. Stop it and start it again once its agents are done.`,
          older: true,
        }
      : {
          words: `${box} isn't ready yet. The folder opens when it is.`,
          wait: true,
        };
  if (err?.code === "rate_limited")
    return { words: "noclip is busy with other folders.", again: true };
  return {
    words: `noclip can't read this folder: ${box} gave no usable answer`,
    again: true,
  };
}

/** The words for a refused `folder.list` or `folder.create` (tasks/file-browser.md). `choosable`
 * are the boxes that can be picked where the list stands, and `box` the name of the box whose
 * folder it is, if it isn't the host's. */
export function folderTrouble(
  model: HubStore,
  reply: HubMessage | undefined,
  asked: string,
  creating: boolean,
  choosable: readonly string[],
  box?: string,
): Trouble {
  const detail = reply?.t === "err" ? reply.detail : undefined;
  const why = detail?.reason === "folder" ? detail.why : undefined;
  const folder = attachmentName(detail?.folder ?? asked);
  switch (why) {
    case "missing":
      return { words: `No such folder: ${folder}` };
    case "not_folder":
      return { words: `Not a folder: ${folder}` };
    case "no_access":
      return {
        words: creating
          ? "noclip can't create a folder here: no access."
          : `No access to ${folder}`,
      };
    case "box_home": {
      const box = model.boxes.find((b) => b.box === detail!.box);
      return {
        words: !box
          ? "This folder belongs to a box."
          : `This folder belongs to box ${box.label}.${
              choosable.includes(box.box)
                ? " To work in it, choose that box above."
                : ""
            }`,
        boxHome: true,
      };
    }
    case "noclip_home":
      return { words: "These are noclip's own files. Choose another folder." };
    case "busy":
      return { words: "noclip is busy with other folders.", again: true };
    case "slow":
      return { words: "This folder took too long to read.", again: true };
    case "exists":
      return { words: "This name is already taken here." };
    case "bad_name":
      return { words: badName };
    case "full":
      return { words: "Couldn't create it: the disk is full." };
    default:
      // What a box's listing comes to isn't in the hub's log.
      if (box !== undefined) return boxTrouble(box, reply);
      return {
        words: creating
          ? "Couldn't create it. The hub's log says why."
          : "Couldn't read this folder. The hub's log says why.",
        // Nothing came back at all.
        ...(reply ? {} : { again: true }),
      };
  }
}

/** One folder of the host or of a box at a time: its path, and the folders in it, with `browse`
 * the files too. It goes into them, up its path or to a typed one, and on the host makes a new
 * folder. Says `at` with the folder that's shown, the one that can be used (`use`: the hub's last
 * answer was about it, and with all that was asked), and what else stands around it needs to
 * know, `moved` once the user has gone anywhere, `went` with where to,
 * and `file` with the path of a file that was pressed. */
@customElement("hub-folder-list")
export class HubFolderList extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The host's ID, or a box's. */
  @property() accessor box = "";
  /** The folder it opens on. */
  @property() accessor start = "~";
  @property({ attribute: false }) accessor choosable: string[] = [];
  /** Files are listed, and what stands around the list has "New folder". */
  @property({ type: Boolean }) accessor browse = false;
  @state() private accessor asked = "~";
  @state() private accessor listed: Listed | undefined;
  @state() private accessor trouble: Trouble | undefined;
  @state() private accessor moreTrouble: Trouble | undefined;
  @state() private accessor moreAsked = false;
  /** What's in the path field, while it stands for the path. */
  @state() private accessor typed: string | undefined;
  /** What's in the new folder's field, while it's open. */
  @state() private accessor name: string | undefined;
  @state() private accessor makeTrouble: Trouble | undefined;
  /** The new folder that's being made, until it's known how that went. `fresh`: its name wasn't
   * among the rows when it was asked for, so that its coming there tells that it was made. */
  @state() private accessor making:
    { folder: string; name: string; fresh: boolean } | undefined;
  /** A new folder whose answer didn't come, until the rows of the one around it say whether it
   * was made. */
  private sought: { folder: string; name: string } | undefined;
  private showHidden = false;
  /** The box couldn't be read, so the folder is read once it can be. */
  private away = false;
  /** How often in a row the hub has said that the box isn't ready. */
  private waits = 0;
  /** The latest read of the folder, and the one that the hub answered with all that it asked. The
   * folder can be used only while they are the same one, and the connection hasn't been gone. */
  private reading = 0;
  private answered = 0;
  /** As many rows as the folder that's being read is to have, once it's read. */
  private keep = 0;
  private creating = 0;
  private dropped = false;
  private said: string | undefined;
  /** The focus was in it as the user went, and goes back once there's something to have it. */
  private focused = false;
  protected createRenderRoot() {
    return this;
  }
  /** What stands for the rows while the hub lists the box as one that can't be read. */
  private get delay() {
    return fileDelay(this.model, boxMachine(this.box), undefined, "folder");
  }
  /** The box's name, where the folders are a box's. */
  private get boxed() {
    if (!inBox(boxMachine(this.box))) return;
    const box = this.model.boxes.find((b) => b.box === this.box);
    return box ? boxName(box) : "Box";
  }
  /** Nothing in the box can be gone to or read as it is. */
  private get shut() {
    return !!(this.delay || this.trouble?.wait || this.trouble?.older);
  }
  private refusal(reply: HubMessage | undefined, folder: string) {
    return folderTrouble(
      this.model,
      reply,
      folder,
      false,
      this.choosable,
      this.boxed,
    );
  }
  connectedCallback() {
    super.connectedCallback();
    if (this.hasUpdated) return;
    this.asked = this.start;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    // Closed: nothing that waits to be asked once more goes out.
    this.creating++;
    this.reading++;
  }
  protected firstUpdated() {
    if (this.model.online) void this.read(this.start);
    else this.dropped = true;
  }
  /** The folder that's shown, or being read. */
  get folder() {
    return this.asked;
  }
  /** Shows another folder, which history brought back, with as many rows as it had there. */
  show(folder: string, rows = 0) {
    if (folder === this.asked) return;
    this.closeField();
    void this.read(folder, undefined, rows);
  }
  /** Goes to a folder that was pressed outside the list. */
  open(folder: string) {
    this.go(folder);
  }
  /** Reads the folder that's shown anew; its rows stay until the answer is there. */
  reload() {
    this.reread(this.asked);
  }
  /** Reads the same path again from its first row, after what was shown can't be gone by any
   * more. What's on screen stays until the answer. */
  private again() {
    void this.read(
      this.asked,
      undefined,
      this.listed?.rows.length ?? this.keep,
      false,
      true,
    );
  }
  /** The hub says that the box can't be read: the rows go, the folder's later pages being no
   * better than its first, and it's read again from the start. */
  private unread(trouble: Trouble, rows: number, reading: number) {
    this.keep = rows;
    this.listed = this.moreTrouble = undefined;
    this.moreAsked = false;
    this.trouble = trouble;
    // The hub's list of boxes may never say otherwise, so it's asked, less often as time goes.
    if (trouble.wait)
      setTimeout(
        () => {
          if (reading === this.reading) this.again();
        },
        Math.min(3000 * 2 ** this.waits++, 30_000),
      );
  }
  /** Reads `folder` anew. If it's the one that's shown, as many rows as it has come again. */
  private reread(folder: string) {
    const shown = this.listed?.folder === folder ? this.listed.rows.length : 0;
    void this.read(folder, undefined, shown);
  }
  /** Opens the field for a new folder, or closes it. */
  newFolder() {
    const open = this.name !== undefined;
    this.closeField();
    if (!open) this.name = "";
  }
  /** Closes the field that's open, and reports whether there was one. */
  closeField() {
    const open = this.typed !== undefined || this.name !== undefined;
    this.typed = this.name = this.makeTrouble = this.making = undefined;
    this.sought = undefined;
    // What was asked for may still be made. Nobody waits for it here any more.
    this.creating++;
    return open;
  }
  private moved() {
    this.dispatchEvent(new CustomEvent("moved"));
  }
  private go(folder: string) {
    this.closeField();
    this.focused = this.contains(document.activeElement);
    this.moved();
    void this.read(folder);
    this.dispatchEvent(new CustomEvent("went", { detail: folder }));
  }
  private ask(folder: string, after?: string) {
    return this.model.askRequest({
      t: "folder.list",
      id: this.model.id(),
      box: this.box,
      folder: homeRelative(folder),
      ...(this.browse ? { files: true } : {}),
      ...(this.showHidden ? { hidden: true } : {}),
      ...(after === undefined ? {} : { after }),
    });
  }
  /** Reads `folder`, or with `after` the next rows of the one that's shown. `keep`: as many
   * rows as that are read, and if it's the folder that's shown they stay until then. Of a box
   * that can't be read nothing is asked. `quiet`: what's said stays until the answer is there. */
  private async read(
    folder: string,
    after?: string,
    keep = 0,
    once = false,
    quiet = false,
  ): Promise<void> {
    const reading = ++this.reading;
    this.requestUpdate();
    this.away = !!this.delay;
    if (this.away) {
      this.keep = keep;
      this.asked = folder;
      this.listed = this.trouble = this.moreTrouble = undefined;
      this.moreAsked = false;
      this.waits = 0;
      return;
    }
    if (after === undefined) {
      this.keep = keep;
      this.asked = folder;
      if (!keep || this.listed?.folder !== folder) this.listed = undefined;
      if (!quiet) this.trouble = undefined;
      this.moreTrouble = undefined;
      this.moreAsked = false;
    } else {
      this.moreAsked = true;
      this.moreTrouble = undefined;
    }
    let reply = await this.ask(folder, after);
    /** Why the pages that were to follow the first didn't all come. */
    let short: Trouble | undefined;
    // A page can have no rows and more after it. And with `keep`, as many rows as there were
    // are read, or the place among them is lost.
    while (
      reading === this.reading &&
      reply?.t === "folder.listed" &&
      reply.next !== undefined &&
      reply.rows.length < Math.max(keep, 1)
    ) {
      let more = await this.ask(folder, reply.next);
      if (more?.t === "err" && more.detail?.why === "busy") {
        await new Promise((done) => setTimeout(done, 2000));
        if (reading !== this.reading) return;
        more = await this.ask(folder, reply.next);
      }
      if (more?.t !== "folder.listed") {
        // Lost with the connection: it's read again once there is one.
        if (!more && !this.model.online) reply = undefined;
        else short = this.refusal(more, folder);
        break;
      }
      if (more.folder !== reply.folder) break;
      // A hub that doesn't move on would be asked without end.
      const stuck = more.next === reply.next;
      reply = { ...more, rows: [...reply.rows, ...more.rows] };
      if (stuck) delete reply.next;
    }
    if (reading !== this.reading) return;
    // Without a connection nothing is said of it: it's asked again once there is one.
    if (!reply && !this.model.online) return;
    const trouble =
      reply?.t === "folder.listed" ? short : this.refusal(reply, folder);
    if (trouble?.wait || trouble?.older)
      return this.unread(
        trouble,
        Math.max(keep, this.listed?.rows.length ?? 0),
        reading,
      );
    if (reply?.t === "folder.listed") {
      // The path has come to lead elsewhere since the first rows: these aren't more of them.
      if (after !== undefined && reply.folder !== this.listed!.folder)
        return this.read(folder);
      const { t: _, re: __, from: ___, rows, ...rest } = reply;
      // Rows that are there stay until all of them have come again.
      if (
        short &&
        after === undefined &&
        this.listed?.folder === reply.folder &&
        this.listed.rows.length > rows.length
      ) {
        this.moreTrouble = short;
        this.moreAsked = false;
        // Not all of the folder has come, so nothing is told of a new one in it by this.
        this.sought = undefined;
        return;
      }
      this.moreTrouble = short;
      this.trouble = undefined;
      this.waits = 0;
      if (!short) this.answered = reading;
      this.listed = {
        ...rest,
        rows: after === undefined ? rows : [...this.listed!.rows, ...rows],
      };
      this.asked = reply.folder;
      this.moreAsked = false;
      const sought = this.sought;
      if (after === undefined && sought) {
        this.sought = undefined;
        // It was made: one is taken into it, as after an answer that came. It could be an older
        // folder of the name, from a later page of rows or made by someone else; the user asked
        // for the name, and sees what's in it.
        if (
          reply.folder === sought.folder &&
          rows.some(
            (row) =>
              row.name === sought.name && !row.to && !row.file && !row.dead,
          )
        )
          this.go(under(sought.folder, sought.name));
      }
      return;
    }
    if (!once && reply?.t === "err" && reply.detail?.why === "busy") {
      await new Promise((done) => setTimeout(done, 2000));
      if (reading === this.reading) await this.read(folder, after, keep, true);
      return;
    }
    this.moreAsked = false;
    if (after !== undefined) this.moreTrouble = trouble;
    else {
      if (reply?.t === "err" && reply.detail?.folder)
        this.asked = reply.detail.folder;
      this.listed = undefined;
      this.trouble = trouble;
    }
  }
  private create() {
    const name = this.name ?? "";
    const listed = this.listed;
    if (!listed || !name || nameTrouble(name) || this.making) return;
    // A hidden name can't be missed among rows that don't show hidden ones.
    const fresh =
      (this.showHidden || !name.startsWith(".")) &&
      !listed.rows.some((row) => row.name === name);
    void this.make({ folder: listed.folder, name, fresh }, ++this.creating);
  }
  /** Asks for a new folder. The list may have left the folder around it by the time of the
   * answer: `creating` says whether anybody still waits for it. */
  private async make(
    wanted: { folder: string; name: string; fresh: boolean },
    creating: number,
    once = false,
  ): Promise<void> {
    const { folder: outer, name } = wanted;
    this.making = wanted;
    this.makeTrouble = undefined;
    const reply = await this.model.askRequest({
      t: "folder.create",
      id: this.model.id(),
      box: this.box,
      folder: homeRelative(outer),
      name,
    });
    if (creating !== this.creating) {
      // Given up, and made all the same: the rows show what is there.
      if (reply?.t === "folder.created" && this.listed?.folder === outer)
        this.reload();
      return;
    }
    if (reply?.t === "folder.created") return this.go(reply.folder);
    const why = reply?.t === "err" ? reply.detail?.why : undefined;
    // "slow" of a new folder says that nobody knows whether it was made.
    if (!reply || why === "slow") return this.lost();
    if (!once && why === "busy") {
      await new Promise((done) => setTimeout(done, 2000));
      if (creating === this.creating) await this.make(wanted, creating, true);
      return;
    }
    // What's wrong is the folder around it, which is read again to say so.
    if (why && outerRefusals.includes(why)) {
      this.closeField();
      this.reread(outer);
      return;
    }
    // "no_access" says that nothing can be written here, or that the folder is closed to us by
    // now: asking for its rows tells which.
    if (why === "no_access") {
      const rows = await this.ask(outer);
      if (creating !== this.creating) return;
      const also = rows?.t === "err" ? rows.detail?.why : undefined;
      if (also === "no_access" || (also && outerRefusals.includes(also))) {
        this.closeField();
        this.reading++;
        this.listed = undefined;
        this.trouble = this.refusal(rows, outer);
        return;
      }
    }
    this.making = undefined;
    this.makeTrouble = folderTrouble(
      this.model,
      reply,
      outer,
      true,
      this.choosable,
    );
  }
  /** The answer to a new folder didn't come. It isn't asked for again: the folder around it is
   * read, which shows whether it was made, and until then the name stays in the field. */
  private lost() {
    const { folder, name, fresh } = this.making!;
    this.creating++;
    this.making = undefined;
    this.sought = fresh ? { folder, name } : undefined;
    this.reread(folder);
  }
  protected updated(changed: Map<PropertyKey, unknown>) {
    // The box has stopped answering, or does again. What was shown is read where it was.
    if (!!this.delay !== this.away) {
      if (!this.away) this.closeField();
      void this.read(
        this.asked,
        undefined,
        this.listed?.rows.length ?? this.keep,
      );
    }
    if (!this.model.online) {
      this.dropped = true;
      // The box may have been started again since, with other folders.
      this.answered = 0;
    } else if (this.dropped) {
      this.dropped = false;
      this.moreAsked = false;
      if (this.making) this.lost();
      else this.again();
    }
    // A field is what the user asked for, so it takes the focus and the keyboard.
    const field = this.querySelector<HTMLInputElement>("input");
    if (
      (changed.has("typed") && changed.get("typed") === undefined) ||
      (changed.has("name") && changed.get("name") === undefined)
    )
      field?.focus();
    const path = this.querySelector(".folder-path");
    if (path) path.scrollLeft = path.scrollWidth;
    if (this.focused && (this.listed || this.trouble)) {
      this.focused = false;
      if (!this.contains(document.activeElement))
        this.querySelector<HTMLElement>(".folder-row, .folder-type")?.focus();
    }
    const shut = this.shut;
    const shown = shut ? undefined : this.listed?.folder;
    const rows = this.listed?.rows.length ?? 0;
    const boxHome = !!this.trouble?.boxHome || !!this.makeTrouble?.boxHome;
    const older = !!this.trouble?.older;
    const use =
      this.answered === this.reading ? this.listed?.folder : undefined;
    const said = JSON.stringify([
      shown,
      use,
      this.asked,
      boxHome,
      rows,
      shut,
      older,
    ]);
    if (said === this.said) return;
    this.said = said;
    this.dispatchEvent(
      new CustomEvent("at", {
        detail: {
          folder: shown,
          use,
          asked: this.asked,
          boxHome,
          rows,
          shut,
          older,
        },
      }),
    );
  }
  private path(online: boolean, shut: boolean) {
    if (this.typed !== undefined)
      return html`<form
        class="folder-line folder-typed"
        @submit=${(event: Event) => {
          event.preventDefault();
          if (!online || shut) return;
          // Spaces at the end stay: they can be part of a name.
          const typed = this.typed!.trimStart().replace(/(?<=.)\/+$/, "");
          this.go(shownFolder(typed));
        }}
      >
        <input
          aria-label="Path"
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
          .value=${this.typed}
          @input=${(event: Event) => (this.typed = (event.target as HTMLInputElement).value)}
        />
        <button type="submit" class="btn" ?disabled=${!online || shut}>
          Go
        </button>
      </form>`;
    const all = crumbs(this.asked);
    return html`<div class="folder-line">
      <nav class="folder-path" aria-label="Folder">
        ${all.map((crumb, i) => {
          const name = attachmentName(crumb.name);
          return html`${
            i && all[i - 1]!.name !== "/"
              ? html`<span class="folder-slash" aria-hidden="true">/</span>`
              : nothing
          }${
            i === all.length - 1
              ? html`<span aria-current="location"><bdi>${name}</bdi></span>`
              : html`<button
                  type="button"
                  class=${crumb.name === "/" ? "folder-crumb folder-root" : "folder-crumb"}
                  ?disabled=${!online}
                  @click=${() => this.go(crumb.folder)}
                >
                  <bdi>${name}</bdi>
                </button>`
          }`;
        })}
      </nav>
      ${
        this.listed && !this.browse && !this.boxed
          ? html`<button
              type="button"
              class="icon-button folder-new"
              aria-label="New folder"
              title="New folder"
              ?disabled=${!online}
              aria-expanded=${this.name !== undefined}
              @click=${() => this.newFolder()}
            >
              ${icon("folder-plus")}
            </button>`
          : nothing
      }
      <button
        type="button"
        class="icon-button folder-type"
        aria-label="Type a path"
        title="Type a path"
        ?disabled=${shut}
        @click=${() => {
          this.closeField();
          this.typed = this.asked;
        }}
      >
        ${icon("edit")}
      </button>
    </div>`;
  }
  private naming(online: boolean) {
    if (this.name === undefined || !this.listed) return nothing;
    const wrong = nameTrouble(this.name);
    const trouble = wrong ? { words: wrong } : this.makeTrouble;
    return html`<form
      class="folder-naming"
      @submit=${(event: Event) => {
        event.preventDefault();
        if (online) void this.create();
      }}
    >
      <div class="folder-name-line">
        <input
          aria-label="Name"
          placeholder="Name"
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
          .value=${this.name}
          ?readonly=${!!this.making}
          @input=${(event: Event) => {
            this.name = (event.target as HTMLInputElement).value;
            // Another name: the user doesn't wait for the last one.
            this.makeTrouble = this.sought = undefined;
          }}
        />
        <button
          type="button"
          class="text-button"
          @click=${() => this.closeField()}
        >
          Cancel
        </button>
        <button
          type="submit"
          class="btn"
          ?disabled=${!online || !this.name || !!wrong || !!this.making}
        >
          ${this.making ? html`<span class="spinner"></span>` : nothing}Create
        </button>
      </div>
      ${
        trouble
          ? html`<p class="folder-wrong" role="alert">
              ${trouble.words}
              ${
                "again" in trouble && trouble.again
                  ? html`<button
                      type="submit"
                      class="text-button"
                      ?disabled=${!online}
                    >
                      Try again
                    </button>`
                  : nothing
              }
            </p>`
          : nothing
      }
    </form>`;
  }
  private row(listed: Listed, row: FolderRow, online: boolean) {
    const name = html`<span class="folder-name"
      ><bdi>${attachmentName(row.name)}</bdi></span
    >`;
    const to = row.to
      ? html`<span class="folder-to"
          >→ <bdi>${attachmentName(row.to)}</bdi></span
        >`
      : nothing;
    // A link that leads nowhere.
    if (row.dead)
      return html`<button type="button" class="folder-row" disabled>
        ${icon("file")}${name}<span class="folder-meta">broken link</span>
      </button>`;
    if (!row.file)
      return html`<button
        type="button"
        class="folder-row"
        ?disabled=${!online}
        @click=${() => this.go(under(listed.folder, row.name))}
      >
        ${icon("folder")}${name}${to}${icon("chev-right")}
      </button>`;
    // Neither is there where the filesystem didn't answer in time.
    const meta = [
      row.size === undefined ? "" : fileSize(row.size),
      row.modified === undefined ? "" : dayOrTime(row.modified),
    ]
      .filter(Boolean)
      .join(" · ");
    return html`<button
      type="button"
      class="folder-row folder-file"
      ?disabled=${!online}
      @click=${(event: Event) =>
        this.dispatchEvent(
          new CustomEvent("file", {
            detail: {
              path: under(listed.path!, row.name),
              trigger: event.currentTarget,
            },
          }),
        )}
    >
      ${icon("file")}${name}${to}${
        meta ? html`<span class="folder-meta">${meta}</span>` : nothing
      }
    </button>`;
  }
  private rows(listed: Listed, online: boolean) {
    const count = (n: number) => n.toLocaleString("en");
    return html`<ul class="folder-rows">
        ${listed.rows.map((row) => html`<li>${this.row(listed, row, online)}</li>`)}
      </ul>
      ${
        listed.next !== undefined
          ? html`<div class="folder-note">
              <button
                type="button"
                class="text-button"
                ?disabled=${!online || this.moreAsked}
                @click=${() =>
                  // Rows that the last answer didn't bear out aren't added to: all of them, and
                  // more, are read from the first.
                  void (this.answered === this.reading
                    ? this.read(listed.folder, listed.next)
                    : this.read(
                        listed.folder,
                        undefined,
                        listed.rows.length + 1,
                      ))}
              >
                Show more
              </button>
              <span
                >${count(listed.rows.length)}${listed.total === undefined ? "" : ` of ${count(listed.total)}`}
                shown</span
              >
            </div>`
          : nothing
      }
      ${
        this.moreTrouble
          ? html`<p class="folder-wrong" role="alert">
              ${this.moreTrouble.words}
            </p>`
          : nothing
      }
      ${
        listed.hidden
          ? html`<div class="folder-note">
              <button
                type="button"
                class="text-button"
                ?disabled=${!online}
                @click=${() => {
                  this.showHidden = true;
                  void this.read(listed.folder);
                }}
              >
                ${count(listed.hidden)} hidden
              </button>
            </div>`
          : nothing
      }
      ${
        listed.left
          ? html`<p class="folder-note">
              ${count(listed.left)} not listed: noclip can't open them.
            </p>`
          : nothing
      }
      ${
        listed.cut
          ? html`<p class="folder-note">
              Too many to list. Some are missing here; ✎ takes a path.
            </p>`
          : nothing
      }
      ${
        !listed.rows.length && listed.next === undefined && !listed.cut
          ? html`<p class="folder-note">
              ${this.browse ? "Empty folder" : "No folders here."}
            </p>`
          : nothing
      }`;
  }
  protected render() {
    const { online } = this.model;
    const { delay } = this;
    const listed = delay ? undefined : this.listed;
    const trouble = delay ? undefined : this.trouble;
    return html`${this.path(online, this.shut)}${this.naming(online)}
      ${
        online
          ? nothing
          : html`<p class="folder-note" role="status">
              Needs a live connection
            </p>`
      }
      <div class="folder-body" aria-busy=${!listed && !trouble && !delay}>
        ${
          delay
            ? html`<div class="file-center folder-box">
                ${boxWait(this.model, delay, () => (this.focused = true))}
              </div>`
            : listed
              ? this.rows(listed, online)
              : trouble?.wait || trouble?.older
                ? html`<div class="file-center folder-box">
                    <p role="status">${trouble.words}</p>
                  </div>`
                : trouble
                  ? html`<p class="folder-wrong" role="alert">
                      ${trouble.words}
                      ${
                        trouble.again
                          ? html`<button
                              type="button"
                              class="text-button"
                              ?disabled=${!online}
                              @click=${() =>
                                void this.read(
                                  this.asked,
                                  undefined,
                                  this.keep,
                                )}
                            >
                              Try again
                            </button>`
                          : nothing
                      }
                    </p>`
                  : online
                    ? html`<div
                        class="folder-wait"
                        role="status"
                        aria-label="Reading the folder"
                      >
                        <span class="spinner" aria-hidden="true"></span>
                      </div>`
                    : nothing
        }
      </div>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-folder-list": HubFolderList;
  }
}
