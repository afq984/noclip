import { Signal } from "signal-polyfill";
import type {
  Agent,
  ApprovalDefault,
  Box,
  Device,
  Diff,
  Frame,
  HistoryRow,
  HubMessage,
  Machine,
  Page,
  Rules,
} from "../shared/protocol.ts";
import type { FilePlace } from "../shared/chat.ts";
import type { Pending, InputNotice } from "./model.ts";

/** What a hub that runs boxes says of them in its welcome. */
export type BoxSupport = NonNullable<
  Extract<HubMessage, { t: "welcome" }>["boxes"]
>;

/** The file that a history entry has over its screen, if it has one. */
export function fileOf(state: unknown): FilePlace | undefined {
  const file = (state as { file?: Partial<FilePlace> } | null)?.file;
  return typeof file?.machine === "string" && typeof file.path === "string"
    ? (file as FilePlace)
    : undefined;
}

/** The folder that's browsed, as the app shows one, and whose files they are: the agent that its
 * comments go to, or none. `box`: it's a folder of this box, and else of the host. */
export type FilesPlace = {
  folder: string;
  m: string;
  term: string;
  box?: string;
};

/** The folder that a history entry has over its screen, if it has one. */
export function filesOf(state: unknown): FilesPlace | undefined {
  const files = (state as { files?: Partial<FilesPlace> } | null)?.files;
  return typeof files?.folder === "string" &&
    typeof files.m === "string" &&
    typeof files.term === "string" &&
    (files.box === undefined || typeof files.box === "string")
    ? (files as FilesPlace)
    : undefined;
}
/** Whether what's over the screen lies on the folder under it. */
export const backOf = (state: unknown) =>
  !!(state as { back?: boolean } | null)?.back;
/** How many history entries what's over the screen has taken. */
export const depthOf = (state: unknown) =>
  (state as { depth?: number } | null)?.depth ?? 1;

/** A revision of a presented change (api.md, "Presented changes"), as the pane is asked for it.
 * `title` heads it until it's read. */
export type ChangePlace = {
  box: string;
  change: string;
  revision: number;
  title: string;
  /** The newest revision known where this one was chosen. */
  latest?: number;
  /** A comment to bring into view. */
  comment?: string;
};

/** The change that a history entry has over its screen, if it has one. */
export function changeOf(state: unknown): ChangePlace | undefined {
  const change = (state as { change?: Partial<ChangePlace> } | null)?.change;
  return typeof change?.box === "string" &&
    typeof change.change === "string" &&
    typeof change.revision === "number" &&
    typeof change.title === "string"
    ? (change as ChangePlace)
    : undefined;
}

