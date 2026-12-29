import type { ChatFilter, ChatSlot } from "../shared/chat.ts";
import {
  attachmentTray,
  attachButton,
  dropOverlay,
  chatHint,
  chatSwitch,
} from "./chat-controls.ts";
import { filterBar } from "./chat-view.ts";
import type { MediaSelection } from "./viewer.ts";
import "./viewer.ts";
import { deskWidth, type FileSelection } from "./file-view.ts";
import "./pane-divider.ts";
import "./files-view.ts";
import type {
  Agent,
  AgentRef,
  Box,
  HistoryRow,
  Machine,
} from "../shared/protocol.ts";
import {
  agentKey,
  isQuiet,
  managerChainIncludes,
} from "../shared/management.ts";
import "./screen.ts";
import "./settings.ts";
import { needsYou, turnWaitsForBox } from "./agents.ts";
import {
  subagentEnded,
  subagentName,
  subagentOf,
  type Subagent,
} from "./subagent.ts";
import { subagentDock, subagentWorking } from "./subagent-view.ts";
import "./box-sheet.ts";
import "./agent-stop-sheet.ts";
import "./left-sheet.ts";
import "./rename-sheet.ts";
import {
  dropped,
  agentFiles,
  startFiles,
  pastesFiles,
  startTakesFiles,
  takesFiles,
  tooManyFiles,
} from "./box-files.ts";
import {
  changeBox,
  changeRefused,
  commentsOf,
  takesComments,
  tooManyComments,
} from "./comments.ts";
import { elsewhereStrip } from "./elsewhere.ts";
import { forTerminal } from "./terminal-sheet.ts";
import { sheetGone } from "./sheet.ts";
import {
  asShown,
  removableAgent,
  stoppableAgent,
  messagesWait,
  unfinishedWork,
} from "./agent-stop.ts";
import "./new-box.ts";
import "./new-agent.ts";
import { newAgent, shownFolder, newDraft } from "./agent-start.ts";
import { reportOf } from "./harness.ts";
import {
  resumeOffered,
  composerLine,
  sendHint,
  saysOnlyWhen,
  takesModel,
  takesStop,
  turnToStop,
  commandTrouble,
} from "./composer-line.ts";
import {
  commandHint,
  commandMenu,
  goesAlone,
  isCommand,
  menuRows,
  commandOf,
  type MenuRow,
} from "./commands.ts";
import { agentModelButton } from "./model-picker.ts";
import { canStartAgents, firstAgent, firstAgentButton } from "./new-agent.ts";
import {
  bySince,
  stateWord,
  status,
  statusWord,
  time,
} from "./presentation.ts";
import { SignalWatcher } from "@lit-labs/signals";
import {
  LitElement,
  html,
  nothing,
  type PropertyValues,
  type TemplateResult,
} from "lit";
import { customElement, state } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { icon } from "./icons.ts";
import type { Key, TranscriptEvent } from "../shared/protocol.ts";
import { consumePushOpen } from "../client/index.ts";
import { Connection } from "./connection.ts";
import "./pairing.ts";
import { echoCovered, identity, HubStore } from "./model.ts";
import { trouble as boxTrouble } from "./box-send-view.ts";
import { recallStep, spoken } from "./recall.ts";
import type { Recalled } from "./recall.ts";
import type { HubTranscript } from "./transcript.ts";
import { awayLine } from "./transcript.ts";
import { isNotice, sender } from "./event.ts";
import { inputNotice } from "./input-notice.ts";
import { HubAsk } from "./ask.ts";
import {
  backgroundCounts,
  contextSays,
  contextNear,
  boxHold,
  boxName,
  boxOf,
  conversationBoxNote,
  placeName,
  thisComputer,
  inStoppedFold,
  listOrder,
  showsStopped,
  shownStatus,
} from "./boxes.ts";
import { boxPreview } from "../shared/preview.ts";
import { isBoxTarget } from "../shared/box-address.ts";
import "./age.ts";
import "./keyboard.ts";
import { atDesk, cameByItself, enterToSend } from "./enter.ts";
import { driverShown, lostOutcome, lostTrack } from "./driver-word.ts";
import "./quote-button.ts";
import "./change-view.ts";
import "./changes-sheet.ts";
import type { ChangePlace } from "./state.ts";
import { lostTrackCard } from "./lost-track.ts";

/** Why the hub wouldn't go on with a conversation, above the field at full width. */
const needWords = (n: number, other = "") =>
  `${n} ${other}${n === 1 ? "agent needs" : "agents need"} you`;
const refusalNote = (text: string) =>
  html`<p class="continue-note" id="composer-refusal" role="alert">${text}</p>`;

/** Settings and History take the conversation's place beside the list. */
const isPage = (route: string) => route === "/settings" || route === "/history";
/** What a phone leaves out of a line, to make room beside the model's button. */
const lineEnd = ", without interrupting";
function hintWords(text: string) {
  return text.endsWith(lineEnd)
    ? html`${text.slice(0, -lineEnd.length)}<span class="hint-more"
          >${lineEnd}</span
        >`
    : text;
}

