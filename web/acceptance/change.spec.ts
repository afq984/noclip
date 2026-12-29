import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";
import type { FileDiff } from "../shared/protocol.ts";

/* A change an agent presented, where a file would be (api.md, "Presented changes"). */

const agent = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const long = `\thttp.Error(w, "an order needs an Idempotency-Key header, one for each order it places", 400)`;
const changed: FileDiff[] = [
  {
    path: "orders/handler.go",
    op: "modify",
    added: 2,
    removed: 1,
    hunks: [
      {
        old: [31, 3],
        new: [31, 4],
        lines: [
          " func (s *Server) CreateOrder() {",
          "-\torder := s.store.Insert(in)",
          `+${long}`,
          "+\treturn",
          " }",
        ],
      },
      { old: [90, 1], new: [91, 1], lines: [" // the end"] },
    ],
  },
  {
    path: "orders/keys.go",
    op: "add",
    added: 60,
    removed: 0,
    hunks: [
      {
        old: [0, 0],
        new: [1, 60],
        lines: Array.from({ length: 60 }, (_, i) => `+key ${i + 1}`),
      },
    ],
  },
  { path: "old.txt", moveTo: "new.txt", op: "move", added: 0, removed: 0 },
  { path: "logo.png", op: "add", added: 0, removed: 0, binary: true },
  {
    path: "run.sh",
    op: "modify",
    added: 1,
    removed: 1,
    oldMode: "100644",
    newMode: "100755",
    oldNoNewline: true,
    hunks: [{ old: [1, 1], new: [1, 1], lines: ["-exit 1", "+exit 0"] }],
  },
];

const view = (page: Page) =>
  page.getByRole("dialog", { name: "Change viewer" });
const file = (page: Page, name: string) =>
  view(page).getByRole("region", { name, exact: true });
const head = (page: Page, name: string) =>
  file(page, name).locator(".change-head button");
const summary = (page: Page) => view(page).locator(".viewer-details small");
const lines = (page: Page, name: string) =>
  file(page, name)
    .locator(".change-line")
    .evaluateAll((rows) =>
      rows.map((row) =>
        [...row.children].map((cell) =>
          (cell as HTMLElement).checkVisibility() ? cell.textContent : null,
        ),
      ),
    );

