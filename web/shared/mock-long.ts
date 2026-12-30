import type { ErrorCode, TranscriptEvent } from "./protocol.ts";

/** What a page of a long conversation holds: things said, steps alone, things said around a
 * compaction, or first rows of the file that show nothing. A page is cut where its size says:
 * one may end in a turn's steps (`unended`) and the next begin with more of them (`midturn`). */
export type LongPage =
  "talk" | "steps" | "compacted" | "unended" | "midturn" | "nothing";

/** How the mock answers `conv.before` for a long conversation from here on. */
export type LongControl = {
  /** The pages, oldest first, ending with the one an opening shows. */
  pages?: LongPage[];
  /** How long an answer takes, in milliseconds. */
  wait?: number;
  /** Answers wait until this is false again. */
  hold?: boolean;
  /** The next answers are refusals; "" ends that. */
  refuse?: ErrorCode | "";
};

/** A conversation of many pages, read back one `conv.before` at a time, as the hub reads further
 * back in a long session file: each answer takes a moment. */
export class MockLong {
  private pages: LongPage[] = [
    "nothing",
    "talk",
    "compacted",
    "talk",
    "steps",
    "steps",
    "talk",
    "talk",
  ];
  private wait = 600;
  private held: (() => void)[] | undefined;
  private refusal: ErrorCode | undefined;
  /** How many earlier pages were asked for. */
  asked = 0;
  readonly identity: string;
  /** A box's or the host's events have `uid`s; a local History file has none. */
  private uids: boolean;
  constructor(identity: string, uids: boolean) {
    this.identity = identity;
    this.uids = uids;
  }

  set({ pages, wait, hold, refuse }: LongControl) {
    if (pages) this.pages = pages;
    if (wait !== undefined) this.wait = wait;
    if (refuse !== undefined) this.refusal = refuse || undefined;
    if (hold) this.held ??= [];
    else if (hold === false) {
      const held = this.held ?? [];
      this.held = undefined;
      for (const answer of held) answer();
    }
  }

  /** The offset a page's rows are numbered from: the newest page's stays, however many there
   * are before it. */
  private base(page: number) {
    return (1000 - (this.pages.length - 1 - page)) * 100_000 + 1;
  }

  /** The page an opening shows. */
  newest() {
    const last = this.pages.length - 1;
    return {
      events: this.events(last),
      start: `long:gen:${this.base(last)}`,
      cursor: `cursor:long:gen:pv:${this.base(last) + 99_999}:anchor`,
      fromStart: last === 0,
    };
  }

  /** The page before the position `before`, given to `answer` when its time has come, or the
   * refusal given to `refuse`. */
  before(
    before: string,
    answer: (page: {
      events: TranscriptEvent[];
      start: string;
      cursor: string;
      fromStart: boolean;
    }) => void,
    refuse: (code: ErrorCode) => void,
  ) {
    this.asked++;
    const to = Number(before.split(":").at(-1));
    const reply = () => {
      if (this.refusal) return refuse(this.refusal);
      const page = Math.max(
        0,
        this.pages.filter((_, i) => this.base(i) < to).length - 1,
      );
      answer({
        events: this.events(page),
        start: `long:gen:${this.base(page)}`,
        cursor: `cursor:long:gen:pv:${to}:anchor`,
        fromStart: page === 0,
      });
    };
    const later = () => setTimeout(reply, this.wait);
    if (this.held) this.held.push(later);
    else later();
  }

  private events(page: number): TranscriptEvent[] {
    const kind = this.pages[page]!;
    // Counted from the newest, so that a page's words are the same whatever comes before it.
    const n = this.pages.length - page;
    const events: TranscriptEvent[] = [];
    let offset = this.base(page);
    const row = <T extends Omit<TranscriptEvent, "id" | "uid">>(body: T) => {
      events.push({
        id: `${offset}:0`,
        ...(this.uids ? { uid: `long-${offset}` } : {}),
        ...body,
      } as unknown as TranscriptEvent);
      offset += 100;
    };
    const step = (step: number) => {
      const callId = `long-${n}-${step}`;
      row({
        kind: "call",
        callId,
        name: "Bash",
        tool: "exec",
        title: `Check ${n}.${step}`,
        command: { text: "go test ./..." },
      });
      row({ kind: "result", callId, status: "ok", text: "ok", lines: 1 });
    };
    if (kind === "steps") for (let i = 0; i < 8; i++) step(i);
    else if (kind !== "nothing") {
      if (kind === "midturn") {
        for (let i = 6; i < 9; i++) step(i);
        row({ kind: "text", text: `Answer ${n}.0. All checks pass.` });
      }
      for (let turn = 1; turn <= 5; turn++) {
        row({
          kind: "user",
          source: "prompt",
          text: `Question ${n}.${turn}: what does this part do?`,
        });
        step(turn);
        row({
          kind: "text",
          text:
            `Answer ${n}.${turn}. ` +
            "It reads the file back a page at a time. ".repeat(3),
        });
        if (kind === "compacted" && turn === 3)
          row({ kind: "boundary", type: "compaction" });
      }
      if (kind === "unended") {
        row({ kind: "user", source: "prompt", text: "Run the checks." });
        for (let i = 6; i < 9; i++) step(i);
      }
    }
    return events;
  }
}
