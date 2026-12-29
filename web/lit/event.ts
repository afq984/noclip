import "./comment-list.ts";
import "./attachments.ts";
import { filedMessage, saidByUser } from "./own-fold.ts";
import { errorMessage, firstLine, ownReport, reportHeading } from "./report.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { conversationID, type HubStore } from "./model.ts";
import type {
  Asked,
  Clip,
  Diff,
  LeftOut,
  NoticeEvent,
  TranscriptEvent,
} from "../shared/protocol.ts";
import { markdown } from "./markdown-view.ts";
import { textMarkdown } from "./chat-markdown.ts";
import { beginsCleared } from "./clear.ts";
import { clearedLine } from "./clear-view.ts";
import { openAgentFile, inBox } from "./host-file.ts";
import { guard } from "lit/directives/guard.js";
import { hunkLines } from "./code-colours.ts";
import { filled, fitted, digitsOf, hung, shownText } from "./code-lines.ts";
import "./pictures.ts";
import { copyOwn } from "./said-line.ts";
import { stepIcon, marked } from "./icons.ts";
import { placeKey } from "./grouping.ts";
import { boxHold } from "./boxes.ts";
import { copied } from "./box-copies.ts";
import { ifDefined } from "lit/directives/if-defined.js";
import { lineCount, shownFile, shownPath } from "./presentation.ts";
import { openSubagent, startedBy, subagentOf } from "./subagent.ts";
import { commandToCopy, noCommand } from "./terminal-sheet.ts";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
export function diffView(diff: Diff | undefined, named = false) {
  if (!diff) return nothing;
  const digits = digitsOf(diff.files.flatMap((file) => file.hunks ?? []));
  return html`<div data-testid="diff" class="diff" ${fitted(digits)}>
    ${diff.files.map(
      (file) =>
        html` ${named && diff.files.length === 1 ? nothing : html`<div class="diff-file"><span class="path">${shownFile(file)}</span><span class="add">+${file.added}</span><span class="del">−${file.removed}</span></div>`}
        ${file.hunks?.map((h) => {
          let old = h.old[0],
            next = h.new[0];
          // A change as asked for doesn't say where it goes, and is left unnumbered, as in an
          // approval (exact-ask.ts). A side that starts at 0 has no lines to number.
          return html`${
            old || next
              ? html`<div class="dl h">
                  <span>@@ −${h.old.join(",")} +${h.new.join(",")} @@</span>
                </div>`
              : nothing
          }
          ${guard([h], () => {
            const lines = h.lines ?? [],
              parts = hunkLines(
                lines.map((line) => ({
                  mark: line[0] ?? " ",
                  text: line.slice(1),
                })),
                file.moveTo ?? file.path,
              );
            return lines.map((line, i) => {
              const sign = line[0],
                add = sign === "+",
                del = sign === "-",
                text = line.slice(1);
              return html`<div class=${`dl ${add ? "a" : del ? "d" : ""}`}>
                <span class="n">${add || !old ? "" : old++}</span
                ><span class="n">${del || !next ? "" : next++}</span
                ><span class="s">${del ? "−" : sign}</span>${
                  parts[i]
                    ? html`<span
                        class="dl-text"
                        ${hung(text)}
                        ${filled(parts[i])}
                      ></span>`
                    : html`<span class="dl-text" ${hung(text)}
                        >${shownText(text)}</span
                      >`
                }
              </div>`;
            });
          })}`;
        })}`,
    )}
  </div>`;
}

/** Whom to show a message that isn't the user's as from, or "" if the hub can't tell. The name is
 * an agent's choice: it's cut, and goes in a `bdi` so that it can't reorder its line. */
export function sender(from: { agent?: string; name?: string; mixed?: true }) {
  if (!from.agent) return from.mixed ? "several senders" : "";
  const name = [...(from.name ?? "")];
  return name.length > 32
    ? `${name.slice(0, 32).join("")}…`
    : name.join("") || "agent";
}

/** What noclip's notice says of an agent this one started (api.md §2.9, `from`), around the
 * agent's name. */
const noticeWords: Record<NoticeEvent, [before: string, after: string]> = {
  ended: ["", "finished"],
  interrupted: ["", "was interrupted"],
  error: ["", "hit an error"],
  stopped: ["", "stopped"],
  cut_off: ["", "stopped in the middle of its work"],
  failed: ["", "didn't start"],
  unknown: ["Can't tell whether", "started"],
  // Without why: the app isn't told which of the ways it was.
  undelivered: ["Message to", "not delivered"],
};
/** Whether an event is such a notice, which is neither the user's message nor an agent's. */
export const isNotice = (e: TranscriptEvent) =>
  e.kind === "user" && !!e.from?.event;

/** The call by which an agent turns to planning. It takes nothing and tells nothing. */
const planning = "EnterPlanMode";
/** A harness's own words, with its line ends. */
const asWritten = (text: string) => html`<p class="as-written">${text}</p>`;
type Result = Extract<TranscriptEvent, { kind: "result" }>;
const wentWrong = (r: Result) => r.status === "error" || r.status === "denied";
/** How much a cut text holds, as the button that asks for it says. */
const leftOut = (more: { lines: number; bytes: number }) =>
  `${lineCount(more.lines)} · ${Math.ceil(more.bytes / 1024)} KB`;
/** How much a result says: its lines, or that it's a picture, which has none. */
const size = (r: Result) =>
  r.lines || !r.images?.length
    ? lineCount(r.lines)
    : r.images.length > 1
      ? `${r.images.length} pictures`
      : "picture";
/** What came of a step, at the end of its row. Never by its colour alone. Nothing of a reply of
 * one line, which says no more than that there was one. */
