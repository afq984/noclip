import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Folders } from "../shared/mock-folders.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// The host's files to browse (tasks/file-browser.md, delivery 2): from a conversation's ⋯, a link
// to a folder and the folder of an open file. Over the whole screen on a phone, beside the
// conversation at a desk.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const sizes = [
  { name: "phone", width: 390, height: 844 },
  { name: "desk", width: 1106, height: 800 },
];
const has: Folders = {
  folders: ["~", "~/d", "~/d/notes", "~/d/noclip", "~/d/noclip/web", "/"],
  files: ["~/d/noclip/go.mod", "~/d/noclip/README.md", "~/d/todo.md", "/motd"],
  links: { "~/d/gone": "~/d/nothing", "~/d/latest": "~/d/noclip/go.mod" },
};

const files = (page: Page) => page.getByRole("dialog", { name: "Files" });
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const rows = (page: Page) => files(page).locator(".folder-rows .folder-name");
const path = (page: Page) =>
  files(page).getByRole("navigation", { name: "Folder" });
const row = (page: Page, name: string) =>
  files(page).locator(".folder-row", {
    has: page.locator(".folder-name", { hasText: name }),
  });
const title = (page: Page) => files(page).locator(".viewer-details b");

/** The conversation of a host agent that works in `cwd`. */
async function open(page: Page, cwd = "/home/me/d", folders = has) {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(
    ({ cwd, folders }) => {
      const hub = window.__mockHub!;
      hub.setFolders(folders);
      hub.upsert(
        [
          {
            m: "box:host",
            term: "a-2-idle",
            name: "importer",
            kind: "claude",
            agent: "claude",
            box: { box: "host", agent: "a-2-idle" },
            conv: { key: "claude/a-2-idle", liveness: "live" },
            status: "idle",
            since: 0,
            cwd,
          },
        ],
        [],
      );
    },
    { cwd, folders },
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
}
async function menu(page: Page) {
  await page.getByRole("button", { name: "More", exact: true }).click();
  return page.getByRole("button", { name: "Files", exact: true });
}
async function browse(page: Page) {
  await (await menu(page)).click();
  await expect(files(page)).toBeVisible();
}
const setFile = (page: Page, file: string, text: string) =>
  page.evaluate(
    ({ file, text }) =>
      window.__mockHub!.setFile(
        file,
        { kind: "text", size: text.length, modified: 1, data: btoa(text) },
        "/v1/file?t=one",
        undefined,
        undefined,
        "box:host",
      ),
    { file, text },
  );

for (const size of sizes)
  test(`${size.name}: folders and files from ⋯, and back the way one came`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await open(page);
    await setFile(page, "/home/me/d/noclip/go.mod", "module noclip\n");
    const url = page.url();
    await browse(page);
    await expect(title(page)).toHaveText("importer");
    await expect(path(page)).toHaveText(/~\s*\/\s*d/);
    // Folders first, then all else, each by name.
    await expect(rows(page)).toHaveText([
      "noclip",
      "notes",
      "gone",
      "latest",
      "todo.md",
    ]);
    await expect(row(page, "todo.md").locator(".folder-meta")).toContainText(
      " B · ",
    );
    await expect(row(page, "gone")).toBeDisabled();
    await expect(row(page, "gone").locator(".folder-meta")).toHaveText(
      "broken link",
    );
    await expect(row(page, "latest").locator(".folder-to")).toHaveText(
      "→ ~/d/noclip/go.mod",
    );
    await expect(files(page).getByRole("button", { name: /^Use/ })).toHaveCount(
      0,
    );
    // At a desk the conversation stays beside it.
    const box = (await files(page).boundingBox())!;
    if (size.name === "desk") expect(box.x).toBeGreaterThan(300);
    else expect(box.width).toBe(size.width);
    await row(page, "noclip").click();
    await expect(rows(page)).toHaveText(["web", "go.mod", "README.md"]);
    await row(page, "go.mod").click();
    await expect(view(page)).toContainText("module noclip");
    // It goes back to the folder, not out.
    await expect(
      view(page).getByRole("button", { name: "Close file" }),
    ).toHaveCount(0);
    await view(page)
      .getByRole("button", { name: "Back to the folder" })
      .click();
    await expect(view(page)).toHaveCount(0);
    await expect(rows(page)).toHaveText(["web", "go.mod", "README.md"]);
    // The browser's Back does the same, and then goes to the folder before.
    await row(page, "go.mod").click();
    await expect(view(page)).toBeVisible();
    await page.goBack();
    await expect(view(page)).toHaveCount(0);
    await expect(files(page)).toBeVisible();
    await page.goBack();
    await expect(rows(page)).toHaveText([
      "noclip",
      "notes",
      "gone",
      "latest",
      "todo.md",
    ]);
    await page.goForward();
    await expect(rows(page)).toHaveText(["web", "go.mod", "README.md"]);
    // × closes all of it at once, and the next Back leaves the agent.
    await row(page, "web").click();
    await expect(files(page).getByText("Empty folder")).toBeVisible();
    await files(page).getByRole("button", { name: "Close files" }).click();
    await expect(files(page)).toHaveCount(0);
    expect(page.url()).toBe(url);
    expect(
      await page.evaluate(() => (history.state as { files?: unknown })?.files),
    ).toBeUndefined();
    await expect(page.getByTestId("composer-input")).toBeVisible();
  });

