/**
 * The mock hub's presented changes (api.md, "Presented changes"). What `change.open` gives the
 * addresses of is put on the preview server (scripts/server.mjs); what a reload of the page would
 * lose is kept in the tab's storage.
 */
import type { ChangeContent, ChangeRevision, FileDiff, SentChangeComment } from "./protocol.ts";

/** What an agent presents: with `change`, a new revision of it, whose title may be left out. */
export type Presented = { change?: string; title?: string; files: FileDiff[] };
type Change = { revisions: ChangeContent[]; comments: SentChangeComment[] };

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
  present(box: string, { change, title, files }: Presented, at: number): ChangeRevision & { change: string } {
    const id = change ?? `c${Object.keys(this.changes).filter((key) => key.startsWith(`${box}/`)).length + 1}`;
    const kept = (this.changes[`${box}/${id}`] ??= { revisions: [], comments: [] });
    const content = { title: title ?? kept.revisions.at(-1)!.title, at, files };
    const revision = kept.revisions.push(content);
    this.save();
    return {
      change: id, revision, title: content.title, at, files: files.length,
      added: files.reduce((n, f) => n + f.added, 0), removed: files.reduce((n, f) => n + f.removed, 0),
    };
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
    if (!kept || !content) return;
    return { content: await this.address(content), comments: await this.address(kept.comments) };
  }
}