/** Has the agent present a change, and opens a revision of it. */
async function open(page: Page, revision = 1, goto = true) {
  if (goto) {
    await page.goto(agent);
    await expect(page.getByTestId("composer-input")).toBeVisible();
  }
  await page.evaluate(
    ({ files, revision }) => {
      const { change } = window.__mockHub!.presentChange("host", {
        title: "Idempotency key for POST /orders",
        files,
      });
      document.querySelector("hub-transcript")!.model.openChange({
        box: "host",
        change,
        revision,
        title: "Idempotency key",
      });
    },
    { files: changed, revision },
  );
  await expect(view(page)).toBeVisible();
}

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("it stands beside the conversation, with every file and its lines", async ({
    page,
  }) => {
    await open(page);
    await expect(view(page).locator(".viewer-details b")).toHaveText(
      "Idempotency key for POST /orders",
    );
    await expect(summary(page)).toHaveText(
      /Revision\s+1\s+·\s+5 files\s+·\s+\+63 −2/,
    );
    // The list makes way, and the conversation stays usable.
    await expect(page.locator(".desktop-agents")).toBeHidden();
    await expect(page.getByTestId("conversation")).not.toHaveAttribute("inert");
    await page.getByTestId("composer-input").fill("Two things:");
    const box = (await view(page).boundingBox())!;
    expect([box.x, box.width]).toEqual([400, 706]);

    expect(await lines(page, "orders/handler.go")).toEqual([
      ["31", "31", " ", "func (s *Server) CreateOrder() {"],
      ["32", "", "−", "\torder := s.store.Insert(in)"],
      ["", "32", "+", long],
      ["", "33", "+", "\treturn"],
      ["33", "34", " ", "}"],
      ["90", "91", " ", "// the end"],
    ]);
    await expect(
      file(page, "orders/handler.go").locator(".change-hunk"),
    ).toHaveText(["@@ −31,3 +31,4 @@", "@@ −90,1 +91,1 @@"]);
    await expect(head(page, "orders/keys.go")).toContainText("New");
    await expect(head(page, "logo.png")).toHaveText(/^\s*logo\.png\s*New\s*$/);
    // The code starts at one place in every file, whatever its line numbers.
    const lefts = await view(page)
      .locator(".file-line-text")
      .evaluateAll((cells) =>
        cells.map((cell) => cell.getBoundingClientRect().left),
      );
    expect(new Set(lefts).size).toBe(1);
    await expect(head(page, "old.txt → new.txt")).toBeVisible();
    await expect(file(page, "old.txt → new.txt")).toContainText(
      "No lines changed.",
    );
    await expect(file(page, "logo.png")).toContainText(
      "Binary file, not shown.",
    );
    // Where nothing was added or removed there are no counts.
    await expect(head(page, "logo.png")).not.toContainText("+0");
    await expect(head(page, "old.txt → new.txt")).not.toContainText("+0");
    await expect(head(page, "orders/keys.go")).toContainText("+60 −0");
    await expect(file(page, "run.sh").locator(".change-note")).toHaveText([
      "Mode 100644 → 100755",
      "No newline at end of file",
    ]);

    // A line wraps, its rest further in than it begins: nothing scrolls sideways.
    const stage = view(page).locator(".viewer-stage");
    expect(await stage.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(
      0,
    );
    const wrapped = file(page, "orders/handler.go")
      .locator(".file-line-text")
      .nth(2);
    const starts = await wrapped.evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      return [...range.getClientRects()].map((r) => r.left);
    });
    expect(starts.length).toBeGreaterThan(1);
    expect(starts.at(-1)!).toBeGreaterThan(starts[0]!);
    // A tab is as wide as four characters.
    const [plain, tabbed] = await file(page, "orders/handler.go")
      .locator(".file-line-text")
      .evaluateAll((texts) =>
        texts.slice(0, 2).map((el) => {
          const range = document.createRange();
          // The first that's more than space: a colour parts the text.
          const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
          let node = walk.nextNode()!;
          while (!/\S/.test(node.textContent!)) node = walk.nextNode()!;
          const at = node.textContent!.search(/\S/);
          range.setStart(node, at);
          range.setEnd(node, at + 1);
          const { left, width } = range.getBoundingClientRect();
          return (left - el.getBoundingClientRect().left) / width;
        }),
      );
    expect(tabbed! - plain!).toBeCloseTo(4, 0);

    // Neither a number nor a mark is part of what's selected.
    const copied = await file(page, "orders/handler.go").evaluate((el) => {
      const rows = el.querySelectorAll(".change-line");
      const range = document.createRange();
      range.setStartBefore(rows[1]!);
      range.setEndAfter(rows[3]!);
      getSelection()!.removeAllRanges();
      getSelection()!.addRange(range);
      return getSelection()!.toString();
    });
    expect(
      copied
        .split("\n")
        .map((l) => l.trim())
        .filter(Boolean),
    ).toEqual(["order := s.store.Insert(in)", long.trim(), "return"]);
  });

  test("Escape and its × close it, and the list is back", async ({ page }) => {
    await open(page);
    await expect(
      view(page).getByRole("button", { name: "Close change" }),
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(view(page)).toHaveCount(0);
    await expect(page.locator(".desktop-agents")).toBeVisible();
    await open(page, 1, false);
    await view(page).getByRole("button", { name: "Close change" }).click();
    await expect(view(page)).toHaveCount(0);
  });

  test("a file folds, and the list of files jumps to one", async ({ page }) => {
    await open(page);
    const stage = view(page).locator(".viewer-stage");
    const top = async (name: string) =>
      (await head(page, name).boundingBox())!.y -
      (await stage.boundingBox())!.y;
    // In the middle of a long file its head stays at the top.
    await file(page, "orders/keys.go")
      .getByText("key 40")
      .scrollIntoViewIfNeeded();
    expect(await top("orders/keys.go")).toBeCloseTo(1, 0);
    await head(page, "orders/keys.go").click();
    await expect(head(page, "orders/keys.go")).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    await expect(
      file(page, "orders/keys.go").locator(".change-line"),
    ).toHaveCount(0);
    await expect(head(page, "orders/keys.go")).toBeInViewport();

    const count = view(page).getByRole("button", { name: "5 files" });
    await count.click();
    const listed = view(page).getByRole("list", { name: "Files" });
    await expect(listed.getByRole("button")).toHaveCount(5);
    await expect(
      listed.getByRole("button", { name: /logo\.png/ }),
    ).not.toContainText("+0");
    // Escape closes the list first.
    await page.keyboard.press("Escape");
    await expect(listed).toHaveCount(0);
    await expect(view(page)).toBeVisible();
    await count.click();
    await listed.getByRole("button", { name: /orders\/keys\.go/ }).click();
    // Unfolded again, at the top, the keyboard on its head.
    await expect(listed).toHaveCount(0);
    await expect(head(page, "orders/keys.go")).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    await expect(head(page, "orders/keys.go")).toBeFocused();
    expect(await top("orders/keys.go")).toBeCloseTo(1, 0);
  });

  test("it says so where the change isn't there, and waits for the hub", async ({
    page,
  }) => {
    await open(page, 7);
    await expect(view(page)).toContainText("This change isn't here anymore.");
    await expect(summary(page)).toHaveText("Revision 7");
    await view(page).getByRole("button", { name: "Close change" }).click();
    await expect(view(page)).toHaveCount(0);

    await open(page, 1, false);
    await expect(file(page, "run.sh")).toBeVisible();
    await page.reload();
    // Still open after a reload, as a file is.
    await expect(file(page, "run.sh")).toBeVisible();
  });
});

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("it fills the screen, with one column of numbers, and Back closes it", async ({
    page,
  }) => {
    await open(page);
    expect(await view(page).boundingBox()).toMatchObject({ x: 0, width: 390 });
    await expect(page.getByTestId("conversation")).toHaveAttribute("inert");
    // The new number, or a removed line's old one.
    expect(
      (await lines(page, "orders/handler.go")).map((l) => l.slice(0, 2)),
    ).toEqual([
      [null, "31"],
      ["32", null],
      [null, "32"],
      [null, "33"],
      [null, "34"],
      [null, "91"],
    ]);
    const stage = view(page).locator(".viewer-stage");
    expect(await stage.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(
      0,
    );
    await page.goBack();
    await expect(view(page)).toHaveCount(0);
    await expect(page.getByTestId("composer-input")).toBeVisible();
  });
});

