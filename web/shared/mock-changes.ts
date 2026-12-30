/**
 * The mock hub's presented changes (api.md, "Presented changes"). What `change.open` gives the
 * addresses of is put on the preview server (scripts/server.mjs); what a reload of the page would
 * lose is kept in the tab's storage.
 */
import type {
  ChangeContent, ChangeRevision, ChangeSummary, FileDiff, LineComment, SentChangeComment,
} from "./protocol.ts";

/** What an agent presents: with `change`, a new revision of it, whose title may be left out.
 * `agent` is the box's agent that presents it, where a list is to tell agents apart. */
export type Presented = { agent?: string; change?: string; title?: string; files: FileDiff[] };
/** A deleted change stays, empty, so that its ID isn't used again. */
type Change = { agent?: string | undefined; deleted?: boolean; revisions: ChangeContent[]; comments: SentChangeComment[] };
const room = 100 * 1024 * 1024;

const inPage = typeof document !== "undefined";
const stored = "noclip-mock-changes";

export class MockChanges {
  /** Whether the next welcome says that the hub does changes. */
  offered = true;
  /** And that box agents present them too, not Host's alone. */
  boxes = true;
  /** What it says in `welcome.boxes`: the hub keeps changes where it takes uploads. Without
   * `boxes` it's an older hub, which says it of Host's alone. */
  welcome(boxes: readonly { kind?: string }[], uploads: boolean) {
    const box = uploads && boxes.length > 0;
    if (!this.offered || !(box || boxes.some((b) => b.kind === "host"))) return {};
    return { changes: true, ...(box && this.boxes ? { boxChanges: true as const } : {}) };
  }
  /** How many of a change's revisions a list has room for: the older ones are left out. */
  fits = Infinity;
  private changes: Record<string, Change> = {};
  private turn = 0;
  constructor() {
    if (inPage) this.changes = JSON.parse(sessionStorage.getItem(stored) ?? "{}");
  }
  private save() {
    if (inPage) sessionStorage.setItem(stored, JSON.stringify(this.changes));
  }
  /** IDs are a box's own. */
  private of(box: string, change: string) {
    return this.changes[`${box}/${change}`];
  }
  present(box: string, { agent, change, title, files }: Presented, at: number): ChangeRevision & { change: string } {
    const id = change ?? `c${Object.keys(this.changes).filter((key) => key.startsWith(`${box}/`)).length + 1}`;
    const kept = (this.changes[`${box}/${id}`] ??= { agent, revisions: [], comments: [] });
    const content = { title: title ?? kept.revisions.at(-1)!.title, at, files, ...(agent ? { agent } : {}) };
    const revision = kept.revisions.push(content);
    this.save();
    return { change: id, ...this.revision(content, revision) };
  }
  private revision({ title, at, files, agent }: ChangeContent, revision: number): ChangeRevision {
    return {
      ...(agent ? { agent } : {}),
      revision, title, at, files: files.length,
      added: files.reduce((n, f) => n + f.added, 0), removed: files.reduce((n, f) => n + f.removed, 0),
    };
  }
  /** A revision takes `least` of the room at least. */
  private bytes(kept: Change, least = 0) {
    return kept.revisions.reduce((n, r) => n + Math.max(least, new TextEncoder().encode(JSON.stringify(r.files)).length), 0);
  }
  /** The changes of `change.listed`: the agent's, the newest first. `used` is of all the box has, or Host. */
  list(box: string, agent: string) {
    const changes: ChangeSummary[] = [];
    const used = Object.entries(this.changes).reduce(
      (n, [key, kept]) => n + (key.startsWith(`${box}/`) ? this.bytes(kept, 4096) : 0), 0);
    for (const [key, kept] of Object.entries(this.changes)) {
      if (!key.startsWith(`${box}/`) || kept.deleted
        || (kept.agent && kept.agent !== agent && !kept.revisions.some((r) => r.agent === agent))) continue;
      changes.push({
        change: key.slice(box.length + 1), bytes: this.bytes(kept),
        revisions: kept.revisions.map((r, i) => this.revision(r, i + 1)).reverse().slice(0, this.fits),
      });
    }
    // The later presented first, also where the mock's clock stood still between them.
    changes.reverse().sort((a, b) => b.revisions[0]!.at - a.revisions[0]!.at);
    return { changes, used, limit: room };
  }
  /** Keeps the comments of a message that are on changes, with them. */
  sent(box: string, agent: string, comments: readonly LineComment[], at: number) {
    for (const comment of comments)
      if (comment.change) this.of(box, comment.change.id)?.comments.push({ at, agent, comment });
    this.save();
  }
  /** Whether there was such a change to delete. */
  delete(box: string, change: string) {
    const kept = this.of(box, change);
    if (!kept || kept.deleted) return false;
    Object.assign(kept, { deleted: true, revisions: [], comments: [] });
    this.save();
    return true;
  }
  /** An address that gives `value`. */
  private async address(value: unknown) {
    const letters = "abcdefghijklmnopqrstuvwxyz234567";
    const blob = "blb_" + Array.from(crypto.getRandomValues(new Uint8Array(16)), (n) => letters[n % 32]).join("");
    const url = `/v1/blob/${blob}?t=${++this.turn}`;
    if (inPage) await fetch(url, { method: "PUT", body: JSON.stringify(value) });
    return url;
  }
  /** What `change.content` has, or nothing where there's no such revision. */
  async open(box: string, change: string, revision: number) {
    const kept = this.of(box, change);
    const content = kept?.revisions[revision - 1];
    if (!kept || !content) return;
    const latest = kept.revisions.length;
    return { latest, content: await this.address(content), comments: await this.address(kept.comments) };
  }
}
