import { takesHarnesses } from "./box-harness.ts";
import { copiesLogins, harnessName, loginTrouble } from "./box-login.ts";
import { mountable } from "./bind-mounts.ts";
import { commentsOf } from "./comments.ts";
import { LitElement, html, nothing } from "lit";
import { mustCatchUp } from "./catch-up.ts";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import type { HubStore } from "./model.ts";
import type { Agent, Box } from "../shared/protocol.ts";
import { isQuiet } from "../shared/management.ts";
import { boxStatus } from "../shared/box-status.ts";
import { conversationID } from "./model.ts";
import { attachmentName } from "../shared/chat.ts";
import { asOf, bySince, statusWord, time } from "./presentation.ts";
import { driverShown, lostOutcome } from "./driver-word.ts";
import "./age.ts";
import { ifDefined } from "lit/directives/if-defined.js";
import { repeat } from "lit/directives/repeat.js";
import { agentHasNeed, badge } from "./chat-view.ts";
import { icon } from "./icons.ts";
import { shownFolder, newAgent, picks } from "./agent-start.ts";
import { asShown } from "./agent-stop.ts";
import { subagentOf } from "./subagent.ts";
import { canStartAgents, firstAgent, firstAgentButton } from "./new-agent.ts";
import {
  rowSays,
  boxName,
  boxNote,
  boxOf,
  boxOffer,
  boxWaits,
  boxWhy,
  canDelete,
  inStoppedFold,
  listOrder,
  shownStatus,
  showsStopped,
  toggleStopped,
} from "./boxes.ts";
/** An unfinished turn in a box that is stopping, stopped or starting again. It doesn't wait for
 * the user, who stopped it and can't Resume until it runs: not in Needs you, and not orange. */
export function turnWaitsForBox(model: HubStore, a: Agent) {
  const box = boxOf(model, a);
  return (
    lostOutcome(a) &&
    !!box &&
    ["stopping", "stopped", "starting"].includes(boxStatus(box).status)
  );
}
/** Whether an agent waits in Needs you. */
export function needsYou(model: HubStore, a: Agent) {
  if (a.removed) return false;
  if (mustCatchUp(a)) return !isQuiet(a);
  if (!agentHasNeed(a)) return false;
  return (
    a.status === "blocked" || !!a.chatQuestion || !turnWaitsForBox(model, a)
  );
}
/** A row stays its agent's element as others come in above it. */
const agentKey = (a: Agent) => `${a.m}/${a.term}`;
/** A box's or host agent's folder is named from its home, and a lone "~" would look like a stray
 * mark under a name. */