test("the conversation's ⋯ lists the agent's changes, the newest first, and opens one", async ({
  page,
}) => {
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate((files) => {
    const m = document.querySelector("hub-transcript")!.model;
    const own = m.agent!.box!.agent;
    const hub = window.__mockHub!;
    const { change } = hub.presentChange("host", {
      agent: own,
      title: "Idempotency key for POST /orders",
      files,
    });
    hub.presentChange("host", { agent: own, change, files: files.slice(0, 1) });
    hub.presentChange("host", { agent: own, title: "Newer", files });
    hub.presentChange("host", { agent: "another", title: "Theirs", files });
  }, changed);
  const more = page.getByRole("button", { name: "More", exact: true });
  await more.click();
  await page.getByRole("button", { name: "Changes", exact: true }).click();
  const list = page.getByRole("dialog", { name: "Changes" });
  await expect(list.locator(".change-row > span:first-child")).toHaveText([
    "Newer",
    "Idempotency key for POST /orders",
  ]);
  await expect(list.locator(".change-meta").last()).toHaveText(
    /^Revision 2 ·\s+[\w: ]+·\s+\d+ (B|KB)$/,
  );
  await expect(list.locator(".change-room")).toHaveText(
    /^\s*\d+ (B|KB) of 100 MB used\s*$/,
  );
  await page.keyboard.press("Escape");
  await expect(list).toBeHidden();
  await expect(more).toBeFocused();

  await more.click();
  await page.getByRole("button", { name: "Changes", exact: true }).click();
  await list
    .getByRole("button", { name: /^Idempotency key.*Revision 2/ })
    .click();
  await expect(list).toBeHidden();
  await expect(summary(page)).toHaveText(/^\s*Revision\s+2\s+·\s+1 file\s+·/);
});

test("a hub that keeps no changes has none under the conversation's ⋯", async ({
  page,
}) => {
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  const more = page.getByRole("button", { name: "More", exact: true }),
    changes = page.getByRole("button", { name: "Changes", exact: true });
  await more.click();
  await expect(changes).toBeVisible();
  await page.keyboard.press("Escape");

  await page.evaluate(() => {
    window.__mockHub!.offerChanges(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          !document.querySelector("hub-transcript")!.model.boxSupport?.changes,
      ),
    )
    .toBe(true);
  await more.click();
  await expect(page.getByRole("button", { name: "Rename" })).toBeVisible();
  await expect(changes).toHaveCount(0);
});

test("where only the latest revision is kept, an earlier one leads to it", async ({
  page,
}) => {
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate((files) => {
    const hub = window.__mockHub!;
    const { change } = hub.presentChange("host", { title: "Keys", files });
    hub.presentChange("host", { change, files: files.slice(0, 1) });
    hub.forgetEarlier("host", change);
    // As from the line of revision 1, under which the second is known of.
    document.querySelector("hub-transcript")!.model.openChange({
      box: "host",
      change,
      revision: 1,
      latest: 2,
      title: "Keys",
    });
  }, changed);
  await expect(view(page).getByRole("status")).toHaveText(
    "Revision 1 isn't here anymore.",
  );
  await view(page).getByRole("button", { name: "Show revision 2" }).click();
  await expect(summary(page)).toHaveText(/^\s*Revision\s+2\s+·\s+1 file\s+·/);
});

test("a change is deleted only once confirmed, and closes where it is open", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await open(page);
  await expect(view(page)).toBeVisible();
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name: "Changes", exact: true }).click();
  const list = page.getByRole("dialog", { name: "Changes" });
  const remove = list.getByRole("button", {
    name: "Delete Idempotency key for POST /orders…",
  });
  await remove.click();
  await expect(list).toContainText("Delete this change?");
  await expect(list).toContainText(
    "Deletes it from noclip. Files on the computer stay as they are",
  );
  // Cancel stands beside what it cancels.
  const [cancel, act] = await Promise.all(
    ["Cancel", "Delete change"].map((name) =>
      list.getByRole("button", { name, exact: true }).boundingBox(),
    ),
  );
  expect(cancel!.y).toBe(act!.y);
  expect(cancel!.x + cancel!.width).toBeLessThan(act!.x);
  // What deletes for good is red, as on a box.
  const colour = (name: string) =>
    list
      .getByRole("button", { name, exact: true })
      .evaluate((el) => getComputedStyle(el).color);
  expect(await colour("Delete change")).not.toBe(await colour("Cancel"));
  await list.getByRole("button", { name: "Cancel" }).click();
  await remove.click();
  await list.getByRole("button", { name: "Delete change" }).click();
  await expect(list).toContainText("No changes presented.");
  await expect(view(page)).toBeHidden();
  await expect(list.locator(".change-room")).toHaveCount(0);
});

