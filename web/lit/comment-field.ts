import type { ReactiveController, ReactiveControllerHost } from "lit";
import { boxText } from "./box-send.ts";
import {
  commentsOf,
  dropComment,
  keepComment,
  type Comment,
} from "./comments.ts";
import { atDesk } from "./enter.ts";
import type { HubStore } from "./model.ts";

/** An agent, as far as its comments go. */
type Owner = { m: string; term: string };

/** The one comment whose field is open in a view of a file or a change: what's typed there is
 * kept as it comes, and the field comes up again after the app has gone. */
export class CommentField implements ReactiveController {
  writing: { c: Comment; owner: Owner; fresh?: boolean } | undefined;
  /** The comment whose field takes the cursor as it comes up. */
  focusOn = "";

  constructor(
    private host: ReactiveControllerHost,
    private model: () => HubStore,
    /** Whose comments the view on screen takes, if any. */
    private owner: () => Owner | undefined,
  ) {
    host.addController(this);
  }

  /** A field that was deleted or sent from the chip's list, open beside it, goes: it would keep
   * the comment again. */
  hostUpdated() {
    const writing = this.writing;
    if (
      writing &&
      boxText(writing.c.text).trim() &&
      !commentsOf(this.model(), writing.owner).some(
        (c) => c.id === writing.c.id,
      )
    )
      this.set(undefined);
  }

  private set(writing: CommentField["writing"]) {
    this.writing = writing;
    this.host.requestUpdate();
  }

  /** Brings up `c`'s field, after closing the one that's open. */
  open(c: Comment) {
    const owner = this.owner();
    if (!owner) return;
    this.finish();
    this.focusOn = c.id;
    const fresh = !commentsOf(this.model(), owner).some((x) => x.id === c.id);
    this.set({ c, owner: { m: owner.m, term: owner.term }, fresh });
  }

  /** What's in the field is kept as it's typed, the field still open. */
  type(text: string, c = this.writing?.c) {
    if (!this.writing || !c) return;
    this.set({ ...this.writing, c: { ...c, text } });
    keepComment(this.model(), this.writing!.owner, {
      ...this.writing!.c,
      open: true,
    });
  }

  /** Whether `id` is in the field, wasn't kept before it came up and has nothing written: a new
   * comment that is called off, not deleted. */
  blank(id: string) {
    const writing = this.writing;
    return (
      writing?.c.id === id && !!writing.fresh && !boxText(writing.c.text).trim()
    );
  }

  /** What `c`'s card is drawn from, of its words. Of the open field only which button it has: the
   * words it has already. */
  drawnAs(c: Comment) {
    if (c.id !== this.writing?.c.id) return c.text;
    return this.blank(c.id) ? "new" : "open";
  }

  private keep({ c: { open, ...c }, owner }: NonNullable<typeof this.writing>) {
    keepComment(this.model(), owner, c);
  }

  /** Closes the open field, keeping what's in it. */
  finish() {
    const writing = this.writing;
    if (!writing) return;
    this.set(undefined);
    this.keep(writing);
  }

  /** The view goes on to another file or change: what was in the field stays. Outside the
   * update that's under way, which watches what that writes. */
  leave() {
    const left = this.writing;
    if (left) queueMicrotask(() => this.keep(left));
    this.writing = undefined;
  }

  discard(id: string) {
    const owner = this.writing?.owner;
    if (owner) dropComment(this.model(), owner, id);
    this.set(undefined);
  }

  /** The comments that `here` takes, the open one as it stands in its field. `still` says
   * whether the view is still on them, a moment later. */
  all(here: (c: Comment) => boolean, still: () => boolean) {
    const owner = this.owner();
    if (!owner) return [];
    const open = this.writing?.c;
    const all = commentsOf(this.model(), owner).filter(here);
    // One that was being written when the app went comes up open again.
    const left = !open && all.find((c) => c.open);
    if (left) {
      // On a phone without the cursor, so that no keyboard comes up.
      if (atDesk()) this.focusOn = left.id;
      queueMicrotask(() => {
        if (!this.writing && still())
          this.set({ c: left, owner: { m: owner.m, term: owner.term } });
      });
    }
    if (!open || !here(open)) return all;
    return all.some((c) => c.id === open.id)
      ? all.map((c) => (c.id === open.id ? open : c))
      : [...all, open];
  }
}