test("a folder is left where it was, with the rows it had", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  const many = Array.from({ length: 90 }, (_, n) => `~/d/file-${n}`);
  await open(page, "/home/me/d", { folders: ["~", "~/d"], files: many });
  await page.evaluate(() => window.__mockHub!.folderPage(40));
  await setFile(page, "/home/me/d/file-60", "sixty\n");
  await browse(page);
  await expect(rows(page)).toHaveCount(40);
  await files(page).getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(80);
  await row(page, "file-60").scrollIntoViewIfNeeded();
  const stage = files(page).locator(".viewer-stage");
  const top = await stage.evaluate((e) => e.scrollTop);
  expect(top).toBeGreaterThan(0);
  await row(page, "file-60").click();
  await expect(view(page)).toContainText("sixty");
  await page.goBack();
  await expect(view(page)).toHaveCount(0);
  await expect(rows(page)).toHaveCount(80);
  expect(await stage.evaluate((e) => e.scrollTop)).toBe(top);
});

test("a folder is read again when asked, and on coming back to it", async ({
  page,
}) => {
  await open(page);
  await setFile(page, "/home/me/d/todo.md", "things\n");
  await browse(page);
  await expect(rows(page)).toContainText(["todo.md"]);
  const add = (name: string) =>
    page.evaluate(
      ({ has, name }) =>
        window.__mockHub!.setFolders({
          ...has,
          files: [...has.files!, `~/d/${name}`],
        }),
      { has, name },
    );
  await add("new-1");
  await expect(row(page, "new-1")).toHaveCount(0);
  await files(page)
    .getByRole("button", { name: "Read the folder again" })
    .click();
  await expect(row(page, "new-1")).toBeVisible();
  await row(page, "todo.md").click();
  await expect(view(page)).toContainText("things");
  await add("new-2");
  await page.goBack();
  await expect(row(page, "new-2")).toBeVisible();
});

test("a file that wasn't answered for, a first page without rows, and /", async ({
  page,
}) => {
  await open(page, "/home/me/d", {
    ...has,
    unread: ["~/d/todo.md"],
    slowStart: ["~/d"],
  });
  await setFile(page, "/home/me/d/todo.md", "things\n");
  await setFile(page, "/motd", "welcome\n");
  await browse(page);
  await expect(rows(page)).toContainText(["noclip", "todo.md"]);
  await expect(files(page).getByText("Empty folder")).toHaveCount(0);
  await expect(row(page, "todo.md")).toBeVisible();
  await expect(row(page, "todo.md").locator(".folder-meta")).toHaveCount(0);
  await row(page, "todo.md").click();
  await expect(view(page)).toContainText("things");
  await page.goBack();
  await files(page).getByRole("button", { name: "Type a path" }).click();
  await files(page).getByLabel("Path", { exact: true }).fill("/");
  await files(page).getByLabel("Path", { exact: true }).press("Enter");
  await row(page, "motd").click();
  await expect(view(page)).toContainText("welcome");
});