test("a later revision is told, not put in place of the one being read, and each can be chosen", async ({
  page,
}) => {
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  const { own, change } = await page.evaluate((files) => {
    const m = document.querySelector("hub-transcript")!.model;
    const own = m.agent!.box!.agent;
    const { change, title } = window.__mockHub!.presentChange("host", {
      agent: own,
      title: "Idempotency key for POST /orders",
      files,
    });
    m.openChange({ box: "host", change, revision: 1, title });
    return { own, change };
  }, changed);
  await expect(file(page, "run.sh")).toBeVisible();
  const revision = view(page).locator(".change-revision");
  await expect(revision).toHaveCount(0);
  const close = view(page).getByRole("button", { name: "Close change" }),
    top = (await close.boundingBox())!.y;

  await page.evaluate(
    ({ own, change, files }) => {
      window.__mockHub!.presentChange("host", { agent: own, change, files });
    },
    { own, change, files: changed.slice(0, 1) },
  );
  await expect(view(page)).toContainText("Revision 2 is here");
  await expect(file(page, "run.sh")).toBeVisible();
  // The head stays under the pointer, and Show ends where the files' counts do.
  expect((await close.boundingBox())!.y).toBe(top);
  const right = (at: Locator) =>
    at.evaluate((e) => {
      const words = new Range();
      words.selectNodeContents(e);
      return Math.round(words.getBoundingClientRect().right);
    });
  expect(await right(view(page).getByRole("button", { name: "Show" }))).toBe(
    await right(file(page, "run.sh").locator(".change-counts")),
  );
  await view(page).getByRole("button", { name: "Show" }).click();
  await expect(summary(page)).toHaveText(/^\s*Revision 2\s+·\s+1 file\s+·/);
  await expect(file(page, "run.sh")).toHaveCount(0);
  await expect(view(page)).not.toContainText("is here");
  await expect(revision).toBeFocused();

  await revision.click();
  const list = view(page).getByRole("list", { name: "Revisions" });
  await expect(list.getByRole("button")).toHaveText([
    "Revision 2",
    "Revision 1",
  ]);
  await expect(list.locator("[aria-current=true]")).toHaveText("Revision 2");
  await page.keyboard.press("Escape");
  await expect(list).toHaveCount(0);
  await expect(view(page)).toBeVisible();
  await revision.click();
  await list.getByRole("button", { name: "Revision 1" }).click();
  await expect(file(page, "run.sh")).toBeVisible();
  // Chosen, so it isn't news.
  await expect(view(page)).not.toContainText("is here");
  await expect(revision).toHaveText("Revision 1");
  await view(page).getByRole("button", { name: "Close change" }).click();
  await expect(view(page)).toHaveCount(0);
});

/** The steps of a turn, some of which present. Returns the change's ID. */
function steps(page: Page, files: FileDiff[]) {
  return page.evaluate((files) => {
    const m = document.querySelector("hub-transcript")!.model;
    const hub = window.__mockHub!;
    const own = m.agent!.box!.agent;
    const key = m.agent!.conv!.key;
    let off = 1;
    const run = (title: string) => {
      off += 1;
      hub.appendEvents("box:host", key, [
        {
          id: `${off}:0`,
          kind: "call",
          callId: `c${off}`,
          name: "Bash",
          tool: "exec",
          title,
        },
        {
          id: `${off}:1`,
          kind: "result",
          callId: `c${off}`,
          status: "ok",
          lines: 1,
          text: title,
        },
      ]);
    };
    run("first");
    run("second");
    const { change } = hub.presentChange("host", {
      agent: own,
      title: "Idempotency key for POST /orders",
      files,
    });
    off = 100_000;
    run("after");
    hub.appendEvents("box:host", key, [
      { id: "200000:0", kind: "text", text: "An order can now be sent twice." },
    ]);
    return change;
  }, files);
}

test("a card stands below the step that presented, outside the folded steps, and opens the change", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  const change = await steps(page, changed);
  const card = page.locator(".change-card");
  await expect(card).toHaveText(
    /Idempotency key for POST \/orders\s*5 files ·\s*\+63\s*−2/,
  );
  const group = page.getByRole("log").locator(".folded-steps");
  await expect(group.locator("summary")).toContainText("3 steps");
  await expect(group).not.toHaveAttribute("open");
  // The step that came after starts a group of its own, below the card, 8 px from each.
  const after = page.getByRole("log").locator(".steps", { hasText: "after" });
  const box = async (locator: typeof card) => (await locator.boundingBox())!;
  const [above, at, below] = [
    await box(group),
    await box(card),
    await box(after),
  ];
  expect(at.y - (above.y + above.height)).toBeCloseTo(8, 0);
  expect(below.y - (at.y + at.height)).toBeCloseTo(8, 0);

  await expect(card).toHaveAttribute("aria-current", "false");
  await card.click();
  await expect(file(page, "run.sh")).toBeVisible();
  await expect(card).toHaveAttribute("aria-current", "true");
  await page.keyboard.press("Escape");
  await expect(view(page)).toHaveCount(0);
  await expect(card).toBeFocused();

  // A later revision has a card of its own, and the first one is a line that still opens.
  await page.evaluate(
    ({ change, files }) => {
      const own =
        document.querySelector("hub-transcript")!.model.agent!.box!.agent;
      window.__mockHub!.presentChange("host", { agent: own, change, files });
    },
    { change, files: changed.slice(0, 1) },
  );
  await expect(card).toHaveText(/Revision 2 · 1 file ·\s*\+2\s*−1/);
  const earlier = page.locator("button.change-past");
  await expect(earlier).toHaveText(
    "Idempotency key for POST /orders · Revision 1",
  );
  await earlier.click();
  await expect(file(page, "run.sh")).toBeVisible();
  await expect(view(page)).not.toContainText("is here");
  await expect(earlier).toHaveAttribute("aria-current", "true");

  // Deleted, both are lines that don't open.
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name: "Changes", exact: true }).click();
  const list = page.getByRole("dialog", { name: "Changes" });
  await list.getByRole("button", { name: /^Delete Idempotency/ }).click();
  await list.getByRole("button", { name: "Delete change" }).click();
  await expect(page.locator("p.change-past")).toHaveText([
    "Idempotency key for POST /orders · Deleted",
    "Idempotency key for POST /orders · Deleted",
  ]);
  await expect(page.locator("button.change-past, .change-card")).toHaveCount(0);
});