@customElement("hub-app")
export class HubApp extends SignalWatcher(LitElement) {
  private hub = new HubStore();
  private connection = new Connection(this.hub);
  @state() accessor feedbackPlaceholder = false;
  /** The command that the keys have marked in the menu, and the field as it was then: any change
   * of that takes the mark off again. */
  @state() private accessor commandAt = { field: "", name: "" };
  /** What the command menu last showed. */
  private menuShown = "";
  /** The draft whose command menu Escape closed: it stays closed while it begins with "/". */
  @state() private accessor commandsOff = "";
  @state() accessor composerFocused = false;
  @state() accessor dock: "keys" | "" = "";
  @state() accessor healthOpen = false;
  @state() accessor promptsOpen = false;
  /** What the menu has, as it opened: nothing comes, goes or moves in it under a finger. A row
   * whose time is over is disabled. */
  private menuHas = { terminal: false, stop: false, remove: false };
  /** Not known until the conversation is there. */
  private menuPrompts: TranscriptEvent[] | undefined;
  @state() accessor boxSheet = "";
  /** The harness whose login the box's sheet is opened to copy. */
  @state() private accessor boxSheetCopy = "";
  /** The box's sheet is opened at its bind-mounted folders. */
  @state() private accessor boxSheetFolders = false;
  /** Whose changes are listed in a sheet. */
  @state() private accessor changesOf:
    { box: string; agent: string } | undefined;
  /** The agent Rename was pressed for. */
  @state() accessor renaming: { m: string; term: string } | undefined;
  /** The box and agent "Stop agent…" was pressed for. */
  @state() accessor agentStop:
    { box: string; agent: string; resume?: true } | undefined;
  /** The box and agent "Continue in a terminal…" was pressed for. */
  @state() accessor terminalFor: { box: string; agent: string } | undefined;
  @state() accessor newBox = false;
  @state() accessor holdBusy = false;
  @state() accessor holdFailed = "";
  @state() private accessor managerPending: string | undefined;
  @state() private accessor managerFailed = "";
  /** Why the last Reload did nothing, where it's said beside what was pressed. */
  @state() private accessor reloadFailed = "";
  @state() accessor ctrlArmed = false;
  @state() accessor query = "";
  @state() private accessor dragFiles = false;
  @state() private accessor media: MediaSelection | undefined;
  /** Whose comments are listed in a sheet, and the chip that opened it. */
  @state() private accessor commentsFor:
    { a: Agent; chip: HTMLElement } | undefined;
  private fileShown: FileSelection | undefined;
  private width = deskWidth();
  private widthChanged = () => this.requestUpdate();
  /** At a desk a file or a change stands beside the conversation it was opened from, which stays
   * usable. */
  private get beside() {
    const { over, route } = this.hub;
    return (
      over &&
      this.width.matches &&
      (route.startsWith("/a/") || route.startsWith("/c/"))
    );
  }
  private wasBeside = false;
  /** What opened the file, and where it stood as the conversation was about to change width. */
  private held: { at: HTMLElement; top: number } | undefined;
  /** Where what opened the file stands in the transcript, while it's on screen. At the end of a
   * conversation there's nothing to hold: it stays at its end. */
  private openerPlace() {
    const at = this.fileShown?.trigger,
      transcript = this.querySelector<HubTranscript>("hub-transcript"),
      log = transcript?.querySelector("[data-testid=transcript]");
    if (!at || !log?.contains(at) || transcript!.following) return;
    const { top, bottom } = at.getBoundingClientRect(),
      seen = log.getBoundingClientRect();
    return top >= seen.top && bottom <= seen.bottom ? { at, top } : undefined;
  }
  /** The text wraps anew beside a file, and without it: the link that was pressed stays under
   * the pointer, where the transcript alone would hold its top row. */
  private holdOpener() {
    const held = this.held;
    this.held = undefined;
    const transcript = this.querySelector<HubTranscript>("hub-transcript"),
      log = transcript?.querySelector("[data-testid=transcript]");
    if (held?.at.isConnected && log)
      transcript!.scrollAt(
        log.scrollTop + held.at.getBoundingClientRect().top - held.top,
      );
  }
  /** What the file view is to show. One object for one file, or the view would read it again. */
  private fileSelection() {
    const link = this.hub.file;
    if (link && this.fileShown?.link !== link) this.fileShown = { link };
    return link && this.fileShown;
  }
  /** Where the cursor was in the message field when Settings or History was opened. */
  private typing: { agent: string; from: number; to: number } | undefined;
  /** The list's button for a page is about to take the focus from wherever it is. */
  private pagePressed = (event: Event) => {
    if (isPage(this.hub.route)) return;
    if (!(event.target as Element).closest("[data-page]")) return;
    const a = this.hub.agent,
      at = document.activeElement;
    this.typing =
      a &&
      at instanceof HTMLTextAreaElement &&
      at.matches("[data-testid=composer-input]")
        ? {
            agent: `${a.m}/${a.term}`,
            from: at.selectionStart,
            to: at.selectionEnd,
          }
        : undefined;
  };
  private composerField: HTMLTextAreaElement | null = null;
  private composerValue = "";
  private composerWidth = 0;
  private composerResize = new ResizeObserver(() => {
    const field = this.composerField;
    if (field && field.clientWidth !== this.composerWidth)
      this.resizeComposer(field);
  });
  private ctrlTimer: ReturnType<typeof setTimeout> | undefined;
  protected createRenderRoot() {
    return this;
  }
  /** Preview tabs: one tab's Reset halts the others' storage, then reloads
   * them, so none can save state from before the Reset. */
  private resets = boxPreview
    ? new BroadcastChannel("noclip-preview-reset")
    : undefined;
  connectedCallback() {
    super.connectedCallback();
    if (this.resets)
      this.resets.onmessage = (event: MessageEvent) => {
        if (event.data === "halt") this.hub.storage.halt();
        if (event.data === "reload") location.reload();
      };
    void this.connection.start().catch((e: unknown) => {
      this.hub.error = String(e);
    });
    navigator.serviceWorker?.addEventListener("message", this.pushOpen);
    window.addEventListener("pagehide", this.saveDrafts);
    window.addEventListener("keydown", this.keyboard);
    window.addEventListener("resize", this.placeMenu);
    window.addEventListener("dragover", this.strayFiles);
    window.addEventListener("drop", this.strayFiles);
    this.width.addEventListener("change", this.widthChanged);
    this.addEventListener("paste", this.paste);
    this.addEventListener("open-chat-switch", this.openChatSwitch);
    this.addEventListener("box-sheet", this.openBoxSheet);
    this.addEventListener("box-new", this.openNewBox);
    this.addEventListener("click", this.rowClicked);
    this.addEventListener("page-leave", this.leaveAsked);
    this.addEventListener("pointerdown", this.pagePressed, true);
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.composerResize.disconnect();
    this.hub.dispose();
    this.connection.dispose();
    this.resets?.close();
    navigator.serviceWorker?.removeEventListener("message", this.pushOpen);
    clearTimeout(this.ctrlTimer);
    window.removeEventListener("pagehide", this.saveDrafts);
    window.removeEventListener("keydown", this.keyboard);
    window.removeEventListener("resize", this.placeMenu);
    window.removeEventListener("dragover", this.strayFiles);
    window.removeEventListener("drop", this.strayFiles);
    this.width.removeEventListener("change", this.widthChanged);
    this.removeEventListener("paste", this.paste);
    this.removeEventListener("open-chat-switch", this.openChatSwitch);
    this.removeEventListener("box-sheet", this.openBoxSheet);
    this.removeEventListener("box-new", this.openNewBox);
    this.removeEventListener("click", this.rowClicked);
    this.removeEventListener("page-leave", this.leaveAsked);
  }
  private pushOpen = async (event: MessageEvent) => {
    if (
      boxPreview ||
      event.data?.t !== "push.open" ||
      event.data.url !== location.href
    )
      return;
    const entry = await consumePushOpen();
    if (!entry) return;
    this.hub.entryVersion++;
    this.hub.push.open(entry);
    if (this.hub.ready && this.hub.online)
      this.hub.push.reconcile(this.hub.agents);
  };
  private saveDrafts = () => {
    if (this.connection.phase === "app")
      void this.hub.storage.set("drafts", this.hub.drafts);
  };
  private keyboard = (e: KeyboardEvent) => {
    if (this.media) return;
    // Wherever the focus is: a press on a sheet's text takes it out of the sheet.
    if (e.key === "Escape" && (this.healthOpen || this.promptsOpen)) {
      // Taken: what stands beside the sheet lets this one go (file-view.ts).
      e.preventDefault();
      this.healthOpen = false;
      this.closeMenu();
      return;
    }
    if (this.hub.over && !this.beside) return;
    // What lies on top closes first: a sheet, then the words of a search.
    if (
      e.key === "Escape" &&
      (isPage(this.hub.route) ||
        this.hub.route === newAgent ||
        subagentOf(this.hub)) &&
      !e.defaultPrevented &&
      !e.isComposing &&
      !e.repeat &&
      !document.querySelector("[role=dialog]")
    ) {
      if (
        e.target instanceof HTMLInputElement &&
        e.target.type === "search" &&
        e.target.value
      )
        return;
      e.preventDefault();
      this.leavePage();
      return;
    }
    if (
      this.hub.chat.on &&
      this.hub.view === "transcript" &&
      e.altKey &&
      !(
        e.target instanceof HTMLElement &&
        e.target.closest("input,textarea,[contenteditable]")
      )
    ) {
      const filter = ({ "1": "all", "2": "chat", "3": "log" } as const)[
        e.key as "1" | "2" | "3"
      ];
      if (filter) {
        e.preventDefault();
        this.chooseFilter(filter);
        return;
      }
    }
    if ((e.ctrlKey || e.metaKey) && e.key === ".") {
      e.preventDefault();
      this.dock = "";
      this.hub.setView(this.hub.view === "screen" ? "transcript" : "screen");
      return;
    }
    if (
      e.key === "/" &&
      !(e.target as HTMLElement).closest("input, textarea, [contenteditable]")
    ) {
      e.preventDefault();
      this.querySelector<HTMLTextAreaElement>(
        "[data-testid=composer-input]",
      )?.focus();
      return;
    }
    // By the key's place: on a Mac Option+A types a letter, so there it's left to a field.
    if (
      e.altKey &&
      e.code === "KeyA" &&
      !e.ctrlKey &&
      !e.metaKey &&
      canStartAgents(this.hub) &&
      !(
        navigator.platform.startsWith("Mac") &&
        (e.target as HTMLElement).closest("input, textarea, [contenteditable]")
      )
    ) {
      e.preventDefault();
      this.navigate(newAgent);
      return;
    }
    if (!e.altKey || !["ArrowUp", "ArrowDown", "n"].includes(e.key)) return;
    e.preventDefault();
    const agents = listOrder(this.hub);
    let a: Agent | undefined;
    if (e.key === "n") {
      a = agents.filter((a) => needsYou(this.hub, a)).sort(bySince)[0];
    } else {
      const step = e.key === "ArrowUp" ? -1 : 1;
      const current = agents.indexOf(this.hub.agent!);
      const start = current < 0 && step < 0 ? 0 : current;
      for (let offset = 1; offset <= agents.length; offset++) {
        const candidate =
          agents[(start + step * offset + agents.length) % agents.length];
        // A row in a closed fold isn't walked to.
        const unseen =
          candidate?.box &&
          inStoppedFold(this.hub, candidate) &&
          !showsStopped(this.hub, candidate.box.box);
        if (candidate && !isQuiet(candidate) && !unseen) {
          a = candidate;
          break;
        }
      }
    }
    if (a) {
      // Alt+N opens from Needs you; Alt+↑/↓ walk the groups.
      this.hub.nextOrigin = { id: `${a.m}/${a.term}`, needs: e.key === "n" };
      this.navigate(`/a/${a.m}/${a.term}`);
      this.cursorTo(`${a.m}/${a.term}`);
    }
  };
  /** The agent whose field the cursor is to go to once the field is there, or "". */
  private cursorFor = "";
  /** What had the focus when that was asked. */
  private cursorFrom: Element | null = null;
  /** At a desk, what's typed after opening an agent goes to it (ux.md §10). A phone's keyboard
   * would come up over the conversation, so there nothing moves. */
  private cursorTo(agent: string) {
    if (!matchMedia("(pointer: fine)").matches) return;
    this.cursorFor = agent;
    this.cursorFrom = document.activeElement;
    this.requestUpdate();
  }
  private leaveAsked = () => this.leavePage();
  /** What the Chat view holds only in this page, which a reload would take, or "". */
  private heldInChat() {
    if (this.hub.chat.attached) return "Files attached in Chat aren't";
    const answer =
      [
        ...this.querySelectorAll<HTMLTextAreaElement>(
          "[data-testid=chat-text]",
        ),
      ].some((field) => field.value.trim()) ||
      !!this.querySelector("[data-testid=chat-option]:checked");
    return answer ? "An answer to a question in Chat isn't" : "";
  }
  /** Reloads, after asking where something would be lost; answers with why it didn't. */
  private async reloadAsked() {
    if (this.connection.reloading) return;
    const held = this.heldInChat();
    if (held && !confirm(`${held} kept over a reload. Reload anyway?`)) return;
    return this.connection.reload();
  }
  private reload = async () => {
    this.reloadFailed = "";
    const said = await this.reloadAsked();
    if (!said) return;
    // On the update screen, the page's own line for errors isn't there.
    if (this.connection.phase === "update") this.reloadFailed = said;
    else this.hub.error = said;
  };
  /** Settings says why beside its own button. */
  private reloadInSettings = () => this.reloadAsked();
  private rowClicked = (event: Event) => {
    const row = (event.target as Element).closest<HTMLElement>(
      // A row of the list, or an agent's name in a notice.
      "[data-testid=agent-row], [data-testid=notice-agent]",
    );
    if (row) this.cursorTo(row.dataset.agent!);
  };
  private placeCursor() {
    const a = this.hub.agent,
      field = this.querySelector<HTMLTextAreaElement>(
        "[data-testid=composer-input]",
      );
    if (a && `${a.m}/${a.term}` === this.cursorFor) {
      // A card's options are picked by their keys, and at a terminal agent of unknown status
      // the field opens Screen: neither is for the cursor to decide.
      if (!a.ask && (a.box || a.status !== "unknown")) {
        if (!field) return;
        // Not from where the reader has gone meanwhile.
        const at = document.activeElement;
        if (at === document.body || at === this.cursorFrom) {
          field.focus();
          field.setSelectionRange(field.value.length, field.value.length);
          cameByItself(field);
        }
      }
    }
    this.cursorFor = "";
  }
  private composerControl(target: EventTarget | null) {
    return (
      target instanceof Element &&
      !!target.closest("button, textarea, input, a, label, select, .att")
    );
  }
  private navigate(path: string) {
    this.dock = "";
    this.hub.terminalInput = false;
    this.composerFocused = false;
    this.feedbackPlaceholder = false;
    this.promptsOpen = false;
    this.boxSheet = "";
    this.changesOf = undefined;
    this.renaming = undefined;
    this.agentStop = undefined;
    this.terminalFor = undefined;
    this.newBox = false;
    const from = this.hub.route;
    if (!isPage(path)) {
      // Back from an agent opened beside Settings goes where Settings would have gone.
      const again = path === newAgent && from === newAgent;
      const over = again ? this.overScreen : true;
      this.hub.navigate(
        path,
        again || (from === "/settings" && path.startsWith("/a/")),
      );
      // Its × leads back to what it was opened over, as a page's does.
      if (path === newAgent)
        history.replaceState({ ...history.state, over }, "", location.href);
      return;
    }
    this.pageTop = 0;
    // One takes the other's place, so that Back leaves both.
    const over = isPage(from) ? this.overScreen : true;
    this.hub.navigate(path, isPage(from));
    history.replaceState({ ...history.state, over }, "", location.href);
  }
  /** Whether this page was opened over another screen of the app, which Back returns to. */
  private get overScreen() {
    return !!(history.state as { over?: boolean } | null)?.over;
  }
  /** Leaves Settings, History, New agent or a subagent for the screen it was opened over: by its
   * button, by Escape, and a page also by the list's button that opened it. The browser's Back
   * does the same. */
  private leavePage() {
    if (this.leaving) return;
    if (!this.overScreen)
      return this.navigate(subagentOf(this.hub)?.home ?? "/");
    // Back happens a moment later. A second press until then would go back twice.
    this.leaving = true;
    window.addEventListener("popstate", () => (this.leaving = false), {
      once: true,
    });
    // A file beside the page has an entry of its own on top, and leaves with it.
    history.go(-1 - this.hub.overDepth);
  }
  private leaving = false;
  /** Settings or History: beside the list at a desk, in the conversation's place, and a whole
   * screen on a phone. */
  private page(name: string, content: TemplateResult) {
    return html`<section class="conv-pane page" aria-label=${name}>
      <header class="pane-header">
        <button
          class="icon-btn page-back"
          aria-label=${`Close ${name.toLowerCase()}`}
          @click=${() => this.leavePage()}
        >
          ${icon("back")}
        </button>
        <h1>${name}</h1>
        <button
          class="icon-btn page-close"
          aria-label=${`Close ${name.toLowerCase()}`}
          title="Close (Esc)"
          @click=${() => this.leavePage()}
        >
          ${icon("close")}
        </button>
      </header>
      <div
        class="page-scroll"
        @scroll=${(event: Event) => (this.pageTop = (event.target as Element).scrollTop)}
      >
        <div class="page-col">${content}</div>
      </div>
    </section>`;
  }
  private shownRoute = "";
  /** In the preview, returning to the list by app or browser Back focuses the visible row the
   * entry just left was opened from. With no origin it follows the selection's rule: the Needs
   * you row while it shows, else the group row; then the group's heading. */
  private async returnFocus() {
    const from = this.shownRoute,
      route = this.hub.route;
    this.shownRoute = route;
    if (!boxPreview || route !== "/" || !from.startsWith("/a/")) return;
    const id = from.slice(3),
      list = this.querySelector("hub-agents");
    await list?.updateComplete;
    const row = (where: string) =>
      list?.querySelector<HTMLElement>(`${where} [data-agent="${id}"]`);
    const group = row(".machine-groups"),
      need = row("[data-testid=needs-you]");
    const origin = this.hub.returnOrigin;
    const fromGroup = origin?.id === id && !origin.needs;
    const target = [
      ...(fromGroup ? [group, need] : [need, group]),
      group?.closest("section")?.querySelector<HTMLElement>("h2 button"),
    ].find((el) => el?.checkVisibility());
    target?.focus();
  }
  private toggleDock() {
    this.dock = this.dock === "keys" ? "" : "keys";
    this.hub.terminalInput = this.dock === "keys";
  }
  private entryVersion = -1;
  private stopHadFocus = false;
  /** Whose field, and what's in it. */
  private get fieldNow() {
    return `${this.hub.draftKey}\n${this.hub.draft}`;
  }
  protected willUpdate(changed: PropertyValues<this>) {
    if (changed.get("promptsOpen") || changed.get("healthOpen")) sheetGone();
    if (this.promptsOpen && changed.has("promptsOpen")) {
      this.placeMenu();
      this.menuPrompts = undefined;
      this.menuHas = {
        terminal: !!forTerminal(this.hub, this.hub.agent),
        stop: this.stoppable,
        remove: removableAgent(this.hub, this.hub.agent),
      };
      void this.updateComplete.then(() => {
        const menu = this.querySelector<HTMLElement>(
          ".sheet-backdrop--menu > .sheet",
        );
        const list = menu?.querySelector(".prompt-list");
        // The newest prompt is the last.
        if (list) list.scrollTop = list.scrollHeight;
        if (!menu?.contains(document.activeElement)) menu?.focus();
      });
    }
    if (!this.promptsOpen) this.heldContext = undefined;
    if (this.beside !== this.wasBeside) {
      this.wasBeside = this.beside;
      this.held = this.openerPlace();
    }
    if (this.commandAt.name && this.commandAt.field !== this.fieldNow)
      this.commandAt = { field: "", name: "" };
    // However the "/" went: sent, deleted or taken by another tab.
    if (
      this.commandsOff === this.hub.draftKey &&
      !this.hub.draft.startsWith("/")
    )
      this.commandsOff = "";
    const log = this.querySelector<HTMLElement>("[data-testid=transcript]"),
      strip = !!this.querySelector("[data-testid=connection-state]");
    this.beforeStrip =
      log && strip !== this.stripShown
        ? { top: log.getBoundingClientRect().top, at: log.scrollTop }
        : undefined;
    this.stopHadFocus = !!document.activeElement?.matches(
      "[data-testid=composer-stop]",
    );
    if (this.entryVersion !== this.hub.entryVersion) {
      this.entryVersion = this.hub.entryVersion;
      this.dock = "";
      this.hub.terminalInput = false;
      this.composerFocused = false;
      this.feedbackPlaceholder = false;
      // What lies over a screen goes with it, by the browser's Back too.
      this.promptsOpen = false;
      this.healthOpen = false;
      this.boxSheet = "";
      this.changesOf = undefined;
      this.renaming = undefined;
      this.agentStop = undefined;
      this.terminalFor = undefined;
      this.newBox = false;
      this.media = undefined;
      this.holdBusy = false;
      this.holdFailed = "";
      this.managerPending = undefined;
      this.managerFailed = "";
    }
    if (this.hub.view !== "screen") {
      this.dock = "";
      this.hub.terminalInput = false;
    }
  }
  private resizeComposer(field: HTMLTextAreaElement) {
    field.style.overflowY = "hidden";
    field.style.height = "auto";
    const height = field.scrollHeight + field.offsetHeight - field.clientHeight;
    field.style.height = `${Math.min(height, 164)}px`;
    field.style.overflowY = height >= 164 ? "auto" : "hidden";
    this.composerField = field;
    this.composerValue = field.value;
    this.composerWidth = field.clientWidth;
  }
  private key(key: Key, label: string) {
    if (key === "ctrl+c") {
      if (this.ctrlArmed) {
        this.ctrlArmed = false;
        clearTimeout(this.ctrlTimer);
      } else {
        this.ctrlArmed = true;
        this.ctrlTimer = setTimeout(() => {
          this.ctrlArmed = false;
        }, 2000);
        return;
      }
    }
    this.hub.keypress(key, "keys", key === "ctrl+c" ? "^C" : label);
  }
  private chooseFilter(filter: ChatFilter, slot?: ChatSlot) {
    const transcript = this.querySelector<HubTranscript>("hub-transcript");
    transcript?.switchFilter(filter, slot);
  }
  private dragEnter(event: DragEvent) {
    if (
      !matchMedia("(pointer: fine)").matches ||
      !event.dataTransfer?.types.includes("Files")
    )
      return;
    event.preventDefault();
    if (this.hub.route === newAgent || this.hub.chat.route || !this.hub.chat.on)
      this.dragFiles = true;
  }
  private dragLeave(event: DragEvent) {
    if (
      !(event.relatedTarget instanceof Node) ||
      !(event.currentTarget as HTMLElement).contains(event.relatedTarget)
    )
      this.dragFiles = false;
  }
  private drop(event: DragEvent) {
    const data = event.dataTransfer;
    if (!data?.files.length) return;
    event.preventDefault();
    this.dragFiles = false;
    const m = this.hub;
    if (m.route === newAgent) {
      // None while what's saved is read, or while a start is under way.
      if (m.agentStart.held) return;
      if (startTakesFiles(m)) m.boxFiles.add(m, newDraft, dropped(data));
      else if (m.boxSupport?.attach)
        m.boxFiles.say(newDraft, startFiles(m).why);
    } else if (takesFiles(m, m.agent))
      m.boxFiles.add(m, m.draftKey, dropped(data));
    else if (!m.agent?.box) m.chat.add([...data.files]);
    else if (boxOf(m, m.agent)?.kind !== "host")
      m.boxFiles.say(m.draftKey, agentFiles(m, m.agent).why);
  }
  /** A file let go beside the conversation does nothing: the browser would open it in place of
   * the app. */
  private strayFiles = (event: DragEvent) => {
    if (event.defaultPrevented || !event.dataTransfer?.types.includes("Files"))
      return;
    event.preventDefault();
    if (event.type === "dragover") event.dataTransfer.dropEffect = "none";
  };
  private openNewBox = () => {
    this.newBox = true;
  };
  private openBoxSheet = (event: Event) => {
    const detail = (
      event as CustomEvent<
        string | { box: string; copy?: string; folders?: boolean }
      >
    ).detail;
    const asked = typeof detail === "string" ? { box: detail } : detail;
    this.boxSheet = asked.box;
    this.boxSheetCopy = asked.copy ?? "";
    this.boxSheetFolders = !!asked.folders;
  };
  private get more() {
    return this.querySelector<HTMLElement>('.conv-header [aria-label="More"]');
  }
  /** Says where ⋯ is: at a desk its menu stands under it (style.css). */
  private placeMenu = () => {
    const at = this.promptsOpen && this.more?.getBoundingClientRect();
    if (!at) return;
    this.style.setProperty("--menu-top", `${at.bottom}px`);
    this.style.setProperty("--menu-right", `${innerWidth - at.right}px`);
  };
  /** ⋯ has the focus again; a sheet that one of the rows opens then gives it back there too. */
  private closeMenu() {
    if (this.promptsOpen) this.more?.focus();
    this.promptsOpen = false;
  }
  /** ↑ and ↓ go through the menu's rows, as in any menu; Tab does too. */
  private menuKeys(e: KeyboardEvent) {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const target = e.target as HTMLElement;
    if (target.closest("select")) return;
    const rows = [
      ...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>(
        "button:not(:disabled, .sheet-close)",
      ),
    ];
    const next =
      rows.indexOf(target.closest("button")!) +
      (e.key === "ArrowDown" ? 1 : -1);
    e.preventDefault();
    rows.at(next < 0 ? -1 : next % rows.length)?.focus();
  }
  private openChatSwitch = () => {
    this.managerFailed = "";
    this.promptsOpen = true;
    void this.updateComplete.then(() =>
      this.querySelector<HTMLButtonElement>(
        "[data-testid=chat-switch]",
      )?.focus(),
    );
  };
  private paste = (event: ClipboardEvent) => {
    const m = this.hub;
    if (!(event.target instanceof HTMLElement)) return;
    if (event.target.matches(".new-composer .field")) {
      const data = event.clipboardData;
      if (!data?.files.length) return;
      if (m.agentStart.held) return;
      if (startTakesFiles(m)) {
        if (m.boxFiles.paste(m, newDraft, data)) event.preventDefault();
      } else if (m.boxSupport?.attach && pastesFiles(data)) {
        event.preventDefault();
        m.boxFiles.say(newDraft, startFiles(m).why);
      }
      return;
    }
    if (!event.target.matches("[data-testid=composer-input]")) return;
    if (!m.chat.route) {
      const data = event.clipboardData;
      if (!data || !m.agent?.box) return;
      if (takesFiles(m, m.agent)) {
        if (m.boxFiles.paste(m, m.draftKey, data)) event.preventDefault();
      } else if (boxOf(m, m.agent)?.kind !== "host" && pastesFiles(data)) {
        event.preventDefault();
        m.boxFiles.say(m.draftKey, agentFiles(m, m.agent).why);
      }
      return;
    }
    const images = [...(event.clipboardData?.files ?? [])].filter((file) =>
      file.type.startsWith("image/"),
    );
    if (!images.length) return;
    event.preventDefault();
    const now = new Date().toTimeString().slice(0, 5);
    this.hub.chat.add(
      images.map(
        (file) =>
          new File([file], `Pasted image ${now}.png`, { type: file.type }),
      ),
    );
  };
  /** The keys of the command menu, at a desk. False for one that's the field's. */
  private recalled?: Recalled;
  /** At a desk, Up in the empty field brings back what was said last, Up again what came before
   * it, and Down leads back (recall.ts). */
  private recallKey(e: KeyboardEvent) {
    const up = e.key === "ArrowUp";
    if (!up && e.key !== "ArrowDown") return;
    if (e.shiftKey || e.altKey || e.ctrlKey || e.metaKey || e.isComposing)
      return;
    const m = this.hub;
    if (!atDesk() || m.chat.route) return;
    const field = e.target as HTMLTextAreaElement,
      events = m.page?.events ?? [];
    // A message that failed wasn't said: it has Edit on its line, and no place in the order.
    const said = spoken(events, [
      ...m.sends.flatMap((p) =>
        p.request.kind === "text" &&
        !(p.result?.state === "done" && p.result.outcome !== "delivered") &&
        !echoCovered(p, m.page)
          ? [p.request.payload.text]
          : [],
      ),
      ...m.boxSends.of(m.agent).flatMap((x) => {
        const echo = x.state?.promptUid;
        return boxTrouble(m, x) ||
          (echo && events.some((got) => got.uid === echo))
          ? []
          : [x.text];
      }),
    ]);
    const draft = m.draftKey,
      had = field.value;
    const back = recallStep(up, field, this.recalled, draft, said.length);
    // Past what's loaded there may be more: it's read for the next press.
    if (up && (back === undefined ? !had : back === said.length - 1))
      m.earlier();
    if (back === undefined) return;
    e.preventDefault();
    const put = (text: string) => {
      // A text the hub cut arrives later: not into another draft, or over new words.
      if (m.draftKey !== draft || field.value !== had) return;
      field.value = text;
      field.setSelectionRange(field.value.length, field.value.length);
      field.scrollTop = field.scrollHeight;
      m.setDraft(field.value);
      this.recalled = { draft, back, text: field.value };
      this.resizeComposer(field);
    };
    const clip = said.at(-1 - back);
    if (back < 0 || !clip) put("");
    else if (!clip.more) put(clip.text);
    else {
      // Nor over what was typed meanwhile, though it's gone again.
      let typed = false;
      field.addEventListener("input", () => (typed = true), { once: true });
      void m.wholeText(clip.more.h).then(
        (text) => typed || put(text),
        () => {},
      );
    }
  }
  private commandKey(
    e: KeyboardEvent,
    rows: MenuRow[],
    marked: number,
    pick: (row: MenuRow) => void,
  ) {
    const m = this.hub;
    // 229: as in enterToSend, the Enter that only ends a composed word.
    if (e.isComposing || e.keyCode === 229) return false;
    if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return false;
    // Escape closes wherever there's a key for it. The rest goes with the mark, at a desk.
    if (e.key !== "Escape" && !atDesk()) return false;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      const by = e.key === "ArrowDown" ? 1 : rows.length - 1;
      const { name } = rows[(marked + by) % rows.length]!.command;
      this.commandAt = { field: this.fieldNow, name };
    } else if (e.key === "Escape") {
      this.commandsOff = m.draftKey;
      e.stopPropagation();
    } else if (e.key === "Tab" || e.key === "Enter") {
      if (e.key === "Enter") {
        // Enter sends a name that's complete, unless the mark has been moved to another.
        const complete = commandOf(m.draft, m.commands.of(m.agent));
        const { command } = rows[marked]!;
        if (complete && (!this.commandAt.name || command === complete))
          return false;
      }
      // Never a row that has been scrolled out of sight: it's shown first.
      if (!this.commandInSight()) this.showCommand();
      else if (!e.repeat) pick(rows[marked]!);
    } else return false;
    e.preventDefault();
    return true;
  }
  private markedCommand() {
    return this.querySelector('#command-menu [aria-selected="true"]');
  }
  private commandInSight() {
    const menu = this.querySelector("#command-menu")?.getBoundingClientRect(),
      row = this.markedCommand()?.getBoundingClientRect();
    return (
      !!menu &&
      !!row &&
      row.top >= menu.top - 1 &&
      row.bottom <= menu.bottom + 1
    );
  }
  /** Brings the mark into sight; with the first row marked, or none, the menu's top. */
  private showCommand() {
    const menu = this.querySelector("#command-menu"),
      row = this.markedCommand();
    if (!menu) return;
    if (!row || row.id === "command-0") menu.scrollTop = 0;
    else row.scrollIntoView({ block: "nearest" });
  }
  /** Puts the command into the field, to be completed or sent. The model is picked at once. */
  private pickCommand(a: Agent, { command }: MenuRow) {
    const m = this.hub;
    if (
      /^(model|effort)$/.test(command.name) &&
      !command.own &&
      takesModel(m, a)
    ) {
      m.setDraft("");
      m.picking.set(`${a.m}/${a.term}`);
      return;
    }
    m.setDraft(`/${command.name} `);
    this.querySelector<HTMLTextAreaElement>(
      "[data-testid=composer-input]",
    )?.focus();
  }
  /** Stands where the composer is, so that it is seen wherever the transcript is scrolled to. */
  private copyNote() {
    const m = this.hub,
      away =
        m.view === "transcript" &&
        m.page &&
        m.chat.filter !== "chat" &&
        !m.chatWithoutTranscript
          ? m.away()
          : undefined;
    if (away)
      return html`<p class="skeleton away-note">
        ${awayLine(away, " · showing a saved copy")}
      </p>`;
    // A box is no machine: what says that its page is old is the hub's refusal.
    return m.view === "transcript" && m.page && m.refusal
      ? html`<p class="skeleton away-note" role="status">
          ${m.refusal.replace(/\.$/, "")} · showing a saved copy
        </p>`
      : nothing;
  }
  private composer() {
    const m = this.hub,
      a = m.agent;
    if (!a) return nothing;
    if (!m.composerShown)
      return html`<div class="ended">
        Transcript unavailable.
        <button @click=${() => this.navigate("/history")}>
          Open in History
        </button>
      </div>`;
    // As once the hub lists it as stopping: the turn's Stop goes, and nothing more is sent.
    const held = m.agentStops.underWay(a)
      ? "Can't send: the agent is stopping"
      : boxHold(m, a);
    // A file refusal stays visible even when Stop takes the place of the hint.
    const fileNotice =
      a.box && boxOf(m, a)?.kind !== "host" && m.boxFiles.notice(m.draftKey);
    // An agent's draft can have files, and can be only those.
    // Not for a command of the harness's: it goes alone, and they wait.
    const commands = m.commands.taken(m, a);
    const goes = a.box && !goesAlone(m.draft, commands);
    const files = goes ? m.boxFiles.of(m.draftKey) : [];
    const comments = goes ? commentsOf(m, a) : [];
    const written = !!m.draft || files.length > 0 || comments.length > 0;
    // What Send does while a box agent's question is open. A file can't be part of an answer,
    // and a command never is one.
    const open = held ? undefined : m.boxAnswers.mode(a, m.draft);
    const mode =
      open === "answer" &&
      (files.length || comments.length || isCommand(m.draft, commands))
        ? "message"
        : open;
    const planOpen = m.boxAnswers.current(a)?.kind === "plan";
    // Another program in the session holds messages back, not answers. Nothing is held once
    // both have gone on and the program is gone.
    const behind =
      mode === "answer" || a.elsewhere?.state === "both"
        ? undefined
        : a.elsewhere?.state;
    const { hint, whole } = sendHint(m, a, {
      held,
      mode,
      planOpen,
      behind: !!behind,
    });
    const chat = m.chat.on ? chatHint(m, a, hint) : undefined;
    const turn = turnToStop(m, a, held);
    // Stop stays in reach under what waits for it.
    const waitStop =
      mode === "wait" && written && takesStop(a, held) ? a.turn : undefined;
    const stop = turn || waitStop ? m.boxStops.of(a) : undefined;
    const stopping = !!stop && !stop.trouble;
    const stopNote = stopping ? "Stopping…" : stop?.trouble;
    // Which of these the line under the field shows: composerLine.
    const line = composerLine(m, a, {
      hint,
      held,
      turn,
      stop: stopNote,
      waitStop,
      ...(whole && { whole }),
      ...(chat && { chat }),
    });
    // An answer isn't held: it goes now or not at all.
    const sendLabel = m.chat.route
      ? m.online
        ? "Send"
        : "Hold"
      : mode === "answer"
        ? "Send"
        : m.sendLabel;
    const disabled = m.chat.route
      ? (!m.draft.trim() && !m.chat.chips.length) ||
        m.chat.chips.some((x) => x.state !== "ready")
      : !!held ||
        !m.key ||
        (!m.draft.trim() && !files.length && !comments.length) ||
        files.some((f) => f.state !== "ready") ||
        (files.length > 0 && !takesFiles(m, a)) ||
        tooManyFiles(m, files) ||
        (comments.length > 0 &&
          (!takesComments(m, a) || tooManyComments(m, m.draft, comments))) ||
        // They stay for a hub that shows changes again.
        changeRefused(m, changeBox(a.m), comments) ||
        (mode === "answer" && !m.online) ||
        (mode !== "answer" && !!commandTrouble(m, a, m.draft)?.off) ||
        // It would only be dropped at the Stop: the draft stays.
        behind === "written";
    const model = !m.chat.route && takesModel(m, a);
    // Closed where what's typed would answer an open question or plan.
    const rows =
      a.driver?.state === "live" &&
      !m.chat.route &&
      this.composerFocused &&
      this.commandsOff !== m.draftKey &&
      // Nor over a message brought back, which would take the arrows that go on from it.
      !(
        this.recalled?.draft === m.draftKey && this.recalled.text === m.draft
      ) &&
      open !== "answer"
        ? menuRows(m.commands.of(a), m.draft)
        : [];
    // At a desk alone: on a phone Enter is a new line, and no row is the one it would pick.
    const marked =
      !atDesk() || !rows.length
        ? -1
        : Math.max(
            0,
            rows.findIndex((r) => r.command.name === this.commandAt.name),
          );
    const pick = (row: MenuRow) => this.pickCommand(a, row);
    return html`<div class="conversation-dock dock">
      <div class="dock-inner">
        ${elsewhereStrip(
          m,
          a,
          stoppableAgent(m, a) ? () => this.stopAndResume(a) : undefined,
        )}
        <hub-ask
          ?hidden=${this.dock === "keys"}
          @open-keys=${() => {
            m.setView("screen");
            this.dock = "keys";
            m.terminalInput = true;
          }}
          .model=${m}
          .composerFocused=${this.composerFocused}
          @answer-feedback=${() => {
            this.feedbackPlaceholder = true;
            this.querySelector<HTMLTextAreaElement>(
              "[data-testid=composer-input]",
            )?.focus();
          }}
        ></hub-ask>
        ${
          a.driver?.userStopped && a.outcome === "unknown" && !lostTrack(a)
            ? html`<p class="ask-receipt stopped-midway" role="status">
                Stopped while it was working.
              </p>`
            : nothing
        }
        ${
          // While it's being stopped neither is said: the outcome of one set aside only goes
          // once the hub lists the stop.
          m.agentStops.underWay(a)
            ? nothing
            : lostTrack(a)
              ? lostTrackCard(
                  a,
                  stoppableAgent(m, a)
                    ? () => (this.agentStop = a.box)
                    : undefined,
                )
              : lostOutcome(a) && !a.driver?.cutOff
                ? html`<div
                    class=${`outcome-card ${turnWaitsForBox(m, a) ? "outcome-card--quiet" : ""}`}
                    data-testid="outcome-unknown"
                  >
                    <p>
                      <b>Cut off while it was working.</b> Some of the work may
                      be
                      done.${
                        // Said only where there's a Resume to press: a box's is by the
                        // message field.
                        !isBoxTarget(a.m) || resumeOffered(m, a)
                          ? " Resume to go on."
                          : ""
                      }
                    </p>
                    ${
                      // Not sent for a box's agent yet (api.md §2.9, agent.resume).
                      isBoxTarget(a.m)
                        ? nothing
                        : html`<button
                            class="btn btn-primary"
                            @click=${() => m.resumeAgent(a)}
                          >
                            Resume
                          </button>`
                    }
                  </div>`
                : nothing
        }
        ${
          this.dock === "keys"
            ? html`${inputNotice(m, "keys")}
                <div class="keypad" id="keypad" role="group" aria-label="Keys">
                  ${(
                    [
                      ["Escape", "Esc"],
                      ["Tab", "Tab"],
                      ["shift+tab", "⇧Tab"],
                      ["Backspace", "⌫"],
                      ["ctrl+c", this.ctrlArmed ? "Tap ^C again" : "^C"],
                      ["1", "1"],
                      ["2", "2"],
                      ["3", "3"],
                      ["Up", "↑"],
                      ["", ""],
                      ["Enter", "Enter"],
                      ["", ""],
                      ["Left", "←"],
                      ["Down", "↓"],
                      ["Right", "→"],
                    ] as [Key | "", string][]
                  ).map(([key, label]) => {
                    if (!key) return html`<span aria-hidden="true"></span>`;
                    const interrupt = key === "Escape" || key === "ctrl+c";
                    return html`<button
                      data-once
                      ?disabled=${!m.online || m.askLocked || (interrupt ? m.interruptPending : a.ask?.state === "unknown")}
                      @click=${() => this.key(key, label)}
                    >
                      ${label}
                    </button>`;
                  })}
                  ${!m.online ? html`<small>Keys need a live connection</small>` : nothing}
                </div>`
            : nothing
        }
        ${fileNotice ? html`<p class="start-why" role="status">${fileNotice}</p>` : nothing}
        ${line?.show === "resume" && line.above ? refusalNote(line.above) : nothing}
        <span class="sr-only" aria-live="polite"
          >${rows.length ? `${rows.length} command${rows.length === 1 ? "" : "s"}` : ""}</span
        >
        ${
          rows.length
            ? commandMenu(rows, {
                draft: m.draft,
                marked,
                harness: a.harnessName || "Built in",
                kept: boxOf(m, a)?.kind === "host",
                pick,
              })
            : nothing
        }
        <form
          class=${`composer ${model ? "composer--model" : ""} ${
            line && (line.show !== "hint" || line.whole)
              ? "composer--sentence"
              : ""
          }`}
          id="composer"
          tabindex="-1"
          aria-label=${`Message ${a.name}`}
          @mousedown=${(e: MouseEvent) => {
            // Keep the field's focus (and its ring) when the card around it is clicked.
            if (!this.composerControl(e.target)) e.preventDefault();
          }}
          @click=${(e: MouseEvent) => {
            // The whole card reads as the field, so a click on it outside a control focuses the
            // field with the caret at the end of the draft.
            if (this.composerControl(e.target)) return;
            const field = this.querySelector<HTMLTextAreaElement>(
              "[data-testid=composer-input]",
            );
            if (!field || document.activeElement === field) return;
            field.focus();
            field.setSelectionRange(field.value.length, field.value.length);
          }}
          @submit=${(e: SubmitEvent) => {
            e.preventDefault();
            this.feedbackPlaceholder = false;
            // At a desk the click on Send leaves the cursor where the next words go. On a phone
            // the keyboard closing shows what happened.
            if (matchMedia("(pointer: fine)").matches)
              this.querySelector<HTMLElement>(
                "[data-testid=composer-input]",
              )?.focus();
            void m
              .compose()
              .then(() =>
                this.querySelector<HubTranscript>("hub-transcript")?.latest(),
              );
          }}
        >
          ${attachmentTray(m, (chip) => (this.commentsFor = { a, chip }))}
          ${attachButton(m)}${
            model
              ? agentModelButton(a, () => m.picking.set(`${a.m}/${a.term}`))
              : nothing
          }
          <textarea
            class="field"
            aria-label=${`Message ${a.name}`}
            id="message-input"
            data-testid="composer-input"
            .value=${m.draft}
            placeholder=${planOpen && mode === "answer" ? "Ask for changes…" : m.chat.on ? (m.chat.route ? `Chat with ${a.label || a.name}…` : `Type into ${a.label || a.name}’s terminal…`) : this.feedbackPlaceholder ? `Tell ${a.harnessName ?? "the agent"} what to do instead` : m.sendLabel === "Type" ? "Type into the terminal…" : "Message the agent…"}
            rows="1"
            enterkeyhint="enter"
            aria-autocomplete=${a.box ? "list" : "none"}
            aria-controls=${rows.length ? "command-menu" : nothing}
            aria-activedescendant=${
              rows.length && marked >= 0 ? `command-${marked}` : nothing
            }
            @input=${(e: Event) => {
              const el = e.target as HTMLTextAreaElement;
              m.setDraft(el.value);
              if (el.value) this.feedbackPlaceholder = false;
              this.resizeComposer(el);
            }}
            @blur=${() => {
              this.composerFocused = false;
            }}
            @focus=${() => {
              this.composerFocused = true;
              if (matchMedia("(pointer: coarse)").matches)
                this.querySelector<HubAsk>("hub-ask")?.collapse();
              if (a.status === "unknown" && !m.chat.route) m.setView("screen");
            }}
            @keydown=${(e: KeyboardEvent) => {
              if (rows.length && this.commandKey(e, rows, marked, pick)) return;
              this.recallKey(e);
              enterToSend(e, () => {
                // As Send does. Never the Stop that stands there with nothing typed.
                if (!disabled)
                  (e.target as HTMLTextAreaElement).form!.requestSubmit();
              });
            }}
          ></textarea>
          <hub-quote .draft=${m.draftKey}></hub-quote>
          ${
            line?.show === "resume" ||
            line?.show === "start-box" ||
            line?.show === "stop-box"
              ? html`<div
                  class="composer-hint composer-hint--whole composer-resume"
                >
                  <p id="composer-hint" role="status">${line.text}</p>
                  ${
                    line.show === "resume"
                      ? html`<button
                          type="button"
                          class="btn btn-quiet"
                          data-testid="resume"
                          data-once
                          ?disabled=${!m.online}
                          aria-disabled=${!!line.resume?.waiting}
                          @click=${() => {
                            // At a desk the cursor goes to what's typed: the button won't be there.
                            if (matchMedia("(pointer: fine)").matches)
                              this.querySelector<HTMLElement>(
                                "[data-testid=composer-input]",
                              )?.focus();
                            void m.boxResumes.press(m, a);
                          }}
                        >
                          ${line.resume?.waiting ? "Resuming…" : line.resume?.trouble?.code === "scan_incomplete" ? "Resume anyway" : "Resume"}
                        </button>`
                      : line.show === "stop-box" && line.stopping
                        ? nothing
                        : html`<button
                            type="button"
                            class="btn btn-quiet"
                            ?disabled=${line.show === "stop-box" && !m.online}
                            @click=${() => ((this.boxSheetCopy = ""), (this.boxSheetFolders = false), (this.boxSheet = line.box))}
                          >
                            ${line.show === "start-box" ? "Start box…" : line.host ? "Stop host…" : "Stop box…"}
                          </button>`
                  }
                </div>`
              : line?.show === "wait"
                ? html`<div
                    class="composer-hint composer-hint--whole composer-resume"
                  >
                    <p id="composer-hint" role="status">${line.text}</p>
                    <button
                      type="button"
                      class="btn btn-quiet"
                      data-testid="wait-stop"
                      data-once
                      ?disabled=${!m.online}
                      @click=${() => void m.boxStops.press(m, a)}
                    >
                      Stop
                    </button>
                  </div>`
                : line?.show === "refused"
                  ? html`<p
                      class="composer-hint composer-hint--danger"
                      id="composer-hint"
                      role="alert"
                    >
                      ${line.text}
                    </p>`
                  : line?.show === "chat"
                    ? html`<p
                        class=${`composer-hint ${line.chat.attention ? "composer-hint--attention" : ""}`}
                        id="composer-hint"
                      >
                        <b>${line.chat.word}</b> · ${line.chat.text}
                      </p>`
                    : line
                      ? html`<p
                          class=${`composer-hint ${line.whole ? "composer-hint--whole" : ""} ${saysOnlyWhen(line.text) ? "composer-hint--when" : ""} ${line.text === commandHint(m.draft, commands) || line.text.startsWith("noclip ") ? "composer-hint--as-is" : ""}`}
                          id="composer-hint"
                        >
                          ${hintWords(line.text)}
                        </p>`
                      : nothing
          }
          <button
            type=${turn ? "button" : "submit"}
            class="btn btn-primary send"
            data-testid=${turn ? "composer-stop" : "composer-send"}
            data-turn=${turn ?? nothing}
            data-once
            ?disabled=${turn ? !m.online : disabled}
            aria-disabled=${stopping}
            title=${turn ? "Stop" : `${sendLabel} (${atDesk() ? "Enter" : "Ctrl+Enter"})`}
            aria-describedby=${!turn && line ? "composer-hint" : nothing}
            @click=${() => {
              // A double tap on Send ends here, on the Stop that took its place.
              if (turn && performance.now() - this.stopSince >= 600)
                void m.boxStops.press(m, a);
            }}
          >
            ${
              stopping
                ? html`<span class="spinner"></span>`
                : icon(
                    turn
                      ? "stop"
                      : sendLabel === "Type"
                        ? "term"
                        : sendLabel === "Hold"
                          ? "hold"
                          : "send",
                  )
            }<span class="sr-only">${turn ? "Stop" : sendLabel}</span>
          </button>
          ${
            // There before it has words, so that a screen reader reads them out.
            a.box
              ? html`<span class="sr-only" role="status">${stopNote}</span>`
              : nothing
          }
        </form>
      </div>
    </div>`;
  }
  /** Under the header while there is something to say of the connection. A short break moves
   * nothing; a device that is offline says so at once. */
  private get stripShown() {
    const m = this.hub;
    return m.online ? m.slow : m.lostLong || !navigator.onLine;
  }
  /** The transcript's place on the screen and the reader's in it, before the strip comes or goes. */
  private beforeStrip: { top: number; at: number } | undefined;
  private strip() {
    const m = this.hub;
    if (!this.stripShown) return nothing;
    const label = this.connection.label;
    const since =
      label === "Offline" && m.lostAt ? ` since ${time(m.lostAt)}` : "";
    const words = m.online
      ? "Slow connection"
      : `${label}${since} · showing saved state`;
    return html`<div class="strip" data-testid="connection-state" role="status">
      ${words}<span class="spacer"></span
      ><button class="btn btn-quiet" @click=${() => this.connection.connect()}>
        Retry
      </button>
    </div>`;
  }
  private dropArea() {
    const m = this.hub,
      a = m.agent;
    const limits = takesFiles(m, a) ? m.boxSupport?.attach : undefined;
    const on = !!m.chat.route || !!limits;
    return dropOverlay(
      on,
      on
        ? "Drop to attach"
        : a?.box
          ? "Can't send files"
          : html`Chat is off for <bdi>${a?.label ?? a?.name ?? ""}</bdi>`,
      m.chat.route
        ? `Images and text files · up to ${m.chat.limits.imageBytes >> 20} MB each · ${m.chat.limits.perMessage} per message`
        : a?.box
          ? agentFiles(m, a).below
          : "Turn on chat in ⋯ to send files",
    );
  }
  /** The head's **‹**. Where the list has made way for a file it closes that, and says how many
   * other agents wait: the question of the one on screen is in sight. A subagent's page shows
   * none, so there its agent counts too. */
  private backButton() {
    const m = this.hub,
      sub = subagentOf(m),
      beside = this.beside,
      shown = m.agent && identity(m.agent),
      needs = beside
        ? m.agents.filter((a) => identity(a) !== shown && needsYou(m, a)).length
        : 0;
    return html`<button
      data-testid="back-agents"
      class="icon-btn back"
      aria-label=${beside ? `Back to Agents${needs ? `, ${needWords(needs, shown ? "other " : "")}` : ""}` : sub ? "Close subagent" : "Back to Agents"}
      @click=${() => (beside ? m.closeOver() : sub ? this.leavePage() : this.navigate("/"))}
    >
      ${icon("back")}${needs ? html`<span class="back-count">${needs}</span>` : nothing}
    </button>`;
  }
  private conversation() {
    const deleted = this.hub.deletedBox;
    if (deleted)
      return html`<section class="conversation conv-pane empty">
        <p>${deleted}</p>
        <button class="btn" @click=${() => this.navigate("/")}>
          Back to Agents
        </button>
      </section>`;
    const m = this.hub,
      a = m.agent,
      sub = subagentOf(m),
      box = boxOf(m, a),
      note = box ? conversationBoxNote(m, box) : "";
    if (
      !a &&
      m.route.startsWith("/a/") &&
      (m.ready || (!m.online && m.lostLong))
    )
      return html`<section
        class="conversation conv-pane"
        data-testid="conversation"
      >
        <div class="empty">
          <h2>
            ${m.online && m.authenticated ? "This agent isn't here any more." : "Can't reach the hub."}
          </h2>
          <div class="agent-exits">
            <button class="btn btn-primary" @click=${() => this.navigate("/")}>
              Agents
            </button>
            <button class="btn" @click=${() => this.navigate("/history")}>
              History
            </button>
          </div>
        </div>
      </section>`;
    return html`<section
      class="conversation conv-pane"
      data-testid="conversation"
      data-agent=${a ? `${a.m}/${a.term}` : ""}
      @dragenter=${this.dragEnter}
      @dragleave=${this.dragLeave}
      @dragover=${(event: DragEvent) => {
        if (this.dragFiles) event.preventDefault();
      }}
      @drop=${this.drop}
      @chat-context=${(event: CustomEvent<ChatSlot>) => this.chooseFilter("all", event.detail)}
      @chat-media=${(event: CustomEvent<MediaSelection>) => (this.media = event.detail)}
      @chat-file=${(event: CustomEvent<FileSelection>) => {
        this.fileShown = event.detail;
        this.hub.openFile(event.detail.link);
      }}
      @chat-change=${(event: CustomEvent<ChangePlace>) => this.hub.openChange(event.detail)}
      .inert=${m.over && !this.beside}
    >
      <header class="conv-header">
        ${this.backButton()}
        <div class="conv-title">
          <span class="name"
            ><bdi
              >${sub ? subagentName(sub) : a?.label || a?.name || this.pastName() || "Conversation"}</bdi
            ></span
          >
          <span class="meta"
            >${a ? this.headerStatus(a) : nothing}${a?.managed ? this.managedMeta(a) : nothing}${sub ? this.subagentMeta(sub) : this.whereMeta(a, box, note)}</span
          >
        </div>
        <div
          class="segmented"
          role="group"
          aria-label="View"
          ?hidden=${!!box || !a}
        >
          <button
            data-testid="view-transcript-desktop"
            aria-pressed=${m.view === "transcript"}
            @click=${() => {
              this.dock = "";
              m.setView("transcript");
            }}
          >
            Transcript
          </button>
          <button
            data-testid="view-screen-desktop"
            aria-pressed=${m.view === "screen"}
            @click=${() => m.setView("screen")}
          >
            Screen
          </button>
        </div>
        <button
          class="btn view-toggle"
          ?hidden=${!!box || !a}
          data-testid="view-screen"
          aria-label="Screen"
          title="Screen"
          aria-pressed=${m.view === "screen"}
          @click=${() => {
            this.dock = "";
            m.setView(m.view === "screen" ? "transcript" : "screen");
          }}
        >
          ${icon("term")}
        </button>
        <button
          class="icon-btn"
          aria-label="More"
          aria-haspopup="dialog"
          aria-expanded=${this.promptsOpen}
          @click=${() => {
            this.managerFailed = "";
            this.promptsOpen = true;
          }}
        >
          ${icon("more")}
        </button>
        ${
          sub
            ? html`<button
                class="icon-btn page-close"
                aria-label="Close subagent"
                title="Close (Esc)"
                @click=${() => this.leavePage()}
              >
                ${icon("close")}
              </button>`
            : nothing
        }
      </header>
      ${filterBar(m, (filter) => this.chooseFilter(filter))} ${this.strip()}
      <div class="conversation-body">
        ${this.dragFiles ? this.dropArea() : nothing}
        <hub-transcript
          ?hidden=${m.view !== "transcript"}
          .model=${m}
        ></hub-transcript
        >${m.view === "screen" ? html`<hub-screen .model=${m} .keysOpen=${this.dock === "keys"} .toggleKeys=${() => this.toggleDock()}></hub-screen>` : nothing}
      </div>
      ${this.copyNote()}
      ${
        a
          ? this.composer()
          : sub
            ? subagentDock(sub)
            : this.offered()
              ? this.continueDock()
              : html`<div class="ended">
                  <hub-ask
                    ?hidden=${this.dock === "keys"}
                    @open-keys=${() => {
                      m.setView("screen");
                      this.dock = "keys";
                      m.terminalInput = true;
                    }}
                    .model=${m}
                    .composerFocused=${this.composerFocused}
                    @answer-feedback=${() => {
                      this.feedbackPlaceholder = true;
                      this.querySelector<HTMLTextAreaElement>(
                        "[data-testid=composer-input]",
                      )?.focus();
                    }}
                  ></hub-ask
                  >${
                    // Only what the hub knows to have ended: one read from its files may still run.
                    m.page?.liveness.state === "exited"
                      ? "Ended conversation · "
                      : ""
                  }Read
                  only${
                    this.hostOff()
                      ? html`<p>
                          To continue it here, turn on host agents in
                          noclip.toml.
                        </p>`
                      : nothing
                  }
                </div>`
      }
    </section>`;
  }
  /** Whether the old conversation on screen can go on here. */
  private offered() {
    const offer = this.hub.continues.row(this.hub)?.continue;
    return this.hub.route.startsWith("/c/") && !!offer && "box" in offer;
  }
  private hostOff() {
    const offer = this.hub.continues.row(this.hub)?.continue;
    return this.hub.route.startsWith("/c/") && !!offer && "why" in offer;
  }
  /** Where an old conversation goes on: what's typed stays, and is never sent by itself. */
  private continueDock() {
    const m = this.hub,
      machine = m.machine!,
      key = m.key!,
      tap = m.continues.of(machine, key),
      // A refusal of the hub's is long: it takes the place of what's said before the tap.
      refusal = tap?.trouble?.code ? tap.trouble : undefined;
    return html`<div class="conversation-dock dock">
      <div class="dock-inner">
        ${
          refusal
            ? refusalNote(refusal.text)
            : html`<p class="continue-note">
                Goes on as a host agent: it can do anything you can, without
                asking. Commands from the terminal don’t come along.
              </p>`
        }
        <form class="composer" @submit=${(e: Event) => e.preventDefault()}>
          <textarea
            class="field"
            aria-label="Message the agent"
            data-testid="composer-input"
            .value=${m.draft}
            placeholder="Message the agent…"
            rows="1"
            enterkeyhint="enter"
            @input=${(e: Event) => {
              const el = e.target as HTMLTextAreaElement;
              m.setDraft(el.value);
              this.resizeComposer(el);
            }}
            @keydown=${(e: KeyboardEvent) => {
              this.recallKey(e);
              enterToSend(e, () => {});
            }}
          ></textarea>
          <hub-quote .draft=${m.draftKey}></hub-quote>
          <div class="composer-hint composer-hint--whole composer-resume">
            <p id="composer-hint" role="status">
              ${refusal?.code === "scan_incomplete" ? "" : refusal ? "Continue here to send" : (tap?.trouble?.text ?? "Continue here to send")}
            </p>
            <button
              type="button"
              class="btn btn-quiet"
              data-testid="continue"
              data-once
              ?disabled=${!m.online}
              aria-disabled=${!!tap?.waiting}
              @click=${() => void m.continues.press(m, machine, key)}
            >
              ${tap?.waiting ? "Continuing…" : tap?.trouble?.code === "scan_incomplete" ? "Continue anyway" : "Continue here"}
            </button>
          </div>
          <button
            type="submit"
            class="btn btn-primary send"
            data-testid="composer-send"
            title="Send"
            disabled
          >
            ${icon("send")}<span class="sr-only">Send</span>
          </button>
        </form>
      </div>
    </div>`;
  }
  /** The state as the list says it, then what runs in the background (choice 3). */
  private headerStatus(listed: Agent, all = true) {
    const m = this.hub,
      a = asShown(m, listed),
      state = shownStatus(m, a),
      { since: _, turnStartedAt: __, ...untimed } = a;
    // Only an open turn is timed.
    // In one element, which is cut with "…" where the header is too narrow for them. How full
    // the context is stands after it, and is cut last.
    const near = all ? contextNear(a) : undefined,
      beside = [
        ...(a.mode === "plan" ? ["Plan mode"] : []),
        ...(all ? backgroundCounts(a) : []),
      ];
    return html`${status(state === a.status ? a : { ...untimed, status: state }, m.now)}${beside.length || near ? html`<span class="beside">${beside.length ? html`<span class="counts">${beside.map((part) => html`<span>· ${part}</span>`)}</span>` : nothing}${near ? html`<span class="context-near">· <span class="context-word">Context </span>${near}</span>` : nothing}</span>` : nothing}`;
  }
  /** What a subagent does, as far as that's known, and whose it is. Its agent waiting for the
   * user comes first: on a phone nothing else here says so. */
  private subagentMeta(sub: Subagent) {
    const m = this.hub,
      a = sub.agent,
      state =
        a && needsYou(m, a)
          ? this.headerStatus(a, false)
          : sub.task
            ? html`<span class="status working"
                >${subagentWorking(m, sub)}</span
              >`
            : subagentEnded(sub)
              ? "Ended"
              : "";
    return html`${state}<span class="where"
        >${state ? "· " : ""}Subagent${a ? html` of <bdi>${a.label || a.name}</bdi>` : nothing}</span
      >`;
  }
  /** The name an old conversation's row has in History. */
  private pastName() {
    const row = this.hub.continues.row(this.hub);
    return row?.label || row?.title;
  }
  private whereMeta(a: Agent | undefined, box: Box | undefined, note: string) {
    const m = this.hub;
    // A box's folder is written from its home, as where it was chosen.
    const cwd = a?.cwd && box ? shownFolder(a.cwd) : a?.cwd;
    // By the name the hub reports for its harness, where it does.
    const program = a ? (reportOf(m, a.kind)?.name ?? a.kind) : "History";
    const rest = `· ${program}${cwd ? ` · ${cwd}` : ""}`;
    if (!box) {
      // An old conversation from a terminal of this computer, or else its machine.
      const place =
        !a && m.machine === "local"
          ? "Terminal"
          : placeName(m, m.machine ?? "");
      return html`<span class="where"
        >${a ? "·" : ""} ${place} ${a || place ? rest : rest.slice(2)}</span
      >`;
    }
    // In parts, so that a long label or path is cut and the box's state never is.
    return html`<span class="where where--box"
      ><span class="where-label">· ${boxName(box)}</span>
      ${note ? html`<span>(${note})</span>` : nothing}
      <span class="where-rest"
        ><span
          ><span class="where-program">· ${program}${cwd ? " ·" : ""}</span> ${
            // Cut at its start, so that the folder's own name stays.
            cwd
              ? html`<span class="where-folder"
                  ><bdi dir="ltr">${cwd}</bdi></span
                >`
              : nothing
          }</span
        ></span
      ></span
    >`;
  }
  private managedMeta(a: Agent) {
    if (a.managed?.away)
      return html`<span class="managed">· manager away</span>`;
    const by = a.managed?.by;
    const manager =
      by &&
      this.hub.agents.find(
        (agent) => agent.m === by.m && agent.term === by.term,
      );
    if (!manager)
      return html`<span class="managed" title="Managed">· managed</span>`;
    const label = manager.label || manager.name;
    return html`<span class="managed" title=${`Managed by ${label}`}
      >· managed <span class="by">by <bdi>${label}</bdi></span></span
    >`;
  }
  private emptyConversation() {
    // Its words wait for the list, or they'd change under the reader's eyes.
    if (!this.hub.ready && !this.hub.listed.length)
      return html`<section class="conv-pane desktop-empty"></section>`;
    if (firstAgent(this.hub))
      return html`<section class="conv-pane desktop-empty">
        <div class="empty">
          ${firstAgentButton(this.hub, (path) => this.navigate(path))}
        </div>
      </section>`;
    // With no agents there's nothing to pick.
    if (!this.hub.listed.length)
      return html`<section class="conv-pane desktop-empty"></section>`;
    const needs = this.hub.agents
      .filter((a) => needsYou(this.hub, a))
      .sort(bySince);
    return html`<section class="conv-pane desktop-empty">
      <div class="empty">
        <h2>Pick an agent</h2>
        <p>
          ${needs.length ? needWords(needs.length) : "No agent needs you now"}.
          Alt+↑ and Alt+↓ move through the list.
        </p>
        ${
          needs[0]
            ? html`<button
                class="btn"
                @click=${() => this.navigate(`/a/${needs[0]!.m}/${needs[0]!.term}`)}
              >
                <span>Open <bdi>${needs[0].label || needs[0].name}</bdi></span
                ><kbd class="hint-fine">Alt N</kbd>
              </button>`
            : nothing
        }
      </div>
    </section>`;
  }
  /** The turn the composer's Stop is for, and since when it has stood there. */
  private stopTurn = "";
  private stopSince = 0;
  /** The rows History was last read on from by itself: a page that didn't come isn't asked
   * for again until the button is pressed, or the rows are read anew. */
  private readOnFrom: unknown;
  /** A page of History may have no row to show, as all of it stands in the list: the next is
   * read until one does or there is no more. */
  private readOnHistory() {
    const m = this.hub;
    if (
      m.route !== "/history" ||
      !m.historyNext ||
      m.history === this.readOnFrom ||
      m.historyReading ||
      this.querySelector(".history-row")
    )
      return;
    this.readOnFrom = m.history;
    m.moreHistory();
  }
  protected updated() {
    this.readOnHistory();
    this.hub.commands.look(this.hub, this.hub.agent);
    // On the root itself, for the sizes counted there: a `:has` on the root would cost every
    // letter typed beside a long file a pass over all of it.
    document.documentElement.classList.toggle("with-pane", this.beside);
    this.holdOpener();
    // Only as what it shows changes, so that scrolling through it is left alone.
    const menu = this.querySelector("#command-menu");
    const shown = menu
      ? `${this.fieldNow}\n${this.markedCommand()?.id}\n${menu.textContent}`
      : "";
    if (shown !== this.menuShown) {
      this.menuShown = shown;
      this.showCommand();
    }
    const was = this.beforeStrip,
      log = this.querySelector<HTMLElement>("[data-testid=transcript]");
    // Someone reading further up keeps the text where it is; at the end it stays by itself.
    if (was && log)
      this.querySelector<HubTranscript>("hub-transcript")?.scrollAt(
        was.at + log.getBoundingClientRect().top - was.top,
      );
    // Its agent ended while the screen was up: nothing is there to show, and no toggle back.
    const hub = this.hub;
    if (
      hub.view === "screen" &&
      hub.ready &&
      !hub.agent &&
      /^\/[ac]\//.test(hub.route)
    ) {
      hub.setView("transcript");
      this.requestUpdate();
    }
    const turn =
      this.querySelector<HTMLElement>("[data-testid=composer-stop]")?.dataset
        .turn ?? "";
    if (turn !== this.stopTurn) {
      this.stopTurn = turn;
      this.stopSince = performance.now();
    }
    // The turn ended or the connection dropped under Stop, and a disabled button drops the
    // focus. It stays in the composer: in the field at a desk, where a phone's keyboard would
    // come up, so there on the card.
    const button = this.querySelector<HTMLButtonElement>(".composer .send");
    if (this.stopHadFocus && button?.disabled)
      (matchMedia("(pointer: fine)").matches
        ? this.querySelector<HTMLElement>("[data-testid=composer-input]")
        : button.form
      )?.focus();
    if (this.cursorFor) this.placeCursor();
    const moved = this.hub.route !== this.shownRoute;
    if (moved) void this.returnFocus();
    const field = this.querySelector<HTMLTextAreaElement>(
      "[data-testid=composer-input]",
    );
    // The cursor stayed in the field while another agent's draft came into it.
    if (moved && field && document.activeElement === field) cameByItself(field);
    if (field !== this.composerField) {
      this.composerResize.disconnect();
      if (field) this.composerResize.observe(field);
    }
    if (
      field &&
      (field !== this.composerField || field.value !== this.composerValue)
    )
      this.resizeComposer(field);
    this.composerField = field;
    this.focusPage();
  }
  /** How far the page was scrolled down: Back from a past conversation returns there. */
  private pageTop = 0;
  /** The page the focus was last moved for, or "". */
  private pageFocused = "";
  /** Opening a page moves the focus into it, and leaving gives it back to where it was: the
   * message field's cursor, else the list's button. */
  private focusPage() {
    const page = isPage(this.hub.route) ? this.hub.route : "",
      left = this.pageFocused;
    if (page === left) return;
    this.pageFocused = page;
    const shown = (selector: string) =>
      [...this.querySelectorAll<HTMLElement>(selector)].find((el) =>
        el.checkVisibility(),
      );
    const scroller = this.querySelector(".page-scroll");
    if (scroller && this.pageTop) scroller.scrollTop = this.pageTop;
    if (page)
      shown(
        page === "/history" && matchMedia("(pointer: fine)").matches
          ? "#history-search"
          : ".page-back, .page-close",
      )?.focus({ preventScroll: true });
    else {
      const at = document.activeElement,
        button = shown(`hub-agents [data-page="${left}"]`),
        was = this.typing;
      // Of this time only: a page opened later without the field has nothing to go back to.
      this.typing = undefined;
      // Not from where the reader has gone meanwhile.
      if (at !== document.body && at !== button) return;
      if (!this.backToTyping(was)) button?.focus({ preventScroll: true });
    }
  }
  private backToTyping(was: typeof this.typing) {
    const a = this.hub.agent,
      field = this.querySelector<HTMLTextAreaElement>(
        "[data-testid=composer-input]",
      );
    if (!was || !field || !a || `${a.m}/${a.term}` !== was.agent) return false;
    field.focus({ preventScroll: true });
    field.setSelectionRange(was.from, was.to);
    cameByItself(field);
    return true;
  }
  private historyView() {
    const m = this.hub;
    // What's in the list of agents anyway isn't repeated here, except to a search. What's on
    // screen goes by the search that was answered, not by what's typed since.
    const searched = m.historyFor.trim(),
      searching = searched !== "";
    const rows = searching
      ? m.history
      : m.history.filter((row) => !this.inList(row));
    // Machines that aren't connected and have rows here that can't be opened. This computer's
    // are mostly read from their files all the same.
    const away = m.machines.filter(
      (x) => x.state !== "up" && rows.some((row) => row.m === x.m && !row.open),
    );
    return html`<div class="history-page">
      <label class="sr-only" for="history-search"
        >Search names and folders</label
      ><input
        id="history-search"
        type="search"
        placeholder="Search names and folders…"
        .value=${this.query}
        @input=${(e: Event) => {
          this.query = (e.target as HTMLInputElement).value;
          m.searchHistory(this.query);
        }}
      />
      ${!m.online ? html`<p>Search needs the hub.</p>` : nothing}
      ${away.map((x) => {
        const all = rows.every((row) => row.m !== x.m || !row.open);
        const which = all ? "these" : "the greyed ones";
        // This computer isn't named, and someone who doesn't use herdr would know nothing to do
        // with its name.
        return html`<p class="history-away" role="status">
          ${
            x.m === "local"
              ? `${which[0]!.toUpperCase()}${which.slice(1)} can't be opened now.`
              : `${x.label || x.m} isn't connected, so ${which} can't be opened now.`
          }
        </p>`;
      })}
      ${
        rows.length
          ? html`<div class="history-rows">
              ${rows.map((row) => this.pastRow(row, away))}
            </div>`
          : // Offline nothing can be searched: only the line above says so, also of a search
            // that found nothing before. And nothing is said to be missing while there is more.
            (!m.online && (this.query.trim() || searching)) || m.historyNext
            ? nothing
            : html`<div class="empty">
                <span class="empty-mark">${icon("history")}</span>
                <h2>
                  ${
                    searching
                      ? `Nothing found for “${searched}”`
                      : m.history.length
                        ? "No past conversations"
                        : "No conversations yet"
                  }
                </h2>
                ${
                  searching
                    ? nothing
                    : html`<p>
                        ${m.history.length ? "Search also finds the agents in your list." : "They appear once the hub has seen an agent."}
                      </p>`
                }
                ${this.connection.mock ? html`<small>The mock hub has no saved history.</small>` : nothing}
              </div>`
      }
      ${
        m.historyNext
          ? html`<button
              type="button"
              class="btn history-more"
              ?disabled=${!m.online || m.historyReading}
              aria-busy=${m.historyReading}
              @click=${() => m.moreHistory()}
            >
              Show more
            </button>`
          : nothing
      }
    </div>`;
  }
  /** The box or host agent a History row belongs to, while the hub has it: in the list of agents
   * or taken off it. */
  private rowAgent(row: HistoryRow) {
    return isBoxTarget(row.m)
      ? this.hub.agents.find((a) => a.m === row.m && a.term === row.term)
      : undefined;
  }
  /** Whether the list of agents shows this row's conversation: a box or host agent's, running or
   * not, and a terminal's while it runs. A running one of no listed agent isn't shown there. */
  private inList(row: HistoryRow) {
    const agent = this.rowAgent(row);
    return isBoxTarget(row.m)
      ? !!agent && !agent.removed
      : row.live &&
          this.hub.agents.some((a) => a.m === row.m && a.term === row.term);
  }
  /** A past conversation, as a row of the list: its name, then where it ran and how long ago. */
  private pastRow(row: HistoryRow, away: Machine[]) {
    const m = this.hub;
    const machine = thisComputer(row.m) ? "" : placeName(m, row.m);
    // A box or host agent that the hub still has is opened as itself, where Resume is.
    const agent = this.rowAgent(row);
    const running = agent
      ? agent.driver?.state !== "stopped" && agent.driver?.state !== "failed"
      : row.live;
    // A box's folder is written from its home, as where it was chosen.
    const folder = agent?.box && row.cwd ? shownFolder(row.cwd) : row.cwd;
    const where = [machine, folder].filter(Boolean).join(" · ");
    const failed = agent && driverShown(agent)?.word === "Couldn't start";
    const days = Math.floor((m.now - row.lastSeenAt) / 86_400_000);
    return html`<button
      class=${`row history-row ${!row.open && away.some((x) => x.m === row.m) ? "stale" : ""}`}
      @click=${() => this.navigate(row.live || agent ? `/a/${row.m}/${row.term}` : `/c/${row.m}/${row.key}`)}
    >
      <span class="row-name"
        ><bdi>${row.label || row.title || row.term}</bdi></span
      >
      <span class="row-line2 history-line"
        >${where ? html`<span class="history-where">${where}</span><span>&nbsp;·&nbsp;</span>` : nothing}<span
          >${days > 0 ? `${days}d` : html`<hub-age .since=${row.lastSeenAt} .now=${m.now}></hub-age>`}${running ? " · Running" : failed ? " · Couldn't start" : ""}</span
        ></span
      >
    </button>`;
  }
  private async setHold(clear = false) {
    const model = this.hub;
    const agent = model.agent;
    if (
      !agent?.capabilities?.hold ||
      agent.approvals?.processUnavailable ||
      !model.online ||
      agent.stale ||
      this.holdBusy
    )
      return;
    this.holdBusy = true;
    this.holdFailed = "";
    const entryVersion = model.entryVersion;
    const result = await model.askRequest({
      t: "approvals.set",
      id: model.id(),
      m: agent.m,
      term: agent.term,
      hold: clear ? null : !agent.approvals?.hold,
    });
    if (model.entryVersion !== entryVersion) return;
    this.holdBusy = false;
    this.holdFailed =
      result?.t === "err" && result.code === "approval_process_unavailable"
        ? "Agent process unavailable"
        : result?.t === "ok"
          ? ""
          : "Failed";
  }
  private async setManager(select: HTMLSelectElement, by?: AgentRef) {
    const m = this.hub;
    const agent = m.agent;
    if (!agent || !m.online || agent.stale || this.managerPending !== undefined)
      return;
    this.managerPending = select.value;
    this.managerFailed = "";
    const entryVersion = m.entryVersion;
    const result = await m.askRequest({
      t: "agent.manage",
      id: m.id(),
      m: agent.m,
      term: agent.term,
      ...(by ? { managed: true, by } : { managed: false }),
    });
    if (m.entryVersion !== entryVersion) return;
    this.managerPending = undefined;
    if (result?.t === "ok") {
      this.promptsOpen = false;
      return;
    }
    select.value = m.agent?.managed?.by ? agentKey(m.agent.managed.by) : "";
    const code = result?.t === "err" ? result.code : "";
    this.managerFailed =
      code === "other_machine"
        ? "Pick an agent on the same computer."
        : code === "self"
          ? "An agent can't manage itself."
          : code === "cycle"
            ? "They would end up managing each other."
            : code === "unknown_manager"
              ? "That agent isn't running."
              : "Failed";
  }
  private managerPicker(agent: Agent) {
    const m = this.hub;
    const lookup = new Map(m.agents.map((a) => [agentKey(a), a]));
    const label = (a: Agent) => a.label || a.name;
    const candidates = m.listed
      .filter(
        (a) =>
          a.m === agent.m &&
          a.box?.box === agent.box?.box &&
          !a.stale &&
          !a.outcome &&
          !managerChainIncludes(lookup, a, agent),
      )
      .sort((a, b) =>
        label(a).localeCompare(label(b), undefined, { sensitivity: "base" }),
      );
    const current = agent.managed?.by ? agentKey(agent.managed.by) : "";
    const manager = current && candidates.find((a) => agentKey(a) === current);
    const busy = this.managerPending !== undefined;
    const selected = this.managerPending ?? current;
    const explanation =
      agent.managed?.away || (current && !manager)
        ? `Its manager isn't running. After a minute away, ${agent.name} counts as yours again until it's back.`
        : manager
          ? `${label(manager)} watches ${agent.name}. It stays out of Needs you and only pushes chat. They can message each other.`
          : `Pick an agent to watch ${agent.name}. A managed agent leaves Needs you and only pushes chat.`;
    return html`<div class="manager-row">
      <label class="label" for="manager-select">Managed by</label>
      <select
        id="manager-select"
        data-testid="manager-select"
        aria-describedby="manager-explain"
        aria-busy=${busy}
        ?disabled=${!m.online || agent.stale || busy}
        .value=${live(selected)}
        @change=${(event: Event) => {
          const select = event.currentTarget as HTMLSelectElement;
          const candidate = lookup.get(select.value);
          if (!select.value || candidate)
            void this.setManager(
              select,
              candidate && { m: candidate.m, term: candidate.term },
            );
        }}
      >
        <option value="" ?selected=${selected === ""}>Nobody (yours)</option>
        ${candidates.map((a) => {
          const key = agentKey(a);
          return html`<option value=${key} ?selected=${selected === key}>
            ${label(a)}
          </option>`;
        })}
        ${current && !manager ? html`<option value=${current} ?selected=${selected === current} disabled>Not running</option>` : nothing}
      </select>
      <span class="explain" id="manager-explain">${explanation}</span>
      ${this.managerFailed ? html`<span class="switch-status switch-status--danger" role="status" data-testid="manager-status">${this.managerFailed}</span>` : nothing}
    </div>`;
  }
  /** Open for the agent on screen, for as long as its model can be changed. */
  private modelPicker() {
    const m = this.hub,
      a = m.agent;
    return a && m.picking.get() === `${a.m}/${a.term}` && takesModel(m, a)
      ? html`<hub-model-picker
          .model=${m}
          .m=${a.m}
          .term=${a.term}
          @close=${() => m.picking.set(undefined)}
        ></hub-model-picker>`
      : nothing;
  }
  /** Leaves the file for the agent's message field, the cursor in it. */
  private async write(to: { m: string; term: string }) {
    const field = () =>
      this.querySelector<HTMLTextAreaElement>("[data-testid=composer-input]");
    const a = this.hub.agent;
    if (a && identity(a) === identity(to)) {
      // Beside the file the field is there already, and the file stays.
      if (this.beside) return field()?.focus({ preventScroll: true });
      // At once, within the tap, or a phone wouldn't bring up its keyboard.
      const conversation = this.querySelector<HTMLElement>(
        "[data-testid=conversation]",
      );
      if (conversation) conversation.inert = false;
      field()?.focus({ preventScroll: true });
      this.hub.closeOver();
    } else {
      // From a subagent's page, whose words go to its agent.
      this.navigate(`/a/${to.m}/${to.term}`);
      await this.updateComplete;
      field()?.focus({ preventScroll: true });
    }
  }
  private commentsSheet() {
    const open = this.commentsFor,
      a = this.hub.agent;
    // Not over another screen than the one whose chip was pressed.
    if (!open || !a || identity(a) !== identity(open.a)) return nothing;
    return html`<hub-comments-sheet
      .model=${this.hub}
      .m=${a.m}
      .term=${a.term}
      .chip=${open.chip}
      @chat-file=${(event: CustomEvent<FileSelection>) => {
        this.fileShown = event.detail;
        this.hub.openFile(event.detail.link);
      }}
      @chat-change=${(event: CustomEvent<ChangePlace>) => this.hub.openChange(event.detail)}
      @close=${() => (this.commentsFor = undefined)}
    ></hub-comments-sheet>`;
  }
  private sheets() {
    const m = this.hub;
    if (!this.healthOpen && !this.promptsOpen) return nothing;
    this.menuPrompts ??= m.page?.events.filter(
      (e) => e.kind === "user" && e.source === "prompt" && !isNotice(e),
    );
    const prompts = this.menuPrompts ?? [];
    return html`<div
      class=${this.healthOpen ? "sheet-backdrop" : "sheet-backdrop sheet-backdrop--menu"}
      @click=${() => {
        this.healthOpen = false;
        this.closeMenu();
      }}
    >
      <section
        role="dialog"
        aria-modal="true"
        tabindex="-1"
        aria-label=${this.healthOpen ? "Connection details" : "Conversation"}
        class=${this.healthOpen ? "sheet" : "sheet chat-sheet"}
        @click=${(e: Event) => e.stopPropagation()}
        @keydown=${(e: KeyboardEvent) => {
          if (!this.healthOpen) this.menuKeys(e);
          if (e.key === "Escape") {
            e.preventDefault();
            this.healthOpen = false;
            this.closeMenu();
          }
        }}
      >
        <div class="sheet-handle"></div>
        ${
          !this.healthOpen && m.agent?.chat
            ? html`<div class="chat-sheet-head">
                <span><bdi>${m.agent.label || m.agent.name}</bdi></span>
              </div>`
            : nothing
        }
        <button
          class="sheet-close icon-button"
          aria-label="Close dialog"
          autofocus
          @click=${() => {
            this.healthOpen = false;
            this.closeMenu();
          }}
        >
          ${icon("close")}
        </button>
        ${!this.healthOpen && m.agent?.box ? this.nameRow(m.agent) : nothing}
        ${this.healthOpen ? nothing : this.contextRow()}
        ${
          this.healthOpen
            ? html`<h2>Connection</h2>
                ${
                  boxPreview
                    ? html`<p data-testid="simulated-health">
                        Simulated: this preview has no hub connection. Its
                        delays say nothing about real latency.
                      </p>`
                    : html`<p>
                        ${m.online ? "Connected to the hub" : this.connection.label + " · changes are held on this device"}
                      </p>`
                }
                <p class="muted" ?hidden=${boxPreview}>
                  ${m.rtt ? `Round trip ${m.rtt} ms · median ${Math.round(this.connection.health?.median ?? m.rtt)} ms · p90 ${Math.round(this.connection.health?.p90 ?? m.rtt)} ms · ` : ""}${m.slow ? "Slow connection" : "Normal bandwidth"}
                </p>
                <button
                  class="primary"
                  ?disabled=${!m.online}
                  @click=${() => {
                    m.send({ t: "resume", id: m.id() });
                    this.healthOpen = false;
                  }}
                >
                  Resync
                </button>`
            : html`${chatSwitch(m)}${this.workRow()}
                <section class="sheet-prompts">
                  <h2>Jump to prompt</h2>
                  ${
                    // Only a page from the conversation's start can say there are none.
                    m.page?.fromStart && !prompts.length
                      ? html`<p class="sheet-none">No prompts yet.</p>`
                      : nothing
                  }
                  <div class="prompt-list">
                    ${prompts.map((e) => {
                      const at = Date.parse(e.ts ?? "");
                      return html`<button
                        class="prompt-row"
                        @click=${() => {
                          this.closeMenu();
                          void this.querySelector<HubTranscript>(
                            "hub-transcript",
                          )?.jumpTo(e.id);
                        }}
                      >
                        <span class="prompt-words"
                          >${e.kind === "user" && e.from ? (sender(e.from) ? html`← <bdi>${sender(e.from)}</bdi>: ` : "Sender unknown: ") : nothing}${"text" in e ? e.text : "Prompt"}</span
                        >
                        ${m.agent?.chat && e.ts && Number.isFinite(at) ? html`<time datetime=${e.ts}>${time(at)}</time>` : nothing}
                      </button>`;
                    })}
                  </div>
                </section>
                ${
                  // Box agents start in the mode that doesn't ask, and noclip can't answer a box
                  // agent's approvals yet (Questions in the first slice), so the switch would do
                  // nothing. It comes back with answers, in the second slice.
                  m.agent?.capabilities?.hold && !m.agent.box
                    ? html`<button
                          type="button"
                          class="switch-row"
                          role="switch"
                          data-testid="hold-switch"
                          aria-checked=${!!m.agent.approvals?.hold}
                          aria-busy=${this.holdBusy}
                          aria-disabled=${!m.online || m.agent.stale || m.agent.approvals?.processUnavailable || this.holdBusy}
                          @click=${() => void this.setHold()}
                        >
                          <span class="label">Hold approvals for noclip</span
                          ><span class="switch" aria-hidden="true"></span>
                          <span class="explain"
                            >${m.agent.name}’s command approvals wait up to 10
                            minutes for your
                            devices.${m.agent.capabilities.holdShowsDialog ? ` ${m.agent.harnessName ?? "The agent"} may show a dialog during the hold.` : ""}${m.agent.approvals?.overridden ? html`<br />Overrides the ${m.agent.harnessName ?? "agent"} default (${m.agent.approvals.defaultHold ? "on" : "off"}).` : nothing}</span
                          >
                          ${this.holdFailed || m.agent.approvals?.processUnavailable ? html`<span class="switch-status switch-status--danger" role="status">${this.holdFailed || "Agent process unavailable"}</span>` : nothing}</button
                        >${
                          m.agent.approvals?.overridden
                            ? html`<button
                                type="button"
                                class="btn btn-quiet"
                                data-testid="hold-default"
                                ?disabled=${!m.online || m.agent.stale || m.agent.approvals.processUnavailable || this.holdBusy}
                                @click=${() => void this.setHold(true)}
                              >
                                Use the default
                              </button>`
                            : nothing
                        }`
                    : nothing
                }
                ${m.agent && !isBoxTarget(m.agent.m) ? this.managerPicker(m.agent) : nothing}
                ${this.sheetEnd()}`
        }
      </section>
    </div>`;
  }
  /** What an agent has worked on: the changes it presented, listed in a sheet of their own,
   * and, of a host agent, its folder's files. */
  private workRow() {
    const m = this.hub,
      a = m.agent;
    if (!a?.box) return nothing;
    const host = boxOf(m, a)?.kind === "host";
    const changes = host ? m.boxSupport?.changes : m.boxSupport?.boxChanges;
    const browse = host && m.boxSupport?.browse;
    if (!changes && !browse) return nothing;
    return html`<div class="sheet-changes">
      ${
        changes
          ? html`<button
              type="button"
              class="btn btn-quiet"
              @click=${() => {
                this.closeMenu();
                this.changesOf = { box: a.box!.box, agent: a.box!.agent };
              }}
            >
              ${icon("diff")}Changes
            </button>`
          : nothing
      }
      ${
        browse
          ? html`<button
              type="button"
              class="btn btn-quiet"
              @click=${() => {
                this.closeMenu();
                m.openFiles({
                  folder: shownFolder(a.cwd ?? ""),
                  m: a.m,
                  term: a.term,
                });
              }}
            >
              ${icon("folder")}Files
            </button>`
          : nothing
      }
    </div>`;
  }
  private heldContext:
    { of: string; says: ReturnType<typeof contextSays> } | undefined;
  /** How full its context is, under the name. While ⋯ is open only its words change: a line
   * that came or went would move the rows under a finger or a pointer. */
  private contextRow() {
    const a = this.hub.agent;
    if (!this.promptsOpen || !a) return nothing;
    const of = `${a.m}/${a.term}`,
      now = contextSays(a);
    if (this.heldContext?.of !== of) this.heldContext = { of, says: now };
    else if (this.heldContext.says && now) this.heldContext.says = now;
    const says = this.heldContext.says;
    return says
      ? html`<p class="sheet-context">${says[0]} <span>${says[1]}</span></p>`
      : nothing;
  }
  /** The whole name of an agent that noclip started, which the header may cut, and Rename. */
  private nameRow(a: Agent) {
    return html`<div class="sheet-name">
      <bdi>${a.name}</bdi>
      <button
        type="button"
        class="btn btn-quiet"
        @click=${() => {
          this.closeMenu();
          this.renaming = { m: a.m, term: a.term };
        }}
      >
        ${icon("edit")}Rename
      </button>
    </div>`;
  }
  /** One tap, unless the Stop would end work or drop messages: then its sheet comes first. */
  private stopAndResume(a: Agent) {
    const m = this.hub;
    if (unfinishedWork(a) || messagesWait(m, a))
      this.agentStop = { ...a.box!, resume: true };
    else m.catchUps.press(m, a);
  }
  private get stoppable() {
    const m = this.hub;
    return !!stoppableAgent(m, m.agent) && !m.agentStops.of(m.agent!)?.waiting;
  }
  /** What leaves this app's hands, apart from the rest of ⋯. The Stop comes last: it ends the
   * agent, so it isn't what the finger finds first. */
  private sheetEnd() {
    const m = this.hub,
      { terminal, stop, remove } = this.menuHas;
    if (!terminal && !stop && !remove) return nothing;
    return html`<div class="sheet-end">
      ${
        terminal
          ? html`<button
              type="button"
              class="btn btn-quiet"
              ?disabled=${!forTerminal(m, m.agent)}
              @click=${() => {
                this.closeMenu();
                this.terminalFor = m.agent!.box;
              }}
            >
              ${icon("term")}Continue in a terminal…
            </button>`
          : nothing
      }
      ${
        stop
          ? html`<button
              type="button"
              class="btn btn-quiet sheet-stop"
              ?disabled=${!m.online || !this.stoppable}
              @click=${() => {
                this.closeMenu();
                this.agentStop = m.agent!.box;
              }}
            >
              ${icon("end")}Stop agent…
            </button>`
          : nothing
      }
      ${remove && m.agent ? this.removeRow(m.agent) : nothing}
    </div>`;
  }
  /** Takes an ended agent off the list, at one press, or puts it back. */
  private removeRow(a: Agent) {
    const m = this.hub;
    return html`<button
        type="button"
        class="btn btn-quiet"
        ?disabled=${!m.online || !removableAgent(m, a)}
        @click=${() => void this.setRemoved(!a.removed)}
      >
        ${a.removed ? html`${icon("plus")}Put back in list` : html`${icon("history")}Remove from list`}
      </button>
      ${a.removed ? nothing : html`<p class="sheet-after">It stays in History.</p>`}`;
  }
  private async setRemoved(removed: boolean) {
    const m = this.hub,
      a = m.agent;
    if (!a?.box || !a.driver?.run) return;
    const at = m.entryVersion,
      // As the list calls it: a refusal may come when another agent is on screen.
      name = a.label || a.name;
    this.closeMenu();
    const reply = await m.askRequest({
      t: "agent.remove",
      id: m.id(),
      box: a.box,
      run: a.driver.run,
      removed,
    });
    if (reply?.t === "ok") {
      // Back to the list, unless the user has gone elsewhere meanwhile.
      if (removed && m.entryVersion === at) this.navigate("/");
    }
    // Where it runs again, the list shows that, and nothing is said.
    else if (reply?.t === "err" && reply.code !== "agent_state")
      m.error = `Couldn't ${removed ? `remove ${name}` : `put ${name} back`}. The hub's log says why.`;
  }
  protected render() {
    const m = this.hub,
      starting = m.route === newAgent,
      conversation =
        starting || m.route.startsWith("/a/") || m.route.startsWith("/c/"),
      // On a phone, where one screen shows at a time, it's the list.
      alone = !conversation && !isPage(m.route);
    if (this.connection.phase === "pair" || this.connection.phase === "paired")
      return html`<main class="app-shell">
        <hub-pairing .connection=${this.connection}></hub-pairing>
      </main>`;
    if (this.connection.phase === "update")
      return html`<main class="app-shell standard-page" role="status">
        <h1>Updating noclip…</h1>
        <p>
          This app needs the latest version.
          ${this.connection.health?.error ?? "Reloading when the update is ready."}
        </p>
        <button
          data-once
          aria-busy=${this.connection.reloading}
          @click=${() => void this.reload()}
        >
          ${this.connection.reloading ? "Reloading…" : "Reload"}
        </button>
        ${this.reloadFailed ? html`<p role="alert">${this.reloadFailed}</p>` : nothing}
      </main>`;
    const beside = this.beside;
    document.title = `noclip · ${m.agent?.name ?? (m.route === "/history" ? "History" : m.route === "/settings" ? "Settings" : starting ? "New agent" : "Agents")}`;
    return html`<main
        class=${`app-shell ${conversation ? "in-conversation" : ""} ${beside ? "with-pane" : ""}`}
      >
        ${
          boxPreview
            ? html`<div class="preview-banner" data-testid="preview-banner">
                <span><b>Preview</b> · simulated boxes</span>
                <button
                  class="btn btn-quiet"
                  @click=${async () => {
                    m.error = "";
                    this.resets?.postMessage("halt");
                    const erased = await m.storage.erase();
                    this.resets?.postMessage("reload");
                    if (!erased) {
                      m.error =
                        "Reset couldn't clear this preview's saved data. Close other preview tabs, then try Reset again.";
                      return;
                    }
                    m.clearLocal();
                    location.replace("/?mock=1&scenario=boxes");
                  }}
                >
                  Reset
                </button>
              </div>`
            : nothing
        }
        <p class="sr-only" role="status" aria-live="polite">
          ${m.agent ? `${m.agent.name}: ${m.agent.box ? statusWord({ ...asShown(m, m.agent), status: shownStatus(m, m.agent) }) : stateWord(m.agent.status)}` : m.listed.length ? needWords(m.agents.filter((a) => needsYou(m, a)).length) : m.ready ? "No agents running" : ""}
        </p>
        ${m.ready ? html`<span class="sr-only ready-marker" data-testid="app-ready" aria-label="noclip ready">noclip</span>` : nothing}
        ${
          m.error
            ? html`<div role="alert" aria-live="assertive" class="app-error">
                ${m.error}<button
                  class="text-button"
                  @click=${() => {
                    m.error = "";
                  }}
                >
                  Dismiss
                </button>
              </div>`
            : nothing
        }
        ${m.storage.warning ? html`<p role="status">${m.storage.warning}</p>` : nothing}
        <div class="app-content">
          <aside
            class=${`desktop-agents ${alone ? "desktop-agents--alone" : ""}`}
          >
            <hub-agents
              .model=${m}
              .health=${this.connection.label}
              .navigate=${(path: string) => this.navigate(path)}
              .showHealth=${() => {
                this.healthOpen = true;
              }}
              .reload=${() => void this.reload()}
              .reloading=${this.connection.reloading}
            ></hub-agents>
          </aside>
          ${
            starting
              ? html`<hub-new-agent
                  .model=${m}
                  .back=${() => this.navigate("/")}
                  .close=${() => this.leavePage()}
                  .dragging=${this.dragFiles}
                  @dragenter=${this.dragEnter}
                  @dragleave=${this.dragLeave}
                  @dragover=${(event: DragEvent) => {
                    if (this.dragFiles) event.preventDefault();
                  }}
                  @drop=${this.drop}
                ></hub-new-agent>`
              : conversation
                ? this.conversation()
                : m.route === "/settings"
                  ? this.page(
                      "Settings",
                      html`<hub-settings
                        .model=${m}
                        .connection=${this.connection}
                        .showHealth=${() => {
                          this.healthOpen = true;
                        }}
                        .reload=${this.reloadInSettings}
                      ></hub-settings>`,
                    )
                  : m.route === "/history"
                    ? this.page("History", this.historyView())
                    : this.emptyConversation()
          }
        </div>
      </main>
      ${beside ? html`<hub-pane-divider class="pane-divider"></hub-pane-divider>` : nothing}${this.renaming ? html`<hub-rename-sheet .model=${m} .m=${this.renaming.m} .term=${this.renaming.term} @close=${() => (this.renaming = undefined)}></hub-rename-sheet>` : nothing}${this.agentStop ? html`<hub-agent-stop-sheet .model=${m} .box=${this.agentStop.box} .agent=${this.agentStop.agent} .resume=${!!this.agentStop.resume} @close=${() => (this.agentStop = undefined)}></hub-agent-stop-sheet>` : nothing}${this.changesOf ? html`<hub-changes-sheet .model=${m} .box=${this.changesOf.box} .agent=${this.changesOf.agent} @close=${() => (this.changesOf = undefined)}></hub-changes-sheet>` : nothing}${m.agent?.box && m.leftEnds.of(m.agent).open ? html`<hub-left-sheet .model=${m} .m=${m.agent.m} .term=${m.agent.term} @close=${() => m.leftEnds.close(m.agent!)}></hub-left-sheet>` : nothing}${this.terminalFor ? html`<hub-terminal-sheet .model=${m} .box=${this.terminalFor.box} .agent=${this.terminalFor.agent} @close=${() => (this.terminalFor = undefined)}></hub-terminal-sheet>` : nothing}${this.boxSheet ? html`<hub-box-sheet .model=${m} .box=${this.boxSheet} .copy=${this.boxSheetCopy} .folders=${this.boxSheetFolders} @close=${() => (this.boxSheet = "")}></hub-box-sheet>` : nothing}${this.newBox ? html`<hub-new-box .model=${m} @close=${() => (this.newBox = false)}></hub-new-box>` : nothing}${this.sheets()}${this.modelPicker()}${this.commentsSheet()}<hub-chat-viewer
        .selection=${this.media}
        .model=${m}
        @close=${() => (this.media = undefined)}
      ></hub-chat-viewer
      ><hub-files-view
        .model=${m}
        .place=${m.files}
        .covered=${!!m.file || !!m.change}
        @close=${() => m.closeOver()}
        @chat-file=${(event: CustomEvent<FileSelection>) => {
          this.fileShown = event.detail;
          m.openFile(event.detail.link);
        }}
      ></hub-files-view
      ><hub-file-view
        .model=${m}
        .selection=${this.fileSelection()}
        .back=${m.overBack}
        @close=${() => (m.overBack ? m.backOver() : m.closeOver())}
        @open-folder=${(
          event: CustomEvent<{ folder: string; replace: boolean }>,
        ) => {
          // Its comments go to the agent on screen.
          const a = m.agent ?? subagentOf(m)?.agent;
          m.openFiles(
            {
              folder: shownFolder(event.detail.folder),
              m: a?.m ?? "",
              term: a?.term ?? "",
            },
            !event.detail.replace,
          );
        }}
        @write-message=${(event: CustomEvent<{ m: string; term: string }>) =>
          void this.write(event.detail)}
      ></hub-file-view
      ><hub-change-view
        .model=${m}
        .place=${m.change}
        .back=${m.overBack}
        @close=${() => (m.overBack ? m.backOver() : m.closeOver())}
        @write-message=${(event: CustomEvent<{ m: string; term: string }>) =>
          void this.write(event.detail)}
      ></hub-change-view>`;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-app": HubApp;
  }
}