function rowFolder(a: Agent) {
  if (!a.box) return a.cwd;
  const folder = shownFolder(a.cwd ?? "");
  return folder === "~" ? "Home" : folder;
}
@customElement("hub-agents")
export class HubAgents extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor navigate = (path: string) =>
    this.model.navigate(path);
  @property({ attribute: false }) accessor showHealth = () => {};
  @property({ attribute: false }) accessor reload = () => {};
  @property({ type: Boolean }) accessor reloading = false;
  @property() accessor health = "Live";
  private listBusyUntil = 0;
  private displayedNeeds: Agent[] = [];
  private listTimer: ReturnType<typeof setTimeout> | undefined;
  /** Whether "No agents." can be said of an empty box: only of a running one the hub is in touch
   * with. A button under the heading stands alone. */
  private knownIdle(box: Box) {
    const m = this.model,
      off = !!m.boxSupport?.off;
    return (
      box.phase === "running" &&
      !box.router &&
      !off &&
      !boxWhy(box, off) &&
      !boxOffer(box, off)?.button &&
      !m.boxAsks.stopped(box) &&
      !(m.online && m.boxAsks.pending(box) === "stop")
    );
  }
  /** A list with no agents: that it's so, and how to begin, or why one can't. */
  private none() {
    const m = this.model;
    // Once: a group that's open and says there are none also says where.
    const said = m.boxes.some(
      (b) =>
        !m.folded[`box:${b.box}`] &&
        this.knownIdle(b) &&
        picks(m, b).length > 0,
    );
    return html`${said ? nothing : html`<p class="list-none">No agents running</p>`}
    ${
      firstAgent(m)
        ? html`<div class="empty empty-first">
            ${firstAgentButton(m, (path) => this.navigate(path))}
          </div>`
        : // Only where there's no host and no box at all, and one can be made: a listed one says
          // itself what it needs.
          m.boxSupport && !m.boxSupport.off && !m.boxes.length
          ? html`<p class="list-how">
              To start one here, turn on host agents in noclip.toml, or make a
              box.
            </p>`
          : nothing
    }`;
  }
  /** The one place that mentions boxes to someone who has none. */
  private newBox() {
    const m = this.model;
    // Not before the list is there to end with it.
    if (!m.boxSupport || !(m.ready || m.listed.length || m.boxes.length))
      return nothing;
    const { waiting, failure } = m.boxCreate;
    return html`<div class="machine-group new-box">
      <button
        class="group-h"
        @click=${() => this.dispatchEvent(new CustomEvent("box-new", { bubbles: true }))}
      >
        ${icon("plus")}<span>New box</span
        ><span class="note"
          >${waiting && !m.boxSupport.off ? "Creating…" : ""}</span
        >
      </button>
      ${failure ? html`<p class="box-notice" role="status">${failure}</p>` : nothing}
    </div>`;
  }
  protected createRenderRoot() {
    return this;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    clearTimeout(this.listTimer);
  }
  /** Where the rows on screen were, while the list is scrolled down. */
  private held: [string, number][] = [];
  /** What the rows were last drawn from. They are held only when it's another: never on the
   * user's own tap that opens or folds a part of the list. */
  private drawn: [Agent[], Box[], string] = [[], [], ""];
  /** The open agent, and the one still to be brought into view. */
  private opened = "";
  private toShow = "";
  private rows() {
    return this.querySelectorAll<HTMLElement>(".machine-groups [data-agent]");
  }
  protected willUpdate() {
    const list = this.querySelector(".list-scroll");
    this.held = [];
    if (!list?.scrollTop) return;
    const view = list.getBoundingClientRect();
    for (const row of this.rows()) {
      const { top, bottom } = row.getBoundingClientRect();
      if (bottom > view.top && top < view.bottom)
        this.held.push([row.dataset.agent!, top]);
    }
  }
  protected updated() {
    const drawn: [Agent[], Box[], string] = [
      this.model.agents,
      this.model.boxes,
      this.displayedNeeds.map(agentKey).join(),
    ];
    if (drawn.some((part, i) => part !== this.drawn[i])) this.hold();
    this.drawn = drawn;
    this.show();
  }
  /** What comes in above, a new agent or one resumed, pushes nothing off its place: the list is
   * scrolled by what most of the rows on screen moved. */
  private hold() {
    if (!this.held.length) return;
    const rows = new Map([...this.rows()].map((r) => [r.dataset.agent!, r]));
    const moved = this.held
      .flatMap(([id, top]) => {
        const row = rows.get(id);
        return row ? [row.getBoundingClientRect().top - top] : [];
      })
      .sort((a, b) => a - b);
    const by = moved[moved.length >> 1];
    if (by) this.querySelector(".list-scroll")!.scrollTop += by;
  }
  /** At a desk, the list shows where the open agent is, once, as it's opened. */
  private show() {
    const a = this.model.agent;
    const id = a ? agentKey(a) : "";
    if (id !== this.opened) this.opened = this.toShow = id;
    if (!this.toShow) return;
    const at = `[data-agent="${CSS.escape(this.toShow)}"]`;
    const row =
      this.querySelector<HTMLElement>(`${at}[aria-current]`) ??
      this.querySelector<HTMLElement>(`.machine-groups ${at}`);
    // Not there yet, or the list is off screen, as on a phone.
    if (!row?.offsetParent) return;
    this.toShow = "";
    row.scrollIntoView({ block: "nearest" });
  }
  /** The button of the page that's open closes it. */
  private openPage(path: string) {
    if (this.model.route === path)
      this.dispatchEvent(new CustomEvent("page-leave", { bubbles: true }));
    else this.navigate(path);
  }
  private busy = () => {
    // The user's own scrolling is never undone.
    this.toShow = "";
    this.listBusyUntil = Date.now() + 1000;
    clearTimeout(this.listTimer);
    this.listTimer = setTimeout(() => this.requestUpdate(), 1050);
  };
  private row(listed: Agent, needs = false) {
    const a = asShown(this.model, listed);
    const m = this.model;
    const key = a.conv && conversationID(a.m, a.conv.key);
    const unseen = !!key && !!a.settledAt && a.settledAt > (m.read[key] ?? 0);
    const stale = a.stale || !m.online;
    const box = boxOf(m, a);
    const unknown = lostOutcome(a);
    const catchUp = mustCatchUp(a);
    // A box agent's group row is one line only while Needs you shows it.
    const compact =
      (a.status === "blocked" || !!a.chatQuestion || unknown || catchUp) &&
      !needs &&
      (!a.box ||
        this.displayedNeeds.some((b) => b.m === a.m && b.term === a.term));
    const manager =
      a.box && isQuiet(a)
        ? m.agents.find(
            (b) => b.m === a.managed?.by?.m && b.term === a.managed?.by?.term,
          )
        : undefined;
    // One row is selected: the one the agent was opened from. With no recorded origin (a URL, a
    // push, a reload) that is the Needs you row while it shows, else the group row. A folded
    // group hands the selection to the agent's other row.
    const id = `${a.m}/${a.term}`;
    const inNeeds = this.displayedNeeds.some(
      (b) => b.m === a.m && b.term === a.term,
    );
    const groupShown =
      !m.folded[a.box ? `box:${a.box.box}` : isQuiet(a) ? "managed" : a.m];
    const fromNeeds = m.listOrigin?.id === id ? m.listOrigin.needs : undefined;
    const wantNeeds =
      fromNeeds === undefined
        ? inNeeds || !groupShown
        : fromNeeds
          ? inNeeds || !groupShown
          : inNeeds && !groupShown;
    const shown = m.agent ?? subagentOf(m)?.agent;
    const current =
      shown?.m === a.m && shown.term === a.term && needs === wantNeeds;
    const driven = driverShown(a);
    const state = shownStatus(m, a);
    const word =
      a.chatQuestion || a.ask?.kind === "question"
        ? "Has a question"
        : a.ask
          ? "Needs approval"
          : statusWord({ ...a, status: state });
    // Nothing is counted from a time the hub didn't give.
    // Nothing is timed of one that's ending.
    // Without a connection the ages stay: the strip says since when nothing is new. One whose box
    // the hub can't reach is dated.
    const age = a.stale
      ? asOf(a)
      : a.since === undefined || a.driver?.state === "stopping"
        ? ""
        : html`<hub-age .since=${a.since} .now=${m.now}></hub-age>`;
    // What line 2 says after the state's word. An empty part takes its separator with it.
    const rest = [
      needs
        ? box
          ? boxName(box)
          : (m.machines.find((machine) => machine.m === a.m)?.label ?? a.m)
        : "",
      manager
        ? html`Managed by <bdi>${manager.label || manager.name}</bdi>`
        : "",
      a.chatQuestion
        ? `Asks in chat: ${a.chatQuestion.text}`
        : a.unreadChat && a.line2?.src === "chat"
          ? html`<b>New message:</b> ${a.line2.text}`
          : rowSays(a, driven),
    ].filter(Boolean);
    return html`<button
      class=${`row ${needs ? "row--attention" : ""} ${stale ? "stale" : ""}`}
      data-testid="agent-row"
      data-agent=${`${a.m}/${a.term}`}
      aria-current=${ifDefined(current ? "page" : undefined)}
      @click=${() => {
        m.nextOrigin = { id: `${a.m}/${a.term}`, needs };
        this.navigate(`/a/${a.m}/${a.term}`);
      }}
    >
      <span
        class=${`mark mark--${catchUp ? "blocked" : (driven?.mark ?? (unknown ? "unknown" : state))}`}
        aria-hidden="true"
      ></span>
      <span class="row-name"
        ><bdi>${a.label || a.name}</bdi>${badge(a.unreadChat ?? 0)}<span
          class="flags"
          >${unseen ? html`<span aria-label="Unread reply">■</span>` : nothing}${(key && (m.drafts[key] || m.boxFiles.of(key).length)) || commentsOf(m, a).length ? html`<span class="drawn" role="img" aria-label="Draft saved">${icon("edit")}</span>` : nothing}</span
        ></span
      >
      <span
        class=${`row-state ${catchUp || a.status === "blocked" || a.chatQuestion || (unknown && !turnWaitsForBox(m, a)) ? "row-state--attention" : ""}`}
        ><span class="row-word">${word}${age ? " · " : ""}</span>${age}</span
      >
      ${compact ? nothing : this.line2(a, word, rest)}${
        // On a phone the folder stands where there's nothing else to say, so that every row has
        // its two lines and the names are evenly apart (style.css shows it there only).
        (compact || !rest.length) && (a.cwd || a.box)
          ? html`<span class="row-folder"
              ><bdi dir="ltr">${rowFolder(a)}</bdi></span
            >`
          : nothing
      }
    </button>`;
  }

  private line2(a: Agent, word: string, rest: unknown[]) {
    // With nothing to say, the line holds the word alone, which only a narrow list shows.
    return html`<span
      class=${`row-line2 ${rest.length ? "" : "row-line2--word"} ${a.unreadChat && !a.chatQuestion ? "row-line2--chat" : ""}`}
      ><span class="row-word">${word}${rest.length ? " · " : ""}</span
      >${rest.map((part, i) => html`${i ? " · " : ""}${part}`)}</span
    >`;
  }

  /** A box's stopped agents, under one line until it's asked for. */
  private stoppedFold(box: string, ended: Agent[]) {
    const m = this.model,
      shown = showsStopped(m, box);
    return html`<button
        class="group-h stopped-fold"
        aria-expanded=${shown ? "true" : "false"}
        @click=${() => toggleStopped(m, box)}
      >
        <span>Stopped<span class="count">${` · ${ended.length}`}</span></span
        ><span class="chev" aria-hidden="true"></span>
      </button>
      ${shown ? repeat(ended, agentKey, (a) => this.row(a)) : nothing}`;
  }

  protected render() {
    const m = this.model;
    const rows = listOrder(m);
    const next = m.agents.filter((a) => needsYou(m, a)).sort(bySince);
    if (Date.now() > this.listBusyUntil || !this.displayedNeeds.length)
      this.displayedNeeds = next;
    else
      this.displayedNeeds = this.displayedNeeds
        .map((a) => m.agents.find((b) => b.m === a.m && b.term === a.term) ?? a)
        .filter((a) => !isQuiet(a) && (!a.box || m.listed.includes(a)));
    const managed = m.agents.filter((a) => !a.box && isQuiet(a));
    const working = managed.filter((a) => a.status === "working").length;
    return html`<section
      data-testid="agents-list"
      class="agents-list list-pane"
      @pointerdown=${this.busy}
      @pointerup=${this.busy}
      @scroll=${this.busy}
    >
      <header class="pane-header">
        <h1>Agents</h1>
        <!-- An installed app has no browser menu, so no other way to a new version. -->
        <button
          class="icon-btn reload"
          data-once
          aria-label=${this.reloading ? "Reloading…" : "Reload noclip"}
          aria-busy=${this.reloading}
          title=${this.reloading ? "Reloading…" : "Reload noclip"}
          @click=${this.reload}
        >
          ${icon("reload")}
        </button>
        ${
          // Said only while something is wrong, and not of a break of a moment.
          this.health === "Live" || this.health === "Connecting"
            ? nothing
            : html`<button
                class="health"
                data-state=${this.health.toLowerCase()}
                aria-label=${`Connection: ${this.health}. Details`}
                @click=${this.showHealth}
              >
                ${this.health}
              </button>`
        }
        <span class="sr-only" role="status"
          >${this.health === "Live" || this.health === "Connecting" ? "" : this.health}</span
        >
        ${
          canStartAgents(m)
            ? html`<button
                class="icon-btn"
                aria-label="New agent"
                aria-current=${m.route === newAgent ? "page" : "false"}
                title="New agent (Alt+A)"
                @click=${() => this.navigate(newAgent)}
              >
                ${icon("plus")}
              </button>`
            : nothing
        }
        <button
          class="icon-btn"
          aria-label="History"
          data-page="/history"
          aria-current=${m.route === "/history" ? "page" : "false"}
          @click=${() => this.openPage("/history")}
        >
          ${icon("history")}
        </button>
        <button
          class="icon-btn"
          aria-label="Settings"
          data-page="/settings"
          aria-current=${m.route === "/settings" ? "page" : "false"}
          @click=${() => this.openPage("/settings")}
        >
          ${icon("settings")}
        </button>
      </header>
      <div class="list-scroll">
        ${
          this.displayedNeeds.length
            ? html`<section data-testid="needs-you" class="needs-section">
                <h2 class="group-h group-h--attention">
                  <span
                    >Needs you<span class="count"
                      >${` · ${this.displayedNeeds.length}`}</span
                    ></span
                  >
                </h2>
                ${this.displayedNeeds.map((a) => this.row(a, true))}
              </section>`
            : nothing
        }
        <div class="machine-groups">
          ${m.boxes.map((box) => {
            const copies = m.boxLogins.of(box.box)?.done ?? {};
            // Of a harness the box was given later. A copy asked for since has its own words.
            const first = Object.entries(box.noLogin ?? {}).filter(
              ([kind]) => !copies[kind],
            );
            const logins = m.boxCreate.noLogin(box.box).map((file) => {
              // The harness whose login it is, by the file's folder.
              const harness = m.boxSupport?.harnesses.find((h) =>
                file.startsWith(`.${h.kind}/`),
              );
              return harness?.name ?? file;
            });
            for (const [kind, result] of first)
              if (result === "none") logins.push(harnessName(m, kind));
            const inBox = rows.filter((a) => a.box?.box === box.box);
            const ended = inBox.filter((a) => inStoppedFold(m, a));
            const others = inBox.filter((a) => !ended.includes(a));
            const off = !!m.boxSupport?.off;
            const asked = m.boxAsks.pending(box);
            const deleting = asked === "delete";
            const pending = m.online || deleting ? asked : undefined;
            const halted = m.boxAsks.stopped(box);
            const busy = deleting || pending === "stop";
            const note = boxNote(box, off, pending);
            const host = box.kind === "host";
            const offer = halted || busy ? undefined : boxOffer(box, off);
            const why = halted
              ? "Its processes have stopped."
              : busy
                ? ""
                : boxWhy(box, off);
            const failure = m.boxAsks.failure(box);
            const unmounted = mountable(m, box)
              ? box.bindMounts!.filter((x) => x.state === "out")
              : [];
            const openSheet = () =>
              this.dispatchEvent(
                new CustomEvent("box-sheet", {
                  detail: box.box,
                  bubbles: true,
                }),
              );
            return html`<section
              data-testid="box-group"
              data-box=${box.box}
              class="machine-group box-group"
            >
              <div class="box-head">
                <h2>
                  <button
                    class="group-h"
                    aria-expanded=${!m.folded[`box:${box.box}`] ? "true" : "false"}
                    @click=${() => m.toggleMachine(`box:${box.box}`)}
                  >
                    ${icon(host ? "host" : "box")}<span class="box-name"
                      >${host ? "Host" : html`<span class="sr-only">Box </span>${box.label}`}</span
                    ><span class="chev" aria-hidden="true"></span
                    ><span
                      class=${`note note--box ${boxWaits(note) ? "note--waits" : ""}`}
                      >${note}</span
                    >
                  </button>
                </h2>
                ${
                  // The room is kept where a box offers nothing, so the words stay in one column.
                  (offer ||
                    (!busy &&
                      (canDelete(m, box) ||
                        copiesLogins(m, box) ||
                        takesHarnesses(m, box) ||
                        mountable(m, box)))) &&
                  !host
                    ? html`<button
                        class="icon-btn box-more"
                        aria-label=${`Box ${box.label} actions`}
                        @click=${openSheet}
                      >
                        ${icon("more")}
                      </button>`
                    : off
                      ? nothing
                      : html`<span class="box-more"></span>`
                }
              </div>
              <div ?hidden=${!!m.folded[`box:${box.box}`]}>
                ${
                  box.deletion && !deleting
                    ? html`<div class="box-notice">
                        <p>${boxStatus(box).why}</p>
                        <button
                          class="btn"
                          data-once
                          ?disabled=${!m.online || !m.boxSupport?.delete}
                          @click=${() => void m.boxAsks.remove(m, box)}
                        >
                          Try again
                        </button>
                        <details>
                          <summary>Details</summary>
                          <p>${box.deletion.why}</p>
                          ${box.deletion.left.map((path) => html`<p>${path}</p>`)}
                          ${
                            box.reason === "delete_files"
                              ? html`<p>
                                    If you leave these folders, any logins still
                                    in the box's home folder stay there too.
                                  </p>
                                  <button
                                    class="btn delete-box"
                                    data-once
                                    ?disabled=${!m.online || !m.boxSupport?.delete}
                                    @click=${() => void m.boxAsks.remove(m, box, true)}
                                  >
                                    Remove it from noclip and leave these
                                    folders
                                  </button>`
                              : nothing
                          }
                        </details>
                      </div>`
                    : nothing
                }
                ${why ? html`<p class="box-notice">${why}</p>` : nothing}
                ${
                  unmounted.length
                    ? html`<button
                        type="button"
                        class="box-notice box-unmounted"
                        @click=${() =>
                          this.dispatchEvent(
                            new CustomEvent("box-sheet", {
                              detail: { box: box.box, folders: true },
                              bubbles: true,
                            }),
                          )}
                      >
                        ${
                          unmounted.length > 1
                            ? `Can't mount ${unmounted.length} folders`
                            : `Can't mount ${attachmentName(unmounted[0]!.path)}`
                        }
                      </button>`
                    : nothing
                }
                ${failure ? html`<p class="box-notice" role="status">${failure}</p>` : nothing}
                ${[
                  ...new Set(
                    [
                      ...Object.entries(copies),
                      ...first.filter(([, result]) => result !== "none"),
                    ]
                      .filter(([, result]) => result !== "copied")
                      .map(([kind, result]) =>
                        loginTrouble(m, box, kind, result),
                      ),
                  ),
                ].map(
                  (said) =>
                    html`<p class="box-notice" role="status">${said}</p>`,
                )}
                ${logins.length && box.phase !== "deleting" ? html`<p class="box-notice">No ${logins.join(" or ")} login to copy.</p>` : nothing}
                ${
                  pending === "start"
                    ? html`<p class="box-act box-wait" role="status">
                        <span class="spinner"></span
                        >${offer?.button === "Check again" ? "Checking…" : "Starting…"}
                      </p>`
                    : offer?.button
                      ? html`<button
                          class="btn btn-quiet box-act"
                          data-once
                          ?disabled=${!m.online}
                          @click=${() => (offer.button === "Stop…" ? openSheet() : void m.boxAsks.send(m, box, "start"))}
                        >
                          ${host && offer.button === "Stop…" ? "Stop host…" : offer.button}
                        </button>`
                      : nothing
                }
                ${repeat(
                  [
                    ...others.filter((a) => !isQuiet(a)),
                    ...others.filter(isQuiet),
                  ],
                  agentKey,
                  (a) => this.row(a),
                )}
                ${ended.length ? this.stoppedFold(box.box, ended) : nothing}
                ${
                  !deleting && !inBox.length && this.knownIdle(box)
                    ? html`<p class="box-notice">
                        ${picks(m, box).length ? "No agents." : "Agents can't be started here."}
                      </p>`
                    : nothing
                }
              </div>
            </section>`;
          })}
          ${m.boxes.length && m.listed.length ? this.newBox() : nothing}
          ${
            // A machine that isn't there and has nothing listed may well be off on purpose. One
            // of another version is a fault the user can mend.
            m.machines
              .filter(
                (machine) =>
                  machine.state === "up" ||
                  machine.state === "incompatible" ||
                  m.agents.some((a) => a.m === machine.m && !a.box),
              )
              .map(
                (machine) =>
                  html`<section
                    data-testid="machine-group"
                    data-machine=${machine.m}
                    class="machine-group"
                  >
                    <h2 data-testid="machine-heading" data-machine=${machine.m}>
                      <button
                        class="group-h"
                        aria-expanded=${!m.folded[machine.m] ? "true" : "false"}
                        @click=${() => m.toggleMachine(machine.m)}
                      >
                        <span>${machine.label}</span
                        ><span class="chev" aria-hidden="true"></span
                        ><span class="note"
                          >${machine.state === "up" ? "" : machine.state === "incompatible" ? "version doesn't match" : `not connected${machine.since ? ` since ${time(machine.since)}` : ""}`}</span
                        >
                      </button>
                    </h2>
                    <div ?hidden=${!!m.folded[machine.m]}>
                      ${m.agents.filter((a) => a.m === machine.m && !a.box && !isQuiet(a)).map((a) => this.row(a))}
                    </div>
                  </section>`,
              )
          }
          ${
            managed.length
              ? html`<section data-testid="managed-group" class="machine-group">
                  <h2>
                    <button
                      class="group-h"
                      aria-expanded=${!m.folded.managed ? "true" : "false"}
                      @click=${() => m.toggleMachine("managed")}
                    >
                      <span
                        >Managed<span class="count"
                          >${` · ${managed.length}`}</span
                        ></span
                      ><span class="chev" aria-hidden="true"></span
                      ><span class="note"
                        >${working ? `${working} working` : ""}</span
                      >
                    </button>
                  </h2>
                  <div ?hidden=${!!m.folded.managed}>
                    ${managed.map((a) => this.row(a))}
                  </div>
                </section>`
              : nothing
          }
          ${m.boxes.length || !m.listed.length ? nothing : this.newBox()}
          ${
            // A hub that never had boxes is not told of them here (api.md §2.9, `off`).
            m.boxSupport?.off && m.boxes.length
              ? html`<p class="boxes-off" data-testid="boxes-off">
                  Boxes are off: ${m.boxSupport.off}
                </p>`
              : nothing
          }
        </div>
        ${
          !m.ready
            ? html`<div class="skeleton">Connecting to your workspace…</div>`
            : !m.listed.length
              ? this.none()
              : nothing
        }
        ${
          // With no agents, the last thing in the list.
          m.listed.length ? nothing : this.newBox()
        }
      </div>
    </section>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-agents": HubAgents;
  }
}