/** Keeps the payload of each `box.send`. */
const record = (page: Page) =>
  page.evaluate(() => {
    const store = document.querySelector("hub-transcript")!.model;
    const ask = store.askRequest.bind(store);
    const sent: unknown[] = [];
    Object.assign(window, { sent });
    store.askRequest = (message) => {
      if (message.t === "box.send") sent.push(message.payload);
      return ask(message);
    };
  });
const sent = (page: Page) =>
  page.evaluate(() => (window as unknown as { sent: unknown[] }).sent);
const chip = (page: Page) => page.getByTestId("comment-chip");
const card = (page: Page) => view(page).locator(".comment");
const field = (page: Page, on: string) =>
  view(page).getByRole("textbox", { name: `Comment on ${on}` });
const gutter = (page: Page, name: string, line: string) =>
  file(page, name).getByRole("button", {
    name: `Comment on ${line}`,
    exact: true,
  });
const add = (page: Page) =>
  view(page).getByRole("button", { name: "Add comment" }).click();

test.describe("comments on a change's lines", () => {
  test.use({ viewport: { width: 1106, height: 723 } });
  const handler = "orders/handler.go";

  test("go on added and removed lines, wait with those on files, and are sent", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    await gutter(page, handler, "removed line 32").click();
    await field(page, "removed line 32").fill("Keep Insert.");
    await add(page);
    await expect(card(page).locator("small")).toHaveText("Removed line 32");
    await expect(chip(page)).toHaveText(/1 comment\s*Revision 1/);

    // A drag over removed and added lines: their numbers are of two files.
    const from = await gutter(page, handler, "removed line 32").boundingBox();
    const to = await gutter(page, handler, "line 33").boundingBox();
    await page.mouse.move(from!.x + 4, from!.y + 4);
    await page.mouse.down();
    await page.mouse.move(to!.x + 4, to!.y + 4);
    await page.mouse.up();
    await field(page, "removed line 32 to line 33").fill("Both of these.");
    await add(page);
    await expect(card(page)).toHaveCount(2);
    // Each card is below the last of its lines.
    await expect(
      file(page, handler).locator(".line-block > *:not(.change-note)"),
    ).toHaveText([
      /@@/,
      /31/,
      /32/,
      /Keep Insert/,
      /32/,
      /33/,
      /Both of/,
      /}/,
      /@@/,
      /the end/,
    ]);
    await expect(view(page).locator(".range-line")).toHaveCount(2);

    // They're the change's and its revision's, after a reload too.
    await page.reload();
    await expect(card(page)).toHaveCount(2);
    await record(page);
    await page.getByTestId("composer-input").fill("Two things:");
    await page.getByRole("button", { name: "Send" }).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect(await sent(page)).toEqual([
      {
        text: "Two things:",
        comments: [
          expect.objectContaining({
            path: handler,
            line: 32,
            lines: ["\torder := s.store.Insert(in)"],
            text: "Keep Insert.",
            change: { id: "c1", revision: 1, marks: "-", old: true },
          }),
          expect.objectContaining({
            line: 32,
            endLine: 33,
            change: { id: "c1", revision: 1, marks: "-++", old: true },
          }),
        ],
      },
    ]);
    const [{ comments }] = (await sent(page)) as [{ comments: object[] }];
    for (const comment of comments)
      for (const key of ["id", "title", "hash", "of", "open"])
        expect(comment).not.toHaveProperty(key);
    await expect(chip(page)).toHaveCount(0);

    // Sent, they stay where they were, and aren't changed any more.
    const sentCards = view(page).locator(".comment--sent");
    await expect(sentCards).toHaveCount(2);
    await expect(card(page)).toHaveCount(2);
    await expect(sentCards.first().locator("small")).toHaveText(
      /^Removed line 32 · Sent [\w: ]+$/,
    );
    await expect(sentCards.getByRole("button")).toHaveCount(0);
    await page.reload();
    await expect(sentCards).toHaveCount(2);
    // A later revision has none of them.
    await page.evaluate((files) => {
      window.__mockHub!.presentChange("host", { change: "c1", files });
      const m = document.querySelector("hub-transcript")!.model;
      m.openChange({ box: "host", change: "c1", revision: 2, title: "" });
    }, changed);
    await expect(summary(page)).toHaveText(/^\s*Revision\s+2\s+·/);
    await expect(file(page, handler)).toBeVisible();
    await expect(card(page)).toHaveCount(0);
  });

  test("a range stays in its file, and Escape closes the field before the change", async ({
    page,
  }) => {
    await open(page);
    const from = await gutter(page, handler, "line 33").boundingBox();
    const to = await gutter(page, "orders/keys.go", "line 2").boundingBox();
    await page.mouse.move(from!.x + 4, from!.y + 4);
    await page.mouse.down();
    await page.mouse.move(to!.x + 4, to!.y + 4);
    await page.mouse.up();
    await field(page, "line 33").fill("Only this.");
    await page.keyboard.press("Escape");
    await expect(view(page).getByRole("textbox")).toHaveCount(0);
    await expect(card(page)).toContainText("Only this.");
    await page.keyboard.press("Escape");
    await expect(view(page)).toHaveCount(0);
  });

  test("from the chip's list, a comment's change opens at it", async ({
    page,
  }) => {
    await open(page);
    await gutter(page, "orders/keys.go", "line 50").click();
    await field(page, "line 50").fill("Why fifty?");
    await add(page);
    await page.getByRole("button", { name: "Close change" }).click();
    await expect(view(page)).toHaveCount(0);
    await chip(page).click();
    const list = page.getByRole("dialog", { name: "Comments" });
    // Away from the change, the place names it: else it would read as a file's.
    await expect(list.locator(".comment-row small")).toHaveText(
      "keys.go:50 · Idempotency key for POST /orders · revision 1",
    );
    await list
      .getByRole("button", { name: /Why fifty/ })
      .first()
      .click();
    await expect(card(page)).toBeInViewport();
    await expect(summary(page)).toHaveText(/^\s*Revision\s+1\s+·/);
    // Also with its file folded, the change still open.
    await head(page, "orders/keys.go").click();
    await expect(card(page)).toHaveCount(0);
    await chip(page).click();
    await list
      .getByRole("button", { name: /Why fifty/ })
      .first()
      .click();
    await expect(card(page)).toBeInViewport();
  });

  test("a hub that offers no comments has a change without them", async ({
    page,
  }) => {
    await page.goto(agent);
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(() => {
      window.__mockHub!.offerComments(false);
      window.__mockHub!.online(false);
      window.__mockHub!.online(true);
    });
    await open(page, 1, false);
    await expect(file(page, handler)).toBeVisible();
    await expect(view(page).locator("[data-gutter]")).toHaveCount(0);
  });
});