/** Observable values only: no DOM, timers, transport or persistence. */
export class HubState {
  private _inputNotices = new Signal.State<Record<string, InputNotice>>({});
  get inputNotices() {
    return this._inputNotices.get();
  }
  set inputNotices(value: Record<string, InputNotice>) {
    this._inputNotices.set(value);
  }
  private _interrupting = new Signal.State<Record<string, boolean>>({});
  get interrupting() {
    return this._interrupting.get();
  }
  set interrupting(value: Record<string, boolean>) {
    this._interrupting.set(value);
  }
  private _agents = new Signal.State<Agent[]>([]);
  get agents() {
    return this._agents.get();
  }
  set agents(value: Agent[]) {
    this._agents.set(value);
  }
  private _approvalDefaults = new Signal.State<ApprovalDefault[]>([]);
  get approvalDefaults() {
    return this._approvalDefaults.get();
  }
  set approvalDefaults(value: ApprovalDefault[]) {
    this._approvalDefaults.set(value);
  }
  private _machines = new Signal.State<Machine[]>([]);
  get machines() {
    return this._machines.get();
  }
  set machines(value: Machine[]) {
    this._machines.set(value);
  }
  /** From the last welcome; absent when the hub can't run boxes. */
  private _boxSupport = new Signal.State<BoxSupport | undefined>(undefined);
  get boxSupport() {
    return this._boxSupport.get();
  }
  set boxSupport(value: BoxSupport | undefined) {
    this._boxSupport.set(value);
  }
  private _boxes = new Signal.State<Box[]>([]);
  get boxes() {
    return this._boxes.get();
  }
  set boxes(value: Box[]) {
    this._boxes.set(value);
  }
  private _pages = new Signal.State(new Map<string, Page>());
  get pages() {
    return this._pages.get();
  }
  set pages(value: ReturnType<typeof this._pages.get>) {
    this._pages.set(value);
  }
  private _frames = new Signal.State(new Map<string, Frame>());
  get frames() {
    return this._frames.get();
  }
  set frames(value: ReturnType<typeof this._frames.get>) {
    this._frames.set(value);
  }
  private _drafts = new Signal.State<Record<string, string>>({});
  get drafts() {
    return this._drafts.get();
  }
  set drafts(value: Record<string, string>) {
    this._drafts.set(value);
  }
  private _read = new Signal.State<Record<string, number>>({});
  get read() {
    return this._read.get();
  }
  set read(value: Record<string, number>) {
    this._read.set(value);
  }
  private _folded = new Signal.State<Record<string, boolean>>({
    managed: true,
  });
  get folded() {
    return this._folded.get();
  }
  set folded(value: Record<string, boolean>) {
    this._folded.set(value);
  }
  private _pending = new Signal.State<Pending[]>([]);
  get pending() {
    return this._pending.get();
  }
  set pending(value: Pending[]) {
    this._pending.set(value);
  }
  private _historyFor = new Signal.State("");
  /** What was searched for where `history` was answered: "" for all of it. */
  get historyFor() {
    return this._historyFor.get();
  }
  set historyFor(value: string) {
    this._historyFor.set(value);
  }
  private _historyNext = new Signal.State("");
  /** Where the rows after `history` begin, as the hub says it: "" where there are none. */
  get historyNext() {
    return this._historyNext.get();
  }
  set historyNext(value: string) {
    this._historyNext.set(value);
  }
  private _historyReading = new Signal.State(false);
  /** Rows are asked for and not all here. */
  get historyReading() {
    return this._historyReading.get();
  }
  set historyReading(value: boolean) {
    this._historyReading.set(value);
  }
  private _history = new Signal.State<HistoryRow[]>([]);
  get history() {
    return this._history.get();
  }
  set history(value: HistoryRow[]) {
    this._history.set(value);
  }
  private _devices = new Signal.State<Device[]>([]);
  get devices() {
    return this._devices.get();
  }
  set devices(value: Device[]) {
    this._devices.set(value);
  }
  private _rules = new Signal.State<Rules | undefined>(undefined);
  get rules() {
    return this._rules.get();
  }
  set rules(value: Rules | undefined) {
    this._rules.set(value);
  }
  private _entryVersion = new Signal.State(0);
  get entryVersion() {
    return this._entryVersion.get();
  }
  set entryVersion(value: number) {
    this._entryVersion.set(value);
  }
  private _file = new Signal.State<FilePlace | undefined>(
    typeof history === "undefined" ? undefined : fileOf(history.state),
  );
  /** The file shown over the screen. It is kept in the history entry, so Back closes it, Forward
   * opens it again and a reload brings it back. */
  get file() {
    return this._file.get();
  }
  set file(value: FilePlace | undefined) {
    this._file.set(value);
  }
  private _change = new Signal.State<ChangePlace | undefined>(
    typeof history === "undefined" ? undefined : changeOf(history.state),
  );
  /** The presented change shown where a file would be, and kept as one is. */
  get change() {
    return this._change.get();
  }
  set change(value: ChangePlace | undefined) {
    this._change.set(value);
  }
  private _files = new Signal.State<FilesPlace | undefined>(
    typeof history === "undefined" ? undefined : filesOf(history.state),
  );
  /** The folder shown there, to browse. With a file, the file lies over it. */
  get files() {
    return this._files.get();
  }
  set files(value: FilesPlace | undefined) {
    this._files.set(value);
  }
  private _overBack = new Signal.State(
    typeof history === "undefined" ? false : backOf(history.state),
  );
  /** The file or change lies on that folder, so that what closes it goes back to it. */
  get overBack() {
    return this._overBack.get();
  }
  set overBack(value: boolean) {
    this._overBack.set(value);
  }
  private _deletedChanges = new Signal.State<ReadonlySet<string>>(new Set());
  /** The changes deleted here, as `box/change`: their cards say so before the hub does. */
  get deletedChanges() {
    return this._deletedChanges.get();
  }
  set deletedChanges(value: ReadonlySet<string>) {
    this._deletedChanges.set(value);
  }
  private _goneElsewhere = new Signal.State<ReadonlySet<string>>(new Set());
  /** Those of them that the hub said another connection deleted: what shows one says so. A
   * deletion made here closes it instead. */
  get goneElsewhere() {
    return this._goneElsewhere.get();
  }
  set goneElsewhere(value: ReadonlySet<string>) {
    this._goneElsewhere.set(value);
  }
  /** A file, a change or a folder is over the screen, or beside the conversation. */
  get over() {
    return !!(this.file || this.change || this.files);
  }
  private _terminalInput = new Signal.State(false);
  get terminalInput() {
    return this._terminalInput.get();
  }
  set terminalInput(value: boolean) {
    this._terminalInput.set(value);
  }
  private _fetched = new Signal.State(
    new Map<
      string,
      { text?: string; diff?: Diff; total?: number; loaded?: number }
    >(),
  );
  get fetched() {
    return this._fetched.get();
  }
  set fetched(value: ReturnType<typeof this._fetched.get>) {
    this._fetched.set(value);
  }
  private _route = new Signal.State<string>(
    typeof location === "undefined" ? "/" : location.pathname,
  );
  get route() {
    return this._route.get();
  }
  set route(value: string) {
    this._route.set(value);
  }
  private _view = new Signal.State<"transcript" | "screen">(
    typeof location !== "undefined" &&
      new URLSearchParams(location.search).get("view") === "screen"
      ? "screen"
      : "transcript",
  );
  get view() {
    return this._view.get();
  }
  set view(value: "transcript" | "screen") {
    this._view.set(value);
  }
  private _online = new Signal.State<boolean>(false);
  get online() {
    return this._online.get();
  }
  set online(value: boolean) {
    this._online.set(value);
  }
  private _lostAt = new Signal.State<number | undefined>(undefined);
  /** When this page lost its connection, while it has none. */
  get lostAt() {
    return this._lostAt.get();
  }
  set lostAt(value: number | undefined) {
    this._lostAt.set(value);
  }
  private _lostLong = new Signal.State<boolean>(false);
  /** There has been no connection for long enough to say so: a hub's restart is over sooner. */
  get lostLong() {
    return this._lostLong.get();
  }
  set lostLong(value: boolean) {
    this._lostLong.set(value);
  }
  private _ready = new Signal.State<boolean>(false);
  get ready() {
    return this._ready.get();
  }
  set ready(value: boolean) {
    this._ready.set(value);
  }
  private _authenticated = new Signal.State<boolean>(false);
  get authenticated() {
    return this._authenticated.get();
  }
  set authenticated(value: boolean) {
    this._authenticated.set(value);
  }
  private _clock = new Signal.State({
    server: Date.now(),
    receivedAt: Date.now(),
  });
  get now() {
    const clock = this._clock.get();
    return clock.server + Date.now() - clock.receivedAt;
  }
  set now(value: number) {
    this._clock.set({ server: value, receivedAt: Date.now() });
  }
  private _error = new Signal.State<string | (() => string)>("");
  get error(): string {
    const value = this._error.get();
    return typeof value === "string" ? value : value();
  }
  set error(value: string | (() => string)) {
    this._error.set(value);
  }
  private _slow = new Signal.State<boolean>(false);
  get slow() {
    return this._slow.get();
  }
  set slow(value: boolean) {
    this._slow.set(value);
  }
  private _rtt = new Signal.State<number>(0);
  get rtt() {
    return this._rtt.get();
  }
  set rtt(value: number) {
    this._rtt.set(value);
  }
  private _thinkingHidden = new Signal.State<boolean>(false);
  get thinkingHidden() {
    return this._thinkingHidden.get();
  }
  set thinkingHidden(value: boolean) {
    this._thinkingHidden.set(value);
  }
  private _recordsShown = new Signal.State<boolean>(false);
  get recordsShown() {
    return this._recordsShown.get();
  }
  set recordsShown(value: boolean) {
    this._recordsShown.set(value);
  }
}