const outcome = (r: Result) =>
  r.exit
    ? `✕ exit ${r.exit}`
    : r.status === "denied" || r.status === "stopped"
      ? r.status
      : r.status === "error"
        ? "failed"
        : r.lines > 1 || r.images?.length
          ? size(r)
          : "";
/** What a change added and took away, over all its files. */
function counts(diff: Diff) {
  let added = 0,
    removed = 0;
  for (const file of diff.files) {
    added += file.added;
    removed += file.removed;
  }
  if (!added && !removed) return nothing;
  return html`<span class="chip"
    >${added ? html`<span class="add">+${added}</span>` : nothing}${added && removed ? " " : nothing}${removed ? html`<span class="del">−${removed}</span>` : nothing}</span
  >`;
}
/** What the tool may add to its word that it changed or wrote a file. */
const current =
  " (file state is current in your context — no need to Read it back)";
/** Whether a one-line reply says no more than that a change or a to-do list was taken, in the
 * words a tool has for that. Any other may be the only place that says what went amiss. */
function acknowledges(reply: string, path = "") {
  const text = reply.trim();
  if (
    /^(?:ok\.?)?$/i.test(text) ||
    // What the tools for a plan and for a to-do list say.
    text === "Plan updated" ||
    text ===
      "Todos have been modified successfully. Ensure that you continue to use the todo list to track your progress. Please proceed with the current tasks if applicable"
  )
    return true;
  // What a tool says of a file it changed or wrote.
  return (
    !!path &&
    [
      `The file ${path} has been updated successfully.`,
      `The file ${path} has been updated. All occurrences were successfully replaced.`,
      `File created successfully at: ${path}`,
    ].some((said) => text === said || text === said + current)
  );
}
/** Whether `words` say only what a step's row does. The hub makes a step's title of its command,
 * path or query, on one line and cut if long. */
function repeats(words: string, row: string) {
  const line = (s: string) => s.trim().split(/\s+/).join(" ");
  return line(row).startsWith(line(words).replace(/(…|\.\.\.)$/, ""));
}
/** Whether a step's row, which says `row`, names the one file of a change: then the row has its
 * counts too, and the file has no line of its own above the diff. */
const sole = ({ files }: Diff, row: string) => {
  const [file, second] = files;
  if (!file || second || file.moveTo) return false;
  return row === file.path || row.endsWith(`/${file.path}`);
};
type Plan = NonNullable<Extract<TranscriptEvent, { kind: "call" }>["plan"]>;
/** How far a to-do list is, without what was dropped from it. */
function done(plan: Plan) {
  const kept = plan.filter((p) => p.status !== "dropped");
  return `${kept.filter((p) => p.status === "done").length} of ${kept.length} done`;
}

/** A to-do item: its state is a mark for the eye and a word for a screen reader. A dropped or
 * blocked one has the mark of a pending one, so its word is shown. */
const planItem = (p: Plan[number]) =>
  html`<li>
    <span aria-hidden="true"
      >${p.status === "done" ? "✓" : p.status === "in_progress" ? "→" : "○"}</span
    >
    ${p.title}
    <small
      class=${p.status === "dropped" || p.status === "blocked" ? "" : "sr-only"}
      >${p.status.replaceAll("_", " ")}</small
    >
  </li>`;

/** A path or a command that wraps after a "/" before it breaks a name. Nothing of it is in what
 * is copied. */
const breakable = (text: string) =>
  text.split(/(?<=\/)/).map((part, i) => (i ? html`<wbr />${part}` : part));