test.describe("comments on a change's lines, on a phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("a tap marks a line, and the bar asks for the comment", async ({
    page,
  }) => {
    await open(page);
    const bar = view(page).getByTestId("comment-bar");
    await expect(bar).toContainText(/Tap a line or select text to\s+comment/);
    const line = (text: string) =>
      view(page)
        .locator(".change-line", { hasText: text })
        .locator(".file-line-text");
    await line("order := s.store").tap();
    await expect(bar).toContainText("Removed line 32");
    await line("return").first().tap();
    await expect(bar).toContainText("Removed line 32 to line 33");
    // Another file's line starts anew.
    await line("key 2").first().tap();
    await expect(bar).toContainText("Line 2");
    await bar.getByRole("button", { name: "Comment" }).click();
    await field(page, "line 2").fill("A constant.");
    await add(page);
    await expect(bar).toContainText("1 comment");
    await bar.getByRole("button", { name: "Write message" }).click();
    await expect(view(page)).toHaveCount(0);
    await expect(page.getByTestId("composer-input")).toBeFocused();
  });
});

/** Selects from the `from`th character of one line's text to the `to`th of another's. */
const select = (page: Page, from: [string, number], to: [string, number]) =>
  page.evaluate(
    ({ from, to }) => {
      const place = ([line, at]: [string, number]) => {
        const text = [...document.querySelectorAll(".file-line-text")].find(
          (e) => e.textContent!.includes(line),
        )!;
        const node = document.createTreeWalker(text, NodeFilter.SHOW_TEXT);
        let found = node.nextNode() as Text;
        while (!found.data) found = node.nextNode() as Text;
        return [found, at] as const;
      };
      const range = document.createRange();
      range.setStart(...place(from));
      range.setEnd(...place(to));
      getSelection()!.removeAllRanges();
      getSelection()!.addRange(range);
    },
    { from, to },
  );
const underlined = (page: Page) =>
  page.evaluate(() =>
    [...(CSS.highlights.get("comment-words") ?? [])]
      .concat([...(CSS.highlights.get("comment-words-stands") ?? [])])
      .map((r) => r.toString()),
  );

