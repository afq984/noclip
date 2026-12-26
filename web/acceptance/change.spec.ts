import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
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
    await expect(head(page, "old.txt → new.txt")).toBeVisible();
    await expect(file(page, "old.txt → new.txt")).toContainText(
      "No lines changed.",
    );
    await expect(file(page, "logo.png")).toContainText(
      "Binary file, not shown.",
    );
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
          const node = [...el.childNodes].find(
            (n) => n.nodeType === 3 && n.textContent,
          )!;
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

  await page.evaluate(
    ({ own, change, files }) => {
      window.__mockHub!.presentChange("host", { agent: own, change, files });
    },
    { own, change, files: changed.slice(0, 1) },
  );
  await expect(view(page)).toContainText("Revision 2 is here");
  await expect(file(page, "run.sh")).toBeVisible();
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
    /Idempotency key for POST \/orders,\s*Revision 1 ·\s*5 files/,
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