test("a new folder is made from the head, and a reload keeps one's place", async ({
  page,
}) => {
  await open(page);
  await browse(page);
  await files(page).getByRole("button", { name: "New folder" }).click();
  await files(page).getByLabel("Name", { exact: true }).fill("trial");
  await files(page).getByRole("button", { name: "Create" }).click();
  await expect(path(page)).toHaveText(/~\s*\/\s*d\s*\/\s*trial/);
  await expect(files(page).getByText("Empty folder")).toBeVisible();
  await page.goBack();
  await expect(rows(page)).toContainText(["trial"]);
  await page.goForward();
  await expect(path(page)).toHaveText(/~\s*\/\s*d\s*\/\s*trial/);
  await page.reload();
  // The mock hub begins again without the folder.
  await expect(files(page)).toContainText("No such folder: ~/d/trial");
  await files(page).getByRole("button", { name: "Close files" }).click();
  await expect(files(page)).toHaveCount(0);
  await expect(page.getByTestId("composer-input")).toBeVisible();
});

const linked: TranscriptEvent = {
  id: "900:0",
  kind: "text",
  text: "See [the app](d/noclip).",
  links: [{ target: "d/noclip", path: "/home/me/d/noclip" }],
  ts: "2026-11-07T12:00:00Z",
};
const say = async (page: Page) => {
  await page.evaluate((event) => {
    window.__mockHub!.setFile(
      "/home/me/d/noclip",
      { error: "folder" },
      undefined,
      undefined,
      undefined,
      "box:host",
    );
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]);
  }, linked);
  return page.getByTestId("transcript").getByRole("link", { name: "the app" });
};

for (const size of sizes)
  test(`${size.name}: a link to a folder opens it, and so does a file's folder`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await open(page);
    await setFile(page, "/home/me/d/noclip/go.mod", "module noclip\n");
    const link = await say(page);
    await link.click();
    await expect(rows(page)).toHaveText(["web", "go.mod", "README.md"]);
    await expect(view(page)).toHaveCount(0);
    // One step, straight back to the conversation.
    await page.goBack();
    await expect(files(page)).toHaveCount(0);
    await expect(view(page)).toHaveCount(0);
    await link.click();
    await row(page, "go.mod").click();
    await view(page).getByRole("button", { name: "Browse ~/d/noclip" }).click();
    await expect(view(page)).toHaveCount(0);
    await expect(rows(page)).toHaveText(["web", "go.mod", "README.md"]);
    await page.goBack();
    await expect(view(page)).toContainText("module noclip");
  });

test("a comment on a browsed file goes to the agent", async ({ page }) => {
  await page.setViewportSize(sizes[1]!);
  await open(page);
  await setFile(page, "/home/me/d/todo.md.go", "one\ntwo\n");
  await page.evaluate(
    (has) =>
      window.__mockHub!.setFolders({
        ...has,
        files: [...has.files!, "~/d/todo.md.go"],
      }),
    has,
  );
  await browse(page);
  await row(page, "todo.md.go").click();
  await view(page).locator("#L2 .file-line-number").click();
  await view(page)
    .getByRole("textbox", { name: /^Comment on/ })
    .fill("why two?");
  await view(page).getByRole("button", { name: "Add comment" }).click();
  await expect(page.getByTestId("comment-chip")).toBeVisible();
});