test.describe("comments on words of a change", () => {
  test.use({ viewport: { width: 1106, height: 723 } });
  const comment = (page: Page) => view(page).locator(".select-comment");

  test("selected words take a comment, which keeps them underlined also once sent", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    // "store.Insert" of the removed line.
    await select(page, ["order := s.store", 12], ["order := s.store", 24]);
    await page.mouse.up();
    await comment(page).click();
    await view(page).getByRole("textbox").fill("Keep the store.");
    await add(page);
    // A removed line's words have their column, as an added one's do.
    await expect(card(page).locator("small")).toContainText(
      "Removed line 32:13 “",
    );
    await expect.poll(() => underlined(page)).toHaveLength(1);
    const [words] = await underlined(page);
    const named = [
      "handler.go, removed line 32:13 · Idempotency key for POST /orders · revision 1",
      `“${words}”`,
    ];
    await chip(page).click();
    const list = page.getByRole("dialog", { name: "Comments" });
    await expect(list.locator(".comment-row small")).toHaveText(named);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);

    // Words of two files take none.
    await select(page, ["// the end", 3], ["key 2", 3]);
    await page.mouse.up();
    await page.waitForTimeout(100);
    await expect(comment(page)).toHaveCount(0);

    await page.getByTestId("composer-input").click();
    await page.getByRole("button", { name: "Send" }).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    const [{ comments }] = (await sent(page)) as [
      { comments: { selection: { text: string } }[] },
    ];
    expect(comments[0]!.selection.text).toBe(words);
    await expect(view(page).locator(".comment--sent small")).toContainText(
      `Removed line 32:13 “${words}” · Sent`,
    );
    // The message has no title to go by where the conversation shows no card for the change.
    await expect(
      page.getByRole("log").locator(".comment-row small"),
    ).toHaveText([
      "handler.go, removed line 32:13 · revision 1 of a change",
      `“${words}”`,
    ]);
    await expect.poll(() => underlined(page)).toEqual([words]);
  });
});

test.describe("comments on words of a change, on a phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("the bar offers a comment on what's selected", async ({ page }) => {
    await open(page);
    await select(page, ["// the end", 3], ["// the end", 6]);
    const bar = view(page).getByTestId("comment-bar");
    await expect(bar).toContainText("“the”");
    await bar.getByRole("button", { name: "Comment" }).tap();
    await view(page).getByRole("textbox").fill("Which end?");
    await add(page);
    await expect(card(page).locator("small")).toContainText("“the”");
  });
});

test("a deleted change takes the comments on it that weren't sent, also from an open field", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate((files) => {
    const m = document.querySelector("hub-transcript")!.model;
    const own = m.agent!.box!.agent;
    const hub = window.__mockHub!;
    const { change, title } = hub.presentChange("host", {
      agent: own,
      title: "Idempotency key for POST /orders",
      files,
    });
    hub.presentChange("host", { agent: own, change, files });
    m.openChange({ box: "host", change, revision: 2, title });
  }, changed);
  await gutter(page, "orders/handler.go", "line 33").click();
  await field(page, "line 33").fill("One.");
  await add(page);
  // Still in its field as the change goes.
  await gutter(page, "orders/handler.go", "line 91").click();
  await field(page, "line 91").fill("Two.");

  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name: "Changes", exact: true }).click();
  const list = page.getByRole("dialog", { name: "Changes" });
  await expect(list.locator(".change-meta")).toContainText(
    "2 comments not sent",
  );
  await list.getByRole("button", { name: /^Delete Idempotency/ }).click();
  await expect(list).toContainText("Deletes both revisions from noclip.");
  await expect(list).toContainText(
    "2 comments you haven't sent are deleted too.",
  );
  await list.getByRole("button", { name: "Delete change" }).click();
  await expect(view(page)).toHaveCount(0);
  await expect(list).toContainText("No changes presented.");
  await page.keyboard.press("Escape");
  await expect(chip(page)).toHaveCount(0);
  await page.reload();
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(chip(page)).toHaveCount(0);
});

test("from the keyboard the lines' numbers are one stop, and arrows go along them", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await open(page);
  const stops = view(page).locator("[data-gutter][tabindex='0']");
  await expect(stops).toHaveCount(1);
  await stops.focus();
  await expect(gutter(page, "orders/handler.go", "line 31")).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(
    gutter(page, "orders/handler.go", "removed line 32"),
  ).toBeFocused();
  await page.keyboard.press("Shift+ArrowDown");
  await page.keyboard.press("Enter");
  await expect(field(page, "removed line 32 to line 32")).toBeFocused();
  await page.keyboard.press("Escape");
  // With the first file folded, the stop is in the next.
  await head(page, "orders/handler.go").click();
  await expect(stops).toHaveCount(1);
  await expect(stops).toHaveAccessibleName("Comment on line 1");
});

