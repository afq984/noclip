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
type Change = { agent?: string | undefined; deleted?: boolean; forgotten?: number; revisions: ChangeContent[]; comments: SentChangeComment[] };
const room = 100 * 1024 * 1024;

const inPage = typeof document !== "undefined";
const stored = "noclip-mock-changes";

export class MockChanges {
  /** Whether the next welcome says that the hub does changes. */
  offered = true;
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
    const content = { title: title ?? kept.revisions.at(-1)!.title, at, files };
    const revision = kept.revisions.push(content);
    this.save();
    return { change: id, ...this.revision(content, revision) };
  }
  private revision({ title, at, files }: ChangeContent, revision: number): ChangeRevision {
    return {
      revision, title, at, files: files.length,
      added: files.reduce((n, f) => n + f.added, 0), removed: files.reduce((n, f) => n + f.removed, 0),
    };
  }
  /** The changes of `change.listed`: the agent's, the newest first. */
  list(box: string, agent: string) {
    const changes: ChangeSummary[] = [];
    let used = 0;
    for (const [key, kept] of Object.entries(this.changes)) {
      if (!key.startsWith(`${box}/`) || kept.deleted || (kept.agent && kept.agent !== agent)) continue;
      const bytes = kept.revisions.reduce((n, r) => n + new TextEncoder().encode(JSON.stringify(r.files)).length, 0);
      used += bytes;
      changes.push({
        change: key.slice(box.length + 1), bytes,
        revisions: kept.revisions.map((r, i) => this.revision(r, i + 1)).slice(kept.forgotten).reverse(),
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
  /** Keeps the latest revision only, as a hub that doesn't keep every one. */
  forgetEarlier(box: string, change: string) {
    const kept = this.of(box, change);
    if (kept) kept.forgotten = kept.revisions.length - 1;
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
  /** The two addresses of `change.content`, or nothing where there's no such revision. */
  async open(box: string, change: string, revision: number) {
    const kept = this.of(box, change);
    const content = kept?.revisions[revision - 1];
    if (!kept || !content || revision <= (kept.forgotten ?? 0)) return;
    return { content: await this.address(content), comments: await this.address(kept.comments) };
  }
}