test("a hub that lists no files offers none", async ({ page }) => {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.offerBrowse(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(await menu(page)).toHaveCount(0);
  await page.keyboard.press("Escape");
  const link = await say(page);
  await link.click();
  await expect(view(page)).toContainText(
    "This is a folder. noclip can't show folders yet.",
  );
  await expect(files(page)).toHaveCount(0);
  await expect(view(page).getByRole("button", { name: /^Browse/ })).toHaveCount(
    0,
  );
});

for (const { name, ...viewport } of sizes)
  test(`${name}: the rows stand under the head's own marks and title`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await open(page);
    await browse(page);
    await expect(row(page, "todo.md")).toBeVisible();
    const box = async (selector: string) =>
      (await files(page).locator(selector).first().boundingBox())!;
    const middle = async (selector: string) => {
      const { x, width } = await box(selector);
      return x + width / 2;
    };
    expect(await middle(".folder-row svg")).toBeCloseTo(
      await middle(".viewer-close svg"),
      0,
    );
    expect(await middle(".folder-type svg")).toBeCloseTo(
      await middle(".viewer-bar > .icon-btn:last-child svg"),
      0,
    );
    expect((await box(".folder-name")).x).toBeCloseTo(
      (await box(".viewer-details b")).x,
      0,
    );
  });

const ninety: Folders = {
  folders: ["~", "~/d", "~/d/sub"],
  files: Array.from({ length: 90 }, (_, n) => `~/d/file-${n}`),
};
const refuseLater = (page: Page, why: "slow" | "busy") =>
  page.evaluate(
    (why) =>
      window.__mockHub!.refuseFolder({ why, folder: "~/d", later: true }),
    why,
  );
const reread = (page: Page) =>
  files(page).getByRole("button", { name: "Read the folder again" }).click();
const slow = "This folder took too long to read.";

test("a later page that doesn't come is said, and no row is dropped", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await open(page, "/home/me/d", ninety);
  await page.evaluate(() => window.__mockHub!.folderPage(40));
  await browse(page);
  await expect(rows(page)).toHaveCount(40);
  await files(page).getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(80);
  // Read again: the rows that were there stay.
  await refuseLater(page, "slow");
  await reread(page);
  await expect(files(page).getByText(slow)).toBeVisible();
  await expect(rows(page)).toHaveCount(80);
  // A busy hub is asked once more.
  await refuseLater(page, "busy");
  await reread(page);
  await expect(files(page).getByText(slow)).toHaveCount(0);
  await expect(rows(page)).toHaveCount(80);
  await expect(files(page).getByText("noclip is busy")).toHaveCount(0);
  // Back to it, there is nothing to keep: what came is shown, with what's missing said.
  await row(page, "sub").click();
  await expect(files(page).getByText("Empty folder")).toBeVisible();
  await refuseLater(page, "slow");
  await page.goBack();
  await expect(files(page).getByText(slow)).toBeVisible();
  await expect(rows(page)).toHaveCount(40);
  await expect(files(page).getByText("40 of 91 shown")).toBeVisible();
});

test("a folder whose pages never move on isn't asked without end", async ({
  page,
}) => {
  await open(page, "/home/me/d", { folders: ["~", "~/d"], stuck: ["~/d"] });
  await browse(page);
  await expect(files(page).getByText("Empty folder")).toBeVisible();
});

const newFolder = async (page: Page, name: string) => {
  await files(page).getByRole("button", { name: "New folder" }).click();
  await files(page).getByLabel("Name", { exact: true }).fill(name);
};

test("a new folder made late doesn't take one away from the file that's open", async ({
  page,
}) => {
  await open(page);
  await setFile(page, "/home/me/d/todo.md", "things\n");
  await browse(page);
  await newFolder(page, "newer");
  await page.evaluate(() => window.__mockHub!.holdFolders(true));
  await files(page).getByRole("button", { name: "Create" }).click();
  await row(page, "todo.md").click();
  await expect(view(page)).toContainText("things");
  await page.evaluate(() => window.__mockHub!.holdFolders(false));
  // Long enough for the answer to have done its harm.
  await page.waitForTimeout(500);
  await expect(view(page)).toContainText("things");
  await page.goBack();
  await expect(row(page, "newer")).toBeVisible();
  await expect(path(page)).toHaveText(/~\s*\/\s*d\s*$/);
});