test("a long title is cut, never the revision or the place; no counts where nothing changed", async ({
  page,
}) => {
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  const title =
    "Idempotency key for POST /orders, so that a client that retries places one order";
  await page.evaluate(
    ({ title, files }) => {
      const m = document.querySelector("hub-transcript")!.model;
      const own = m.agent!.box!.agent;
      const hub = window.__mockHub!;
      const { change } = hub.presentChange("host", {
        agent: own,
        title,
        files,
      });
      hub.presentChange("host", { agent: own, change, files });
      // Nothing added or removed in any of its files.
      hub.presentChange("host", {
        agent: own,
        title: "A picture and a new name",
        files: files.slice(2, 4),
      });
    },
    { title, files: changed },
  );
  const log = page.getByRole("log");
  await expect(
    log.locator(".change-card").filter({ hasText: "A picture" }),
  ).toHaveText(/^\s*A picture and a new name\s*2 files\s*$/);

  const cut = (locator: ReturnType<Page["locator"]>) =>
    locator.evaluate((el) => el.scrollWidth > el.clientWidth);
  const earlier = log.locator("button.change-past");
  await expect(earlier).toHaveText(`${title} · Revision 1`);
  await expect.poll(() => cut(earlier.locator("bdi"))).toBe(true);
  await expect(earlier.locator("span span")).toBeInViewport({ ratio: 1 });

  await earlier.click();
  await gutter(page, "orders/keys.go", "line 50").click();
  await field(page, "line 50").fill("Why fifty?");
  await add(page);
  await page.getByRole("button", { name: "Close change" }).click();
  await page.getByTestId("composer-input").click();
  await page.getByRole("button", { name: "Send" }).click();
  // The message names it by the title the conversation has.
  const named = log.locator(".comment-row small");
  await expect(named).toHaveText(`keys.go:50 · ${title} · revision 1`);
  // Polled: the message is drawn anew as the conversation takes it in.
  await expect.poll(() => cut(named.locator("bdi"))).toBe(true);
  for (const part of await named.locator("span").all())
    await expect(part).toBeInViewport({ ratio: 1 });
  // One row: the title gives way before anything moves to the next.
  expect((await named.boundingBox())!.height).toBeLessThan(24);
});

test("a diff with one path twice takes comments on either", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  // As git shows a file that became a link: deleted, and added anew.
  await page.evaluate(() => {
    const { change } = window.__mockHub!.presentChange("host", {
      title: "Link it",
      files: [
        {
          path: "conf",
          op: "delete",
          added: 0,
          removed: 2,
          hunks: [{ old: [1, 2], new: [0, 0], lines: ["-a", "-b"] }],
        },
        {
          path: "conf",
          op: "add",
          added: 1,
          removed: 0,
          hunks: [{ old: [0, 0], new: [1, 1], lines: ["+/etc/conf"] }],
        },
      ],
    });
    document.querySelector("hub-transcript")!.model.openChange({
      box: "host",
      change,
      revision: 1,
      title: "Link it",
    });
  });
  const second = view(page).getByRole("region", { name: "conf" }).nth(1);
  await second.getByRole("button", { name: "Comment on line 1" }).click();
  await second.getByRole("textbox").fill("To where?");
  await add(page);
  await expect(second.locator(".comment")).toContainText("To where?");
  await expect(card(page)).toHaveCount(1);
});

test("sent comments come also where their change is asked for again as they load", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await open(page);
  await gutter(page, "orders/handler.go", "line 33").click();
  await field(page, "line 33").fill("Sent.");
  await add(page);
  await page.getByTestId("composer-input").click();
  await page.getByRole("button", { name: "Send" }).click();
  await expect(view(page).locator(".comment--sent")).toHaveCount(1);
  await page.getByRole("button", { name: "Close change" }).click();
  await expect(view(page)).toHaveCount(0);

  // The answer with the sent comments is held back.
  await page.evaluate(() => {
    const real = window.fetch;
    window.fetch = async (...args) => {
      const response = await real(...args);
      if ((await response.clone().text()).startsWith("["))
        await new Promise((release) => Object.assign(window, { release }));
      return response;
    };
  });
  const again = () =>
    page.evaluate(() =>
      document.querySelector("hub-transcript")!.model.openChange({
        box: "host",
        change: "c1",
        revision: 1,
        title: "",
      }),
    );
  await again();
  await expect(file(page, "orders/handler.go")).toBeVisible();
  await page.waitForFunction(() => "release" in window);
  await again();
  await page.evaluate(() =>
    (window as unknown as { release(): void }).release(),
  );
  await expect(view(page).locator(".comment--sent")).toHaveCount(1);
});

test("a change's lines are coloured, each side of it followed by itself", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  const goFile: FileDiff = {
    path: "serve.go",
    op: "modify",
    added: 2,
    removed: 2,
    hunks: [
      {
        old: [1, 3],
        new: [1, 3],
        lines: [
          "-/* Serves a page,",
          '-   if "asked". */',
          "+// Serves a page.",
          '+var name = "if"',
          " return",
        ],
      },
    ],
  };
  await page.evaluate((file) => {
    const { change } = window.__mockHub!.presentChange("host", {
      title: "Colours",
      files: [file],
    });
    document.querySelector("hub-transcript")!.model.openChange({
      box: "host",
      change,
      revision: 1,
      title: "Colours",
    });
  }, goFile);
  const rows = view(page).locator(".change-line");
  await expect(rows).toHaveCount(5);
  await expect(view(page).locator(".code-comment")).toHaveText([
    "/* Serves a page,",
    '   if "asked". */',
    "// Serves a page.",
  ]);
  // The comment that the removed lines are in isn't open in the added ones.
  await expect(view(page).locator(".code-keyword")).toHaveText([
    "var",
    "return",
  ]);
  await expect(view(page).locator(".code-string")).toHaveText(['"if"']);
  await expect(rows.locator(".file-line-text")).toHaveText([
    "/* Serves a page,",
    '   if "asked". */',
    "// Serves a page.",
    'var name = "if"',
    "return",
  ]);
});