@customElement("hub-event")
export class HubEvent extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor event!: TranscriptEvent;
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor result:
    Extract<TranscriptEvent, { kind: "result" }> | undefined;
  @property({ type: Boolean }) accessor orphan = false;
  /** The tool of a result that stands apart from its call. */
  @property({ attribute: false }) accessor callName = "";
  /** What the row of the step says, that this result is shown under. */
  @property() accessor row = "";
  /** A reply that says no more than that a change was made, or a to-do list taken. */
  @property({ type: Boolean }) accessor quiet = false;
  @state() accessor expanded = false;
  /** A report or an error as it was recorded, with what the harness wrote around it. */
  @state() private accessor original = false;
  protected createRenderRoot() {
    return this;
  }
  protected willUpdate(changed: Map<string, unknown>) {
    if (
      changed.has("event") &&
      this.model.unfolded.has(`tool:${this.event.uid}`)
    )
      this.expanded = true;
  }
  /** Whether this event's `details` was left open. The transcript keeps that. */
  private get opened() {
    return this.model.unfolded.has(`details:${this.event.uid}`);
  }
  /** A subagent page on this computer names Host files. A box never does. */
  private get fileMachine() {
    const machine = this.model.machine ?? "";
    return inBox(machine) ? machine : boxMachine("host");
  }

  private agentText(
    e: Extract<TranscriptEvent, { kind: "text" }>,
    text: string,
  ) {
    const machine = this.fileMachine;
    const links = inBox(machine) ? e.boxLinks : e.links;
    if (!links?.length)
      return isBoxTarget(this.model.machine ?? "")
        ? markdown(text, { images: true })
        : markdown(text);
    const since = e.ts ? Date.parse(e.ts) : undefined;
    return textMarkdown(
      text,
      links,
      ({ target: _, width, height, ...place }, trigger) =>
        openAgentFile(
          this,
          machine,
          { ...place, ...(since === undefined ? {} : { since }) },
          trigger,
        ),
      (link, words) =>
        html`<hub-picture
          .model=${this.model}
          .machine=${machine}
          .link=${link}
          words=${words}
          .since=${since}
        ></hub-picture>`,
    );
  }
  /** To the file of a Read, Edit or Write, where it's on this computer (api.md §2.9, "Files a
   * host agent names"). */
  private openStepFile(e: Extract<TranscriptEvent, { kind: "call" }>) {
    const path = e.path;
    const machine = this.model.machine ?? "";
    if (
      (e.tool !== "read" && e.tool !== "edit") ||
      !path?.startsWith("/") ||
      !(
        machine === boxMachine("host") ||
        (inBox(machine) && this.model.boxSupport?.filesOut)
      )
    )
      return nothing;
    // Where a Read began, if not at the top.
    const line = e.line && e.line > 1 ? e.line : undefined;
    // From the result on: before it, the change may be the step's own.
    const since = this.result?.ts ? Date.parse(this.result.ts) : undefined;
    const picture = this.stepPicture(e);
    return html`<button
        type="button"
        class="btn btn-quiet"
        data-testid="open-file"
        @click=${(event: Event) =>
          openAgentFile(
            this,
            machine,
            {
              path,
              step: true,
              ...(line ? { line } : {}),
              ...(since === undefined ? {} : { since }),
            },
            event.currentTarget as HTMLElement,
          )}
      >
        Open file</button
      >${picture ? html`<hub-picture .model=${this.model} .machine=${machine} .link=${{ path, target: path, width: picture.width, height: picture.height }} .since=${since} step></hub-picture>` : nothing}`;
  }
  /** At the end of a step's row: that it went wrong, or what it did, told by what the events
   * carry and never by the harness. */
  private rowEnd(e: Extract<TranscriptEvent, { kind: "call" }>) {
    const r = this.result;
    if (r && (wentWrong(r) || r.exit || r.status === "stopped"))
      return html`<span class=${`chip ${wentWrong(r) ? "chip--danger" : ""}`}
        >${marked(outcome(r))}</span
      >`;
    // The change that was made, where the result says it: the call has only what was asked for,
    // which says nothing of how many places matched or of what a written file held before.
    const diff = r?.diff ?? e.diff;
    if (diff) return counts(diff);
    if (e.plan?.length) return html`<span class="chip">${done(e.plan)}</span>`;
    const words = r
      ? marked(outcome(r))
      : this.model.agent?.ask?.callId === e.callId
        ? "waiting for you"
        : "";
    return words
      ? html`<span class=${`chip ${r ? "" : "chip--attention"}`}
          >${words}</span
        >`
      : nothing;
  }
  private stepPicture(e: Extract<TranscriptEvent, { kind: "call" }>) {
    return (
      this.model.boxSupport?.filesOut &&
      inBox(this.fileMachine) &&
      e.tool === "read" &&
      e.path?.startsWith("/") &&
      this.result?.images?.[0]
    );
  }
  private clip(clip: Clip) {
    const more = clip.more,
      full = more && this.model.fetched.get(more.h);
    return html`<pre class="code">
${shownText(full?.text ?? clip.text)}${!full && more?.tail ? shownText(`\n⋯ ${lineCount(more.lines)} ⋯\n${more.tail}`) : ""}</pre>
      ${full?.diff ? diffView(full.diff) : nothing}
      ${more && (!full || (full.loaded ?? 0) < (full.total ?? 0)) ? html`<button class="btn btn-quiet more" ?disabled=${!this.model.online} @click=${() => this.model.fetchMore(more.h)}>Show more · ${leftOut(more)}</button>` : nothing}`;
  }
  /** A result's pictures, where the hub has an address for them. Without one they are only
   * counted, at the result's top. */
  private pictures(e: Result) {
    const at = e.ts ? Date.parse(e.ts) : undefined;
    return e.images?.map((picture) =>
      picture.url
        ? html`<hub-step-picture
            .model=${this.model}
            .picture=${picture}
            .at=${at}
          ></hub-step-picture>`
        : nothing,
    );
  }
  private fullDiff(diff: Diff | undefined, row = "") {
    const more = diff?.files.find((file) => file.more)?.more;
    return html`${diffView(diff, !!diff && sole(diff, row))}${more ? this.clip({ text: "", more }) : nothing}`;
  }
  /** A clipped text as it stands: its head and end until all of it is asked for, and the button
   * that asks. */
  private whole(clip: Clip) {
    const more = clip.more,
      full = more && this.model.fetched.get(more.h);
    return {
      text:
        full?.text ??
        `${clip.text}${more?.tail ? `\n\n⋯ ${lineCount(more.lines)} ⋯\n\n${more.tail}` : ""}`,
      button:
        more && (!full || (full.loaded ?? 0) < (full.total ?? 0))
          ? html`<button
              class="btn btn-quiet more"
              ?disabled=${!this.model.online}
              @click=${() => this.model.fetchMore(more.h)}
            >
              Show more · ${leftOut(more)}
            </button>`
          : nothing,
    };
  }
  /** The user's own words, inside their bubble. */
  private saidByUser(clip: Clip) {
    const { text, button } = this.whole(clip),
      more = clip.more,
      unread = more && !this.model.fetched.get(more.h) ? more : undefined;
    const message = filedMessage(this.model, this.event);
    return saidByUser(this.model, text, message, {
      button,
      size: unread && leftOut(unread),
      ask: unread && (() => this.model.fetchMore(unread.h)),
    });
  }
  /** Text that may be clipped, formatted as an agent's. */
  private prose(clip: Clip, draw: (text: string) => unknown = markdown) {
    const { text, button } = this.whole(clip);
    return html`<div class="prose">${draw(text)}</div>
      ${button}`;
  }
  /** What a subagent said at its end: one row, and all of it under that. Drawn as Markdown a text
   * can lose something, as a line that reads like a link's address: the original has it. */
  private report(e: Extract<TranscriptEvent, { kind: "task" }>) {
    const icon = stepIcon(e.agentId ? "task" : "exec"),
      heading = html`<span class="tool">${reportHeading(e)}</span>`;
    if (!e.text && !e.more)
      return html`<div class="steps" data-testid="subagent">
        <div class="step step--said">
          ${icon}${heading}${e.desc ? html`<span class="target">${e.desc}</span>` : nothing}
        </div>
      </div>`;
    return html`<details
      class="steps"
      data-testid="subagent"
      ?open=${this.opened}
    >
      <summary class="step step--said">
        ${icon}${
          // A command's line says by itself what it is.
          e.agentId ? heading : nothing
        }<span class="target">${e.desc || firstLine(ownReport(e.text))}</span
        ><span class="chev" aria-hidden="true"></span>
      </summary>
      <div class="report">
        ${this.reported(e)} ${this.conversation(e.agentId)}
        ${this.originalButton()}
      </div>
    </details>`;
  }
  /** Why a turn failed, for a harness that writes no message then: its own words, as text. */
  private failed(e: Clip) {
    const message = errorMessage(e.text);
    return html`<section
      class="start-failed turn-failed"
      data-testid="turn-failed"
    >
      <p class="start-failed-head">Stopped by an error</p>
      ${
        e.text || e.more
          ? this.prose(
              message && !this.original ? { text: message } : e,
              asWritten,
            )
          : html`<p>
              ${this.model.agent?.harnessName ?? "The agent"} gave no reason.
            </p>`
      }
      ${message ? this.originalButton() : nothing}
    </section>`;
  }
  /** What the agent asked and noclip couldn't pass on: all of it, as text, and what became of it.
   * There's nothing to open, and the agent isn't waiting. */
  private refused(e: Clip, a: Asked) {
    const question = a.what === "question" || a.what === "server";
    const asked = a.subagent ? "A subagent asked" : "Asked";
    const head = {
      question: a.subagent ? "Question from a subagent" : "Question",
      server: `Question from the MCP server ${a.from}`,
      command: `${asked} to run a command`,
      files: `${asked} to change files`,
      access: `${asked} for more access`,
      other: `${asked} noclip for something it can’t do`,
    }[a.what];
    const became = question
      ? `Not answered: noclip couldn’t pass ${a.several ? "them" : "it"} on.`
      : a.what === "other"
        ? "Refused."
        : "Refused: noclip couldn’t ask you.";
    return html`<div class="plan-row" data-testid="refused-row">
      <div class="step step--said">
        ${stepIcon("question")}<span class="tool">${head}</span>
      </div>
      <div class="refused">
        ${
          a.what === "command"
            ? this.clip(e)
            : a.what === "other"
              ? html`<p class="muted">${e.text}</p>`
              : e.text
                ? asWritten(e.text)
                : nothing
        }
        ${a.folder ? html`<p class="muted">In ${a.folder}</p>` : nothing}
        ${a.reason ? asWritten(a.reason) : nothing}
        <p class="muted">
          ${became}${a.what === "question" && this.answerable(a) ? " You can answer in a message." : nothing}
        </p>
      </div>
    </div>`;
  }
  /** The conversation this event is in. */
  private get conversationID() {
    return conversationID(this.model.machine ?? "", this.model.key ?? "");
  }
  protected updated() {
    const e = this.event;
    if (e.kind === "notice" && e.leftOut)
      this.model.leftOut.shown(
        this.model.storage,
        e.leftOut.folders,
        this.conversationID,
      );
  }
  /** Settings of a folder that the agent doesn't use, as the user hasn't trusted them, and how to
   * do that in a terminal. */
  private leftOut(e: Clip, { folders, command, answer }: LeftOut) {
    const agent = this.model.agent;
    const name = agent?.harnessName ?? "The agent";
    // Unknown until the list has come: a command for another folder would have the user trust that.
    const cwd = agent?.cwd;
    return html`<details class="left-out" ?open=${this.opened}>
      <summary class="boundary">
        ${name} doesn’t use this folder’s own settings until you trust it.
        <span class="left-out-open">Details</span>
      </summary>
      <div class="left-out-more">
        <p>
          Settings in
          ${folders.map(
            (folder, i) =>
              html`${i ? (i === folders.length - 1 ? " and " : ", ") : nothing}<code
                  >${folder}</code
                >`,
          )}
          can start programs without asking, so ${name} wants you to trust the
          folder
          first.${
            cwd
              ? ` If you want them, run this on the computer noclip runs on, and choose “${answer}”:`
              : nothing
          }
        </p>
        ${
          cwd
            ? html`${commandToCopy(cwd, command) ?? html`<p>${noCommand}</p>`}
                <p>
                  New agents here then load them, this one after Stop and
                  Resume.
                </p>`
            : nothing
        }
        ${this.originalButton()}
        ${this.original ? this.prose(e, asWritten) : nothing}
      </div>
    </details>`;
  }
  /** Whether the user can still answer in a message. A secret doesn't belong in one, and a
   * subagent doesn't get it. */
  private answerable(a: Asked) {
    const agent = this.model.agent;
    if (a.secret || a.subagent || !agent || boxHold(this.model, agent))
      return false;
    const events = this.model.page?.events ?? [];
    const at = events.findIndex((e) => e.id === this.event.id);
    return !events
      .slice(at + 1)
      .some((e) => e.kind === "user" && e.source === "prompt");
  }
  /** What another agent said, as Markdown or as it's recorded. */
  private reported(e: Clip) {
    return this.original
      ? this.clip(e)
      : this.prose(e, (text) => markdown(ownReport(text)));
  }
  private originalButton() {
    return html`<button
      type="button"
      class="btn btn-quiet"
      @click=${() => (this.original = !this.original)}
    >
      ${this.original ? "Hide original" : "Show original"}
    </button>`;
  }
  /** Whether the card has this plan now, so that it isn't there twice. */
  private onCard(callId: string) {
    const a = this.model.agent;
    if (!a) return false;
    if (!a.box) return a.ask?.callId === callId;
    if (a.status !== "working" && a.status !== "blocked") return false;
    // A box's card doesn't say which call asked: one with no result, unless the user has written
    // since, which began a later turn.
    const events = this.model.page?.events ?? [];
    const at = events.findIndex(
      (e) => e.kind === "call" && e.callId === callId,
    );
    return !events
      .slice(at + 1)
      .some((e) => e.kind === "user" && e.source === "prompt");
  }
  /** A plan is something to read, not a tool's output: no tool name, and never red. */
  private plan(e: Extract<TranscriptEvent, { kind: "call" }>) {
    const r = this.result;
    if (!r && this.onCard(e.callId)) return nothing;
    const approved = r?.status === "ok" ? r.approved : undefined;
    // The user approved something they hadn't read.
    const changed =
      !!approved && !!e.proposal && approved.sum !== e.proposal.sum;
    const text = changed ? approved : (e.proposal ?? approved);
    const said = r?.status === "denied" ? r.said : undefined;
    const ending =
      !r || r.status === "running"
        ? ""
        : r.status === "ok"
          ? "approved"
          : said
            ? "changes asked"
            : "not approved";
    // What a terminal's user wrote isn't apart from the tool's own text.
    const terminal = !isBoxTarget(this.model.machine ?? "");
    const rest =
      terminal && r && r.status !== "ok" && !said && (r.text || r.more)
        ? r
        : undefined;
    const open = this.expanded;
    return html`<div class="plan-row" data-testid="plan-row">
      <button
        class="step tool-toggle"
        data-testid="tool-toggle"
        aria-expanded=${open ? "true" : "false"}
        ?disabled=${!text && !rest}
        @click=${() => {
          this.expanded = !this.expanded;
          this.model.unfold("tool", e.uid, this.expanded);
        }}
      >
        ${stepIcon("plan")}<span class="tool">Plan</span
        ><span class="target"><bdi>${e.proposal ? e.title : ""}</bdi></span>
        ${ending ? html`<span class="chip">${ending}</span>` : nothing}
        <span class="chev" aria-hidden="true"></span>
      </button>
      ${
        changed
          ? html`<p class="plan-changed">
              The plan changed after you saw it. This is the version the agent
              got.
            </p>`
          : nothing
      }
      ${
        open && (text || rest)
          ? html`<div class="step-body tool-body" data-testid="tool-body">
              ${text ? this.prose(text) : nothing}
              ${rest ? html`<div class="muted">${this.clip(rest)}</div>` : nothing}
            </div>`
          : nothing
      }
      ${
        said
          ? html`<div class="msg-user">${this.saidByUser(said)}</div>`
          : nothing
      }
    </div>`;
  }
  /** A question is what the agent asked and the user answered, not a tool's output: the question,
   * the answer under it, and opened the choices with the chosen ones marked. */
  private question(e: Extract<TranscriptEvent, { kind: "call" }>) {
    const r = this.result;
    if (!r && this.onCard(e.callId)) return nothing;
    const questions = e.questions ?? [];
    const answers = r?.answers ?? [];
    const answered = answers.map((a) => a.answer).join(" · ");
    const unanswered = !!r && r.status !== "ok" && r.status !== "running";
    const open = this.expanded;
    // Opened, each answer that belongs to a question is marked among its choices.
    const marked =
      !!answers.length &&
      answers.every((a) => questions.some((q) => q.question === a.question));
    const line = answered || (unanswered ? "Not answered" : "");
    return html`<div class="plan-row question-row" data-testid="question-row">
      <button
        class="step tool-toggle"
        data-testid="tool-toggle"
        aria-expanded=${open ? "true" : "false"}
        @click=${() => {
          this.expanded = !this.expanded;
          this.model.unfold("tool", e.uid, this.expanded);
        }}
      >
        ${stepIcon("question")}<span class="tool">Question</span
        ><span class="target"
          ><bdi>${questions[0]?.question ?? e.title}</bdi></span
        >
        ${questions.length > 1 ? html`<span class="chip">${questions.length - 1} more</span>` : nothing}
        <span class="chev" aria-hidden="true"></span>
      </button>
      ${line && !(open && marked) ? html`<p class="question-answer muted">${line}</p>` : nothing}
      ${
        open
          ? html`<div class="step-body tool-body" data-testid="tool-body">
              ${questions.map((q, i) => {
                const said = answers.find((a) => a.question === q.question);
                // More than one choice comes as one answer, the labels joined by commas.
                const chose = (label: string) =>
                  said?.answer === label ||
                  (!!q.multiple &&
                    `, ${said?.answer ?? ""}, `.includes(`, ${label}, `));
                // What was typed, beside the choices or instead of them.
                let own = said ? `, ${said.answer}, ` : "";
                for (const o of q.options ?? [])
                  if (chose(o.label)) own = own.replace(`, ${o.label}, `, ", ");
                own = own.replace(/^, |, $|^,$/g, "").trim();
                return html`${questions.length > 1 || i ? html`<p>${q.question}</p>` : nothing}
                  <ul class="question-options">
                    ${q.options?.map(
                      (o) =>
                        html`<li class=${chose(o.label) ? "chosen" : ""}>
                          ${chose(o.label) ? html`<span aria-hidden="true">✓ </span><span class="sr-only">Chosen: </span>` : nothing}<b
                            >${o.label}</b
                          >
                          ${o.description}
                        </li>`,
                    )}
                    ${own ? html`<li class="chosen"><span aria-hidden="true">✓ </span><span class="sr-only">Your answer: </span>${own}</li>` : nothing}
                  </ul>`;
              })}
              ${
                // Without an answer for each, what the tool got back says what happened.
                r && !answers.length && (r.text || r.more)
                  ? html`<div class="muted">${this.clip(r)}</div>`
                  : nothing
              }
            </div>`
          : nothing
      }
    </div>`;
  }
  /** A message that isn't the user's, drawn as a terminal agent's messages are (chat-view.ts).
   * One may hold the user's words if it doesn't name an agent, so that is open from the start,
   * unless the app's own copy of it may stand below. */
  private fromAgent(
    e: Extract<TranscriptEvent, { kind: "user" }>,
    from = e.from!,
    open = !from.agent && !copied(this.model).has(e.id),
  ) {
    const who = sender(from);
    return html`<div class="steps">
      <details data-testid="agent-message" ?open=${open}>
        <summary class="step step--msg">
          ${stepIcon("chat")}
          <span class="tool">Message</span>${
            // The arrow stands before a name, so that no agent can be called this.
            who
              ? html`<span class="msg-dir">← <bdi>${who}</bdi></span>`
              : html`<span class="msg-dir msg-dir--unknown"
                  >sender unknown</span
                >`
          }
          <span class="target">${e.text.split("\n", 1)[0]}</span>
          <span class="chev" aria-hidden="true"></span>
        </summary>
        <div class="step-content">
          ${e.more ? this.clip(e) : html`<div class="msg-quote">${e.text}</div>`}
          ${e.images?.map((i) => html`<span class="image-stub">Image · ${i.media} · ${Math.ceil(i.bytes / 1024)} KB</span>`)}
        </div>
      </details>
    </div>`;
  }
  /** The way to what the subagent that this step started says and does. */
  private conversation(id: string | undefined) {
    const open = openSubagent(this.model, id);
    return open
      ? html`<button
          type="button"
          class="btn btn-quiet"
          data-testid="open-subagent"
          @click=${open}
        >
          Show conversation
        </button>`
      : nothing;
  }
  /** One row, with what the other agent said folded under it. */
  private notice(e: Extract<TranscriptEvent, { kind: "user" }>) {
    const { agent, name, event } = e.from!;
    const box = this.model.agent?.box?.box;
    const listed = this.model.agents.find(
      (a) => a.box?.box === box && a.box?.agent === agent,
    );
    const who = sender({
      agent: agent ?? "?",
      name: name || listed?.label || listed?.name || "",
    });
    // A newer hub may tell of more than this app knows.
    const [before, after] = Object.hasOwn(noticeWords, event!)
      ? noticeWords[event!]
      : ["Notice about", ""];
    const said = !!(e.text || e.more),
      first = said ? firstLine(e.text) : "";
    return html`<div class="agent-notice" data-testid="agent-notice">
      <div class="agent-notice-line">
        ${stepIcon("task")}${before ? html`<span>${before}</span>` : nothing}
        ${
          listed
            ? html`<button
                type="button"
                class="agent-notice-name"
                data-testid="notice-agent"
                aria-label=${`Open ${who}`}
                data-agent=${`${listed.m}/${listed.term}`}
                @click=${() => this.model.navigate(`/a/${listed.m}/${listed.term}`)}
              >
                <bdi>${who}</bdi>
              </button>`
            : html`<span class="agent-notice-name"><bdi>${who}</bdi></span>`
        }
        ${
          said
            ? html`<button
                type="button"
                class="agent-notice-fold"
                aria-expanded=${this.expanded ? "true" : "false"}
                aria-label=${`${[before, who, after].filter(Boolean).join(" ")}: ${first || "what it said"}`}
                @click=${() => {
                  this.expanded = !this.expanded;
                  this.model.unfold("tool", e.uid, this.expanded);
                }}
              >
                <span>${after}</span
                ><span class="agent-notice-first">${first}</span
                ><span class="chev" aria-hidden="true"></span>
              </button>`
            : html`<span>${after}</span>`
        }
      </div>
      ${
        said && this.expanded
          ? html`<div class="report">
              ${this.reported(e)} ${this.originalButton()}
            </div>`
          : nothing
      }
    </div>`;
  }
  protected render() {
    const e = this.event;
    let body;
    switch (e.kind) {
      case "user":
        if (
          this.model.page?.events[0]?.id === e.id &&
          beginsCleared(this.model.page)
        ) {
          const at = Date.parse(e.ts ?? "");
          body = clearedLine(
            this.model,
            this.model.page?.cleared ?? (at ? { at } : {}),
          );
          break;
        }
        // The bubble is for the user's own words only (api.md §2.9, "Conversations").
        if (e.from?.event) {
          body = this.notice(e);
          break;
        }
        if (e.from) {
          body = this.fromAgent(e);
          break;
        }
        // A subagent hears from the agent that started it, never from the user.
        const subagent = subagentOf(this.model);
        if (subagent) {
          const { label, name, term } = subagent.agent ?? {};
          body = this.fromAgent(
            e,
            { agent: term ?? "?", name: label || name || "" },
            true,
          );
          break;
        }
        // What was sent through noclip comes with its files. A picture pasted in a terminal is
        // only known in words.
        body = html`<div class="own-line">
          <div class="msg-user">
            ${this.saidByUser(e)}${
              e.comments?.length
                ? html`<hub-sent-comments
                    .model=${this.model}
                    .comments=${e.comments}
                    .machine=${this.model.machine ?? ""}
                  ></hub-sent-comments>`
                : nothing
            }${
              e.files?.length
                ? html`<hub-sent-files
                    .files=${e.files}
                    .model=${this.model}
                    .online=${this.model.online}
                    .at=${e.ts ? Date.parse(e.ts) : undefined}
                  ></hub-sent-files>`
                : e.images?.map(
                    (i) =>
                      html`<span class="image-stub"
                        >Image · ${i.media} · ${Math.ceil(i.bytes / 1024)}
                        KB</span
                      >`,
                  )
            }
          </div>
          ${e.source === "prompt" && e.text ? copyOwn(this.model, e) : nothing}
        </div>`;
        break;
      case "text":
        body = this.prose(e, (text) => this.agentText(e, text));
        break;
      case "thinking":
        body = this.model.thinkingHidden
          ? nothing
          : html`<details
              data-testid="thinking"
              class="muted"
              ?open=${this.opened}
            >
              <summary class="step step--thinking">
                ${stepIcon("thinking")}<span class="tool">Thinking</span
                ><span class="target"
                  >${e.hidden ? "(hidden)" : e.text.split("\n")[0] || "reasoning"}</span
                ><span class="chip"
                  >${e.ms ? `${e.ms < 1000 ? "<1" : Math.round(e.ms / 1000)}s` : ""}</span
                >
                <span class="chev" aria-hidden="true"></span>
              </summary>
              ${e.more ? this.clip(e) : html`<p>${e.text || "Reasoning is private."}</p>`}
            </details>`;
        break;
      case "call": {
        if (e.tool === "proposal") {
          body = this.plan(e);
          break;
        }
        if (e.tool === "question") {
          body = this.question(e);
          break;
        }
        // The row says it: the path, of which the title may be the last part.
        const named =
          !!e.path && (e.title === e.path || e.path.endsWith(`/${e.title}`));
        // Opened, the row has the whole of what it names, and nothing below says it again.
        const doing = e.plan?.length
          ? (e.plan.find((p) => p.status === "in_progress")?.title ?? "")
          : undefined;
        const row = e.path ?? doing ?? e.command?.text ?? e.title;
        // Of a command that is clipped, the row has only the beginning, on its one line.
        const cut = !e.path && !!e.command?.more;
        const titled =
          !!e.title &&
          e.title !== e.name &&
          !named &&
          !e.agent?.desc &&
          e.name !== planning &&
          !repeats(e.title, row) &&
          !(e.query && repeats(e.title, e.query));
        const command = e.command && (cut || e.path) ? e.command : undefined;
        // As it ran, spaces and all: the row has a title made of it, on one line.
        const searched =
          e.query && !row.startsWith(e.query)
            ? `Search: ${e.query} ${e.where ?? ""}`
            : e.query && e.where
              ? `in ${e.where}`
              : "";
        const url = e.url && !repeats(e.url, row) ? e.url : "";
        const desc =
          e.agent?.desc && !repeats(e.agent.desc, row) ? e.agent.desc : "";
        const r = this.result;
        // The call of a to-do list carries the whole of it, as a change's does its lines.
        const quiet =
          r?.status === "ok" &&
          !!(e.diff || r.diff || e.plan?.length) &&
          r.lines <= 1 &&
          !r.more &&
          acknowledges(r.text, e.path);
        const replied =
          !!r &&
          ((!quiet && !!(r.text || r.more)) ||
            !!r.images?.some((picture) => picture.url) ||
            !!r.diff ||
            !!r.answers?.length);
        const openFile = this.openStepFile(e);
        // Opened, what the row names may run over lines.
        const wraps = (text: string) =>
          this.expanded && !cut ? breakable(text) : text;
        // A shut row names one file: of a change over several, how many more is said after it.
        // Opened, each file is named above its lines.
        const others =
          e.path && !this.expanded
            ? new Set((r?.diff ?? e.diff)?.files.map((file) => file.path))
                .size - 1
            : 0;
        const conversation =
          e.tool === "task"
            ? this.conversation(
                startedBy(this.model, e.callId, this.result?.agentId),
              )
            : nothing;
        const shows =
          titled ||
          !!(command || searched || url || desc || e.diff || e.agent?.prompt) ||
          !!e.plan?.length;
        const nothingYet =
          !shows &&
          !replied &&
          e.tool !== "task" &&
          // A picture without an address isn't there yet, and what runs on in the background has
          // none of its result.
          (!r ||
            r.status === "running" ||
            (!!r.images?.length && !this.stepPicture(e)));
        // A step must not open onto nothing. One that ended with nothing to show says so also
        // under what it was asked, or it reads as one still running. A change's lines and a list
        // say what was done.
        const ended = !!r && r.status !== "running" && !r.images?.length;
        const silent =
          !replied &&
          !nothingYet &&
          conversation === nothing &&
          ((!shows && openFile === nothing) ||
            (ended && !e.diff && !e.plan?.length && !e.agent?.prompt));
        body = html` <div
          class=${e.tool === "task" ? "subagent-card" : "tool-step"}
          data-testid=${e.tool === "task" ? "subagent" : nothing}
        >
          <button
            class="step tool-toggle"
            data-testid="tool-toggle"
            aria-expanded=${this.expanded ? "true" : "false"}
            @click=${(event: MouseEvent) => {
              // Words selected in an open row are there to be copied: the press that ends
              // selecting them doesn't close it.
              const selected = getSelection();
              if (
                this.expanded &&
                event.detail &&
                selected &&
                !selected.isCollapsed &&
                (event.currentTarget as Element).contains(selected.anchorNode)
              )
                return;
              this.expanded = !this.expanded;
              this.model.unfold("tool", e.uid, this.expanded);
            }}
          >
            ${stepIcon(e.name === planning ? "plan" : e.tool)}<span class="tool"
              >${e.tool === "task" ? `Agent · ${e.agent?.type ?? "Subagent"}` : e.name === planning ? "Started planning" : e.plan?.length ? "To do" : e.name}</span
            >${
              e.name === planning
                ? nothing
                : e.path
                  ? // Cut at its start, so that the name shows.
                    html`<span class="target target--path" title=${e.path}
                        ><bdi dir="ltr"
                          >${wraps(shownPath(e.path, this.model.agent?.cwd))}</bdi
                        ></span
                      >${others > 0 ? html`<span class="target-others">and ${others} more</span>` : nothing}`
                  : html`<span
                      class=${`target ${doing === undefined ? "" : "target--words"} ${cut ? "target--cut" : ""}`}
                      >${wraps(row)}</span
                    >`
            }
            ${this.rowEnd(e)}
            <span class="chev" aria-hidden="true"></span>
          </button>
          <div
            data-testid="tool-body"
            class="step-body tool-body"
            ?hidden=${!this.expanded}
          >
            ${titled ? html`<p class="desc">${e.title}</p>` : nothing}
            ${openFile === nothing ? nothing : html`<div class="step-files">${openFile}</div>`}
            ${command ? this.clip(command) : nothing}
            ${searched ? html`<p class="searched">${searched}</p>` : nothing}
            ${url ? html`<p>${url}</p>` : nothing}
            ${e.diff && !r?.diff ? this.fullDiff(e.diff, row) : nothing}
            ${desc ? html`<p>${desc}</p>` : nothing}
            ${e.agent?.prompt ? this.clip(e.agent.prompt) : nothing}
            ${conversation}
            ${
              e.plan?.length
                ? html`<ul class="plan">
                    ${e.plan.map(planItem)}
                  </ul>`
                : nothing
            }
            ${nothingYet ? html`<p>No result so far.</p>` : silent ? html`<p>No output.</p>` : nothing}
            ${this.result ? html`<hub-event ?hidden=${!replied} .event=${this.result as TranscriptEvent} .row=${row} .quiet=${quiet} .model=${this.model}></hub-event>` : nothing}
          </div>
        </div>`;
        break;
      }
      case "result": {
        const output = html`<div
          class=${`tool-result ${e.status === "error" || e.status === "denied" ? "error-text" : "muted"}`}
        >
          <small
            >${{ ok: "✓", running: "◐", stopped: "■" }[e.status as string] ?? "✕"}
            ${e.status}${e.exit !== undefined ? ` · exit ${e.exit}` : ""} ·
            ${size(e)}</small
          >${!this.quiet && (e.text || e.more) ? this.clip(e) : nothing}${this.pictures(e)}${this.fullDiff(e.diff, this.row)}${e.answers?.map((a) => html`<p>${a.question ? `${a.question}: ` : ""}${a.answer}</p>`)}
        </div>`;
        body = this.orphan
          ? html`<details ?open=${this.opened}>
              <summary class="step">
                ${stepIcon("other")}<span class="tool">Result</span
                ><span class="target">${this.callName}</span>
                <span class="chev" aria-hidden="true"></span>
              </summary>
              <div class="step-body">${output}</div>
            </details>`
          : output;
        break;
      }
      case "task":
        body = this.report(e);
        break;
      case "notice": {
        if (e.code === "channel") return nothing;
        if (e.code === "failed") {
          body = this.failed(e);
          break;
        }
        if (e.asked) {
          body = this.refused(e, e.asked);
          break;
        }
        if (e.leftOut) {
          if (!this.model.leftOut.shows(e.leftOut.folders, this.conversationID))
            return nothing;
          body = this.leftOut(e, e.leftOut);
          break;
        }
        // Said as what it is to the reader; the code is the harness's word.
        const heading =
          e.code === "command-output"
            ? "Command output"
            : e.code === "summary"
              ? "Summary of the conversation so far"
              : e.code === "background" || e.code === "task-notification"
                ? "Background task"
                : e.code === "hook-prompt"
                  ? "Added by a hook"
                  : e.code === "non-human-origin"
                    ? "Automatic message"
                    : "";
        body =
          e.code === "row-too-large"
            ? html`<p class="system-note">Record too large to show</p>`
            : e.code === "interrupted" || e.code === "cut-off"
              ? html`<p class="system-note">${e.text}</p>`
              : e.code === "joined-late"
                ? // The user has to see this without opening anything.
                  html`<p class="system-note">
                    Reconnected partway through this message. The rest shows
                    when it's finished.
                  </p>`
                : html`<details class="steps" ?open=${this.opened}>
                    <summary class="step">
                      ${stepIcon("other")}${
                        heading
                          ? html`<span class="tool">${heading}</span>`
                          : html`<span class="tool">System</span
                              ><span class="target">${e.code}</span>`
                      }
                      <span class="chev" aria-hidden="true"></span>
                    </summary>
                    <div class="step-body">
                      ${e.code === "non-human-origin" && e.target ? html`<p class="system-note">${e.target}</p>` : nothing}${this.clip(e)}
                    </div>
                  </details>`;
        break;
      }
      case "boundary":
        body = html`<p class="boundary">
          ${e.type === "compaction" ? "Context compacted" : "Conversation rewound"}
        </p>`;
        break;
      case "unknown":
        body = html`<p class="system-note">Unsupported record (${e.type})</p>`;
        break;
    }
    return html`<article
      data-testid="event"
      data-event-id=${placeKey(e)}
      data-uid=${ifDefined(e.uid)}
      data-kind=${isNotice(e) ? "agent-notice" : e.kind}
    >
      ${body}
    </article>`;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-event": HubEvent;
  }
}