const taken: [string, Partial<Folders>][] = [
  ["a file", { files: [...has.files!, "~/d/taken"] }],
  ["a link to nothing", { links: { "~/d/taken": "~/nowhere" } }],
];
for (const [what, extra] of taken)
  test(`after a lost New folder, ${what} of its name isn't gone into`, async ({
    page,
  }) => {
    await open(page);
    await browse(page);
    await newFolder(page, "taken");
    // Made by someone else meanwhile.
    await page.evaluate(
      (folders) => {
        window.__mockHub!.setFolders(folders);
        window.__mockHub!.refuseFolder({ why: "slow", folder: "~/d" });
      },
      { ...has, ...extra },
    );
    await files(page).getByRole("button", { name: "Create" }).click();
    await expect(row(page, "taken")).toBeVisible();
    await expect(path(page)).toHaveText(/~\s*\/\s*d\s*$/);
    await expect(files(page).getByLabel("Name", { exact: true })).toHaveValue(
      "taken",
    );
  });

test("an open folder closes on a hub that lists no files", async ({ page }) => {
  await open(page);
  await browse(page);
  await expect(row(page, "todo.md")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.offerBrowse(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
  await expect(files(page)).toHaveCount(0);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  expect(
    await page.evaluate(() => (history.state as { files?: unknown })?.files),
  ).toBeUndefined();
});

test("phone: the folder in a file's head opens, and keeps its name however long its path", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  const long = `~/d/${"a-long-name-".repeat(5)}`;
  await open(page, "/home/me/d", {
    folders: ["~", "~/d", long],
    files: [`${long}/x.txt`],
  });
  await setFile(page, `${long.replace("~", "/home/me")}/x.txt`, "ex\n");
  await browse(page);
  await files(page).locator(".folder-row").first().click();
  await row(page, "x.txt").click();
  await expect(view(page)).toContainText("ex");
  const folder = view(page).getByRole("button", { name: /^Browse/ });
  // It's cut short, not replaced whole by "…", and at its start: the folder's own name is in sight.
  expect((await folder.boundingBox())!.width).toBeGreaterThan(100);
  const [cut, first, last] = await folder.evaluate((e) => {
    // Lit puts a comment before the text.
    const text = [...e.querySelector("bdi")!.childNodes].find(
      (node): node is Text => node instanceof Text,
    )!;
    const box = e.getBoundingClientRect();
    const seen = (from: number) => {
      const range = document.createRange();
      range.setStart(text, from);
      range.setEnd(text, from + 1);
      const at = range.getBoundingClientRect();
      return at.left >= box.left - 1 && at.right <= box.right + 1;
    };
    return [e.scrollWidth > e.clientWidth, seen(0), seen(text.length - 1)];
  });
  expect([cut, first, last]).toEqual([true, false, true]);
  await folder.click({ position: { x: 20, y: 8 } });
  await expect(view(page)).toHaveCount(0);
  await expect(row(page, "x.txt")).toBeVisible();
});

test("a new folder made late, or with its answer lost, leaves every row", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await open(page, "/home/me/d", ninety);
  await page.evaluate(() => window.__mockHub!.folderPage(40));
  await setFile(page, "/home/me/d/file-60", "sixty\n");
  await browse(page);
  await expect(rows(page)).toHaveCount(40);
  await files(page).getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(80);
  await newFolder(page, "newer");
  await page.evaluate(() => window.__mockHub!.holdFolders(true));
  await files(page).getByRole("button", { name: "Create" }).click();
  await row(page, "file-60").click();
  await expect(view(page)).toContainText("sixty");
  await page.evaluate(() => window.__mockHub!.holdFolders(false));
  await page.waitForTimeout(500);
  await page.goBack();
  await expect(rows(page)).toHaveCount(80);
  // And where nobody knows whether it was made, with the name still in the field.
  await newFolder(page, "other");
  await page.evaluate(() =>
    window.__mockHub!.refuseFolder({ why: "slow", folder: "~/d" }),
  );
  await files(page).getByRole("button", { name: "Create" }).click();
  await expect(
    files(page).getByRole("button", { name: "Create" }),
  ).toBeEnabled();
  await page.waitForTimeout(500);
  await expect(rows(page)).toHaveCount(80);
});

const linkedFiles: TranscriptEvent = {
  id: "901:0",
  kind: "text",
  text: "See [notes](d/todo.md), [the module](d/noclip/go.mod) and [web](d/noclip/web).",
  links: [
    { target: "d/todo.md", path: "/home/me/d/todo.md" },
    { target: "d/noclip/go.mod", path: "/home/me/d/noclip/go.mod" },
    { target: "d/noclip/web", path: "/home/me/d/noclip/web" },
  ],
  ts: "2026-11-07T12:00:00Z",
};

test("at a desk, what the conversation opens keeps the folder", async ({
  page,
}) => {
  await page.setViewportSize(sizes[1]!);
  const many = Array.from({ length: 90 }, (_, n) => `~/d/notes/file-${n}`);
  await open(page, "/home/me/d", { ...has, files: [...has.files!, ...many] });
  await setFile(page, "/home/me/d/todo.md", "things\n");
  await setFile(page, "/home/me/d/noclip/go.mod", "module noclip\n");
  await page.evaluate((event) => {
    window.__mockHub!.folderPage(40);
    window.__mockHub!.setFile(
      "/home/me/d/noclip/web",
      { error: "folder" },
      undefined,
      undefined,
      undefined,
      "box:host",
    );
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]);
  }, linkedFiles);
  const said = (name: string) =>
    page.getByTestId("transcript").getByRole("link", { name, exact: true });
  await browse(page);
  await row(page, "notes").click();
  await expect(rows(page)).toHaveCount(40);
  await files(page).getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(80);
  await row(page, "file-60").scrollIntoViewIfNeeded();
  const stage = files(page).locator(".viewer-stage");
  const top = await stage.evaluate((e) => e.scrollTop);
  expect(top).toBeGreaterThan(0);
  const there = async () => {
    await expect(view(page)).toHaveCount(0);
    await expect(rows(page)).toHaveCount(80);
    await expect.poll(() => stage.evaluate((e) => e.scrollTop)).toBe(top);
  };
  const back = () =>
    view(page).getByRole("button", { name: "Back to the folder" }).click();

  await said("notes").click();
  await expect(view(page)).toContainText("things");
  // The next one takes its place: one step still leads back.
  await said("the module").click();
  await expect(view(page)).toContainText("module noclip");
  await back();
  await there();

  // A presented change lies on the folder as a file does.
  await said("notes").click();
  await page.evaluate(() => {
    const { change } = window.__mockHub!.presentChange("host", {
      title: "A change",
      files: [{ path: "a.txt", op: "add", added: 0, removed: 0 }],
    });
    document
      .querySelector("hub-transcript")!
      .model.openChange({ box: "host", change, revision: 1, title: "" });
  });
  const change = page.getByRole("dialog", { name: "Change viewer" });
  await expect(change).toBeVisible();
  await change.getByRole("button", { name: "Back to the folder" }).click();
  await expect(change).toHaveCount(0);
  await there();

  // A link to a folder goes there, and Back returns to this one at its place.
  await said("web").click();
  await expect(path(page)).toHaveText(/noclip\s*\/\s*web/);
  await expect(view(page)).toHaveCount(0);
  await page.goBack();
  await expect(path(page)).toHaveText(/~\s*\/\s*d\s*\/\s*notes/);
  await there();
  // And forward again, to the other folder.
  await page.goForward();
  await expect(path(page)).toHaveText(/noclip\s*\/\s*web/);

  // With Files closed, a file from the conversation is as it was.
  await files(page).getByRole("button", { name: "Close files" }).click();
  await expect(files(page)).toHaveCount(0);
  await said("notes").click();
  await view(page).getByRole("button", { name: "Close file" }).click();
  await expect(view(page)).toHaveCount(0);
  await expect(files(page)).toHaveCount(0);
});
