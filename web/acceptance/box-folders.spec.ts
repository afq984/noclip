import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Folders } from "../shared/mock-folders.ts";
import type { Box } from "../shared/protocol.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// A box's folders and files to browse (tasks/box-files-browse.md): the host's view, which says
// in every place which box it is, and in words when the box can't be read.
const sizes = [
  { name: "phone", width: 390, height: 844 },
  { name: "desk", width: 1106, height: 800 },
];
const long = "a-box-with-a-name-too-long-for-the-head-of-a-phone-by-far";
const host: Folders = {
  folders: ["~", "~/d", "~/d/of-the-host"],
  files: ["~/d/host.md"],
};
const api: Folders = {
  folders: [
    "/data",
    "~",
    "~/d",
    "~/d/shop",
    "~/d/shop/internal",
    "~/d/shop/internal/deep",
  ],
  files: [
    "~/d/api.md",
    "~/d/shop/go.mod",
    ...Array.from(
      { length: 300 },
      (_, n) => `~/d/shop/internal/deep/file-${String(n).padStart(3, "0")}.txt`,
    ),
  ],
  links: { "~/d/out": "/data", "~/d/gone": "~/d/nothing" },
};

const files = (page: Page) => page.getByRole("dialog", { name: "Files" });
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const rows = (page: Page) =>
  page.getByRole("dialog").locator(".folder-rows .folder-name");
const path = (page: Page) => page.getByRole("navigation", { name: "Folder" });
const place = (page: Page) => files(page).locator(".viewer-details small");
const row = (page: Page, name: string) =>
  files(page).locator(".folder-row", {
    has: page.locator(".folder-name", { hasText: name }),
  });
const reread = (page: Page) =>
  files(page).getByRole("button", { name: "Read the folder again" });
const typeButton = (page: Page) =>
  page.getByRole("button", { name: "Type a path" });
/** A sheet refuses a second tap that follows at once in the same place. */
const apart = (page: Page) => page.waitForTimeout(600);

/** The host, two boxes, and an agent in "api" that works where one of the host's does. */
async function setUp(page: Page, offered = true) {
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(
    ({ host, api, offered, long }) => {
      const hub = window.__mockHub!;
      for (const [box, label] of [
        ["b-api", "api"],
        ["b-long", long],
      ] as const)
        hub.addBox({
          box,
          label,
          harnesses: ["claude"],
          phase: "running",
        });
      hub.addAgent({
        m: "box:b-api",
        term: "a-api",
        name: "fix the lease",
        harnessName: "Claude Code",
        kind: "claude",
        box: { box: "b-api", agent: "a-api" },
        conv: { key: "claude/a-api", liveness: "live" },
        driver: { state: "live", run: "j-api" },
        status: "idle",
        since: 0,
        completionSeq: 0,
        queued: 0,
        stale: false,
        cwd: "/home/me/d",
      });
      hub.setFolders(host);
      hub.setBoxFolders("b-api", api);
      hub.setBoxFolders("b-long", api);
      hub.offerBoxFolders(offered);
      hub.online(false);
      hub.online(true);
    },
    { host, api, offered, long },
  );
}
async function conversation(page: Page) {
  await page.locator("[data-agent$='/a-api']").first().click();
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
/** A field that's `undefined` is taken off. */
const patch = (
  page: Page,
  box: string,
  change: { [K in keyof Box]?: Box[K] | undefined },
) =>
  page.evaluate(({ box, change }) => window.__mockHub!.patchBox(box, change), {
    box,
    change: change as Partial<Box>,
  });
const setFile = (page: Page, file: string, text: string) =>
  page.evaluate(
    ({ file, text }) =>
      window.__mockHub!.setFile(
        file,
        { kind: "text", size: text.length, modified: 1, data: btoa(text) },
        "/v1/file?t=one",
        undefined,
        undefined,
        "box:b-api",
      ),
    { file, text },
  );

for (const size of sizes)
  test.describe(size.name, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("⋯ has Files in a box, which says the box, and a file says it first", async ({
      page,
    }) => {
      await setUp(page);
      await conversation(page);
      await setFile(page, "/home/me/d/shop/go.mod", "module shop\n");
      await browse(page);
      await expect(place(page)).toHaveText("Box api");
      await expect(path(page)).toHaveText(/~\s*\/\s*d/);
      // The box's, and not the host's of the same path.
      await expect(rows(page)).toHaveText(["out", "shop", "api.md", "gone"]);
      await expect(
        files(page).getByRole("button", { name: "New folder" }),
      ).toHaveCount(0);
      await expect(row(page, "gone")).toBeDisabled();
      await row(page, "out").click();
      await expect(path(page)).toHaveText(/\/\s*data/);
      await page.goBack();
      await row(page, "shop").click();
      await row(page, "go.mod").click();
      await expect(view(page)).toContainText("module shop");
      await expect(view(page).locator(".viewer-details small")).toHaveText(
        /^Box api · [\s\S]*· ~\/d\/shop$/,
      );
      // The folder's name there opens the box's.
      await view(page).getByRole("button", { name: "Browse ~/d/shop" }).click();
      await expect(view(page)).toHaveCount(0);
      await expect(place(page)).toHaveText("Box api");
      await expect(rows(page)).toHaveText(["internal", "go.mod"]);
    });

    test("a link to a folder in a box's conversation opens the box's", async ({
      page,
    }) => {
      await setUp(page);
      await conversation(page);
      const linked: TranscriptEvent = {
        id: "900:0",
        kind: "text",
        text: "See [the shop](d/shop).",
        boxLinks: [{ target: "d/shop", path: "/home/me/d/shop" }],
        ts: "2026-11-07T12:00:00Z",
      };
      await page.evaluate((event) => {
        window.__mockHub!.setFile(
          "/home/me/d/shop",
          { error: "folder" },
          undefined,
          undefined,
          undefined,
          "box:b-api",
        );
        window.__mockHub!.appendEvents("box:b-api", "claude/a-api", [event]);
      }, linked);
      await page
        .getByTestId("transcript")
        .getByRole("link", { name: "the shop" })
        .click();
      await expect(place(page)).toHaveText("Box api");
      await expect(rows(page)).toHaveText(["internal", "go.mod"]);
    });

    test("a box that stops says so, and Start box brings the folder back where it was", async ({
      page,
    }) => {
      await setUp(page);
      await conversation(page);
      await browse(page);
      await row(page, "shop").click();
      await row(page, "internal").click();
      await row(page, "deep").click();
      await files(page).getByRole("button", { name: "Show more" }).click();
      await expect(rows(page)).toHaveCount(300);
      const stage = files(page).locator(".viewer-stage");
      await stage.evaluate((el) => (el.scrollTop = 3000));
      await patch(page, "b-api", { phase: "stopped" });
      await expect(files(page)).toContainText("Box api is stopped.");
      await expect(rows(page)).toHaveCount(0);
      await expect(place(page)).toHaveText("Box api");
      await expect(path(page)).toContainText("deep");
      await expect(reread(page)).toBeDisabled();
      await expect(typeButton(page)).toBeDisabled();
      await files(page).getByRole("button", { name: "Start box" }).click();
      await expect(rows(page)).toHaveCount(300);
      await expect(path(page)).toContainText("deep");
      expect(await stage.evaluate((el) => el.scrollTop)).toBe(3000);
      await expect(reread(page)).toBeEnabled();
      await expect(typeButton(page)).toBeEnabled();
    });
  });

test("why a box can't be read is said in its words", async ({ page }) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await conversation(page);
  await browse(page);
  await expect(rows(page)).not.toHaveCount(0);
  const start = files(page).getByRole("button", { name: "Start box" });
  const waits = "Box api isn't ready yet. The folder opens when it is.";

  await patch(page, "b-api", { phase: "starting" });
  await expect(files(page)).toContainText(waits);
  await patch(page, "b-api", { phase: "running", router: "recovering" });
  await expect(files(page)).toContainText(waits);
  await expect(start).toHaveCount(0);

  await patch(page, "b-api", { router: "restart" });
  await expect(files(page).locator(".folder-box")).toHaveText(
    /^\s*Box api\.\s+Needs a restart\s*$/,
  );
  await expect(start).toHaveCount(0);
  await expect(reread(page)).toBeDisabled();

  await patch(page, "b-api", {
    router: undefined,
    phase: "stopped",
    reason: "start_failed",
  });
  await expect(files(page)).toContainText("Box api didn't start.");
  await expect(start).toBeVisible();

  await patch(page, "b-api", { phase: "running", reason: undefined });
  await expect(rows(page)).not.toHaveCount(0);

  // A refused start says why above the button.
  await patch(page, "b-api", { phase: "stopped" });
  await page.evaluate(() => window.__mockHub!.failNextBox("setup"));
  await start.click();
  await expect(files(page).locator(".folder-box [role=alert]")).toBeVisible();
});

test("an open box that the hub can't read yet is asked again by itself", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await conversation(page);
  await page.evaluate(() =>
    window.__mockHub!.boxUnlisted("b-api", "recovering"),
  );
  await browse(page);
  await expect(files(page)).toContainText(
    "Box api isn't ready yet. The folder opens when it is.",
  );
  await expect(reread(page)).toBeDisabled();
  // Nor does a lost connection end that.
  await page.evaluate(() => window.__mockHub!.online(false));
  await page.waitForTimeout(3500);
  await page.evaluate(() => {
    window.__mockHub!.boxUnlisted("b-api");
    window.__mockHub!.online(true);
  });
  await expect(rows(page)).not.toHaveCount(0, { timeout: 2000 });
  await expect(reread(page)).toBeEnabled();
});

test("an open box that the hub can't read yet is read once it can be", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await conversation(page);
  await page.evaluate(() =>
    window.__mockHub!.boxUnlisted("b-api", "recovering"),
  );
  await browse(page);
  await expect(files(page)).toContainText("isn't ready yet");
  await page.evaluate(() => window.__mockHub!.boxUnlisted("b-api"));
  await expect(rows(page)).not.toHaveCount(0, { timeout: 6000 });
});

for (const further of ["Show more", "a page that follows"] as const)
  test(`${further} refused as not ready yet: the rows go, and are read again from the first`, async ({
    page,
  }) => {
    await page.setViewportSize(sizes[0]!);
    await setUp(page);
    await page.evaluate(() => window.__mockHub!.folderPage(2));
    const sheet = await another(page);
    await sheet.getByRole("button", { name: "Type a path" }).click();
    await page.getByLabel("Path", { exact: true }).fill("~/d/shop/internal");
    await page.getByLabel("Path", { exact: true }).press("Enter");
    await page.evaluate(
      (api) =>
        window.__mockHub!.setBoxFolders("b-api", {
          folders: [
            ...api.folders,
            ...["a", "b", "c"].map((name) => `~/d/shop/internal/${name}`),
          ],
        }),
      api,
    );
    await apart(page);
    await sheet.getByRole("button", { name: "deep", exact: true }).click();
    await page.getByRole("button", { name: "Type a path" }).click();
    await page.getByLabel("Path", { exact: true }).fill("~/d/shop/internal");
    await page.getByLabel("Path", { exact: true }).press("Enter");
    await expect(rows(page)).toHaveText(["a", "b"]);
    const more = sheet.getByRole("button", { name: "Show more" });
    const use = sheet.locator(".folder-use");
    if (further === "a page that follows") {
      // All four, so that reading them again takes two pages.
      await more.click();
      await expect(rows(page)).toHaveCount(4);
    }
    await page.evaluate(() =>
      window.__mockHub!.boxUnlisted("b-api", "recovering", true),
    );
    if (further === "Show more") await more.click();
    else {
      await page.evaluate(() => window.__mockHub!.online(false));
      await expect(sheet).toContainText("Needs a live connection");
      await page.evaluate(() => window.__mockHub!.online(true));
    }
    await expect(sheet).toContainText(
      "Box api isn't ready yet. The folder opens when it is.",
    );
    await expect(rows(page)).toHaveCount(0);
    await expect(use).toBeDisabled();
    await page.evaluate(() => window.__mockHub!.boxUnlisted("b-api"));
    await expect(rows(page)).toHaveCount(further === "Show more" ? 2 : 4, {
      timeout: 8000,
    });
    await expect(use).toBeEnabled();
  });

/** What a box's listing can be refused with, and what is said of it. */
const refusals = [
  ["missing", "No such folder: ~/d/shop/internal"],
  ["not_folder", "Not a folder: ~/d/shop/internal"],
  ["no_access", "No access to ~/d/shop/internal"],
  ["slow", "This folder took too long to read."],
  ["busy", "noclip is busy with other folders."],
  ["failed", "Box api gave no usable answer"],
  ["recovering", "Box api isn't ready yet."],
  ["restart", "Box api was started before noclip could open its folders."],
] as const;
/** The request that gets the refusal. */
const stages = [
  "the first page",
  "Show more",
  "the first page after reconnecting",
  "a following page after reconnecting",
] as const;

for (const stage of stages)
  for (const [why, words] of refusals)
    test(`${stage} refused (${why}): the folder can't be used`, async ({
      page,
    }) => {
      await page.setViewportSize(sizes[0]!);
      await setUp(page);
      const sheet = await pages(page);
      const more = sheet.getByRole("button", { name: "Show more" });
      const use = sheet.locator(".folder-use");
      if (stage === "a following page after reconnecting") {
        await more.click();
        await expect(rows(page)).toHaveCount(4);
      }
      await expect(use).toBeEnabled();
      const later = stage === "Show more" || stage.startsWith("a following");
      const reconnects = stage.endsWith("after reconnecting");
      if (reconnects) {
        await page.evaluate(() => window.__mockHub!.online(false));
        await expect(use).toBeDisabled();
      }
      await page.evaluate(
        ([why, later]) => {
          const hub = window.__mockHub!;
          if (why === "recovering" || why === "restart")
            return hub.boxUnlisted("b-api", why, later);
          const refusal = {
            why,
            folder: "~/d/shop/internal",
            ...(later ? { later: true as const } : {}),
          };
          hub.refuseBoxFolder("b-api", refusal);
          // A busy hub is asked once more.
          if (why === "busy") hub.refuseBoxFolder("b-api", refusal);
        },
        [why, later] as const,
      );
      if (reconnects) await page.evaluate(() => window.__mockHub!.online(true));
      else if (stage === "Show more") await more.click();
      else {
        await apart(page);
        await typePath(page, "~/d/shop/internal");
      }
      // A box from before lists no folders: the sheet asks for a typed path instead, and the
      // folder that was shown isn't what it offers.
      if (why === "restart") {
        await expect(sheet.getByLabel("Folder", { exact: true })).toBeVisible();
        await expect(use).toHaveText("Use ~");
        return;
      }
      await expect(sheet).toContainText(words, { timeout: 8000 });
      await expect(use).toBeDisabled();
    });

test("while a request is on its way the folder can't be used, and its answer brings it back", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  const sheet = await pages(page);
  const use = sheet.locator(".folder-use");
  await expect(use).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.holdFolders(true));
  await sheet.getByRole("button", { name: "Show more" }).click();
  await expect(use).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.holdFolders(false));
  await expect(rows(page)).toHaveCount(4);
  await expect(use).toBeEnabled();
});

test("after a refused Show more, Show more reads the folder from its first row", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  const sheet = await pages(page);
  const more = sheet.getByRole("button", { name: "Show more" });
  const use = sheet.locator(".folder-use");
  await page.evaluate(() =>
    window.__mockHub!.refuseBoxFolder("b-api", {
      why: "slow",
      folder: "~/d/shop/internal",
      later: true,
    }),
  );
  await more.click();
  await expect(sheet).toContainText("This folder took too long to read.");
  await expect(use).toBeDisabled();
  // Another folder is there by now, before those that were listed.
  await page.evaluate(
    (api) =>
      window.__mockHub!.setBoxFolders("b-api", {
        folders: [
          ...api.folders,
          ...["0", "a", "b", "c"].map((name) => `~/d/shop/internal/${name}`),
        ],
      }),
    api,
  );
  await more.click();
  await expect(rows(page).first()).toHaveText("0");
  await expect(rows(page)).toHaveCount(4);
  await expect(use).toBeEnabled();
});

for (const also of ["refused too", "read"] as const)
  test(`a new folder refused for access: Use is off until the folder around it is ${also}`, async ({
    page,
  }) => {
    await page.setViewportSize(sizes[0]!);
    await setUp(page);
    const sheet = await another(page, "Host");
    const use = sheet.locator(".folder-use");
    await sheet.getByRole("button", { name: "New folder" }).click();
    await sheet.getByLabel("Name", { exact: true }).fill("new");
    await expect(use).toBeEnabled();
    const refusal = { why: "no_access", folder: "~" } as const;
    await page.evaluate((refusal) => {
      const hub = window.__mockHub!;
      hub.refuseFolder(refusal);
      hub.holdFolders(true);
    }, refusal);
    await sheet.getByRole("button", { name: "Create" }).click();
    // The refusal comes, and the read that follows it is held.
    await page.evaluate(
      ([refusal, refused]) => {
        const hub = window.__mockHub!;
        if (refused) hub.refuseFolder(refusal);
        hub.holdFolders(false);
        hub.holdFolders(true);
      },
      [refusal, also === "refused too"] as const,
    );
    await expect(use).toBeDisabled();
    // Not wanting the new folder any more doesn't bring it back.
    await sheet.getByRole("button", { name: "Cancel" }).click();
    await expect(use).toBeDisabled();
    await page.evaluate(() => window.__mockHub!.holdFolders(false));
    if (also === "read") await expect(use).toBeEnabled();
    else {
      await expect(sheet).toContainText("No access to ~");
      await expect(use).toBeDisabled();
    }
  });

test("rows that turn out to be another folder's don't let the first be used", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  const sheet = await pages(page);
  const use = sheet.locator(".folder-use");
  await sheet.getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(4);
  // Read again, in two pages; between them the path comes to lead elsewhere.
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    hub.holdFolders(true);
    hub.online(false);
    hub.online(true);
  });
  await expect(sheet).not.toContainText("Needs a live connection");
  await page.evaluate((api) => {
    const hub = window.__mockHub!;
    hub.setBoxFolders("b-api", {
      ...api,
      links: { "~/d/shop/internal": "~/d/shop" },
    });
    hub.holdFolders(false);
  }, api);
  await expect(sheet).toContainText("This folder changed while it was read.");
  await expect(use).toBeDisabled();
});

/** Another folder of box api on "~/d/shop/internal", which has four folders, two to a page. */
async function pages(page: Page) {
  await page.evaluate(() => window.__mockHub!.folderPage(2));
  const sheet = await another(page);
  await typePath(page, "~/d/shop/internal");
  await page.evaluate(
    (api) =>
      window.__mockHub!.setBoxFolders("b-api", {
        folders: [
          ...api.folders,
          ...["a", "b", "c"].map((name) => `~/d/shop/internal/${name}`),
        ],
      }),
    api,
  );
  await apart(page);
  await typePath(page, "~/d/shop/internal");
  await expect(rows(page)).toHaveText(["a", "b"]);
  return sheet;
}
async function typePath(page: Page, folder: string) {
  await page.getByRole("button", { name: "Type a path" }).click();
  await page.getByLabel("Path", { exact: true }).fill(folder);
  await page.getByLabel("Path", { exact: true }).press("Enter");
}

test("after the connection was gone, a box's folder is read again before it can be used", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  const sheet = await another(page);
  await apart(page);
  await sheet.getByRole("button", { name: "d", exact: true }).click();
  await expect(rows(page)).toHaveText(["gone", "out", "shop"]);
  const use = sheet.getByRole("button", { name: "Use ~/d" });
  await expect(use).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(sheet).toContainText("Needs a live connection");
  // Started again meanwhile, with other folders.
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    hub.setBoxFolders("b-api", { folders: ["~", "~/d", "~/d/other"] });
    hub.holdFolders(true);
    hub.online(true);
  });
  await expect(sheet).not.toContainText("Needs a live connection");
  await expect(rows(page)).toHaveText(["gone", "out", "shop"]);
  await expect(use).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.holdFolders(false));
  await expect(rows(page)).toHaveText(["other"]);
  await expect(use).toBeEnabled();
  // Or without the folder at all.
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(sheet).toContainText("Needs a live connection");
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    hub.setBoxFolders("b-api", { folders: ["~"] });
    hub.online(true);
  });
  await expect(sheet).toContainText("No such folder: ~/d");
  await expect(use).toBeDisabled();
});

test("a mounted folder's length is counted without the /host in front", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  // 259 bytes, 254 of them behind "/host": a start takes it.
  const folder = `/host/${"m".repeat(100)}/${"n".repeat(100)}/${"o".repeat(51)}`;
  await page.evaluate((folder) => {
    const parts = folder.split("/").slice(1);
    window.__mockHub!.setBoxFolders("b-api", {
      folders: [
        "~",
        "/",
        ...parts.map((_, i) => `/${parts.slice(0, i + 1).join("/")}`),
      ],
    });
  }, folder);
  const sheet = await another(page);
  await sheet.getByRole("button", { name: "Type a path" }).click();
  await page.getByLabel("Path", { exact: true }).fill(folder);
  await page.getByLabel("Path", { exact: true }).press("Enter");
  await expect(sheet.locator(".folder-use")).toBeEnabled();
  await expect(sheet).not.toContainText("too long to start an agent in");
});

test("a box from before this says what to do, and a box that gives no answer says that", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await conversation(page);
  await page.evaluate(() => window.__mockHub!.boxUnlisted("b-api", "restart"));
  await browse(page);
  await expect(files(page)).toContainText(
    "Box api was started before noclip could open its folders. Stop it and start it again once its agents are done.",
  );
  await expect(reread(page)).toBeDisabled();
  await expect(typeButton(page)).toBeDisabled();
  // Started again, it has the list.
  await patch(page, "b-api", { phase: "stopped" });
  await expect(files(page)).toContainText("Box api is stopped.");
  await page.evaluate(() => window.__mockHub!.boxUnlisted("b-api"));
  await patch(page, "b-api", { phase: "running" });
  await expect(rows(page)).not.toHaveCount(0);

  for (const [why, words] of [
    ["failed", "noclip can't read this folder: Box api gave no usable answer"],
    ["slow", "This folder took too long to read."],
    ["no_access", "No access to ~/d"],
    ["missing", "No such folder: ~/d"],
  ] as const) {
    await page.evaluate(
      (why) =>
        window.__mockHub!.refuseBoxFolder("b-api", { why, folder: "~/d" }),
      why,
    );
    await reread(page).click();
    await expect(files(page).getByRole("alert")).toContainText(words);
    await expect(files(page)).not.toContainText("hub's log");
    await reread(page).click();
    await expect(rows(page)).not.toHaveCount(0);
  }
});

test("Files is there for a stopped box, and a long name is cut", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await conversation(page);
  await patch(page, "b-api", { phase: "stopped" });
  await browse(page);
  await expect(files(page)).toContainText("Box api is stopped.");
  await patch(page, "b-api", { phase: "running", label: long });
  await expect(rows(page)).not.toHaveCount(0);
  const name = await place(page).evaluate((el) => ({
    cut: el.scrollWidth > el.clientWidth,
    right: el.getBoundingClientRect().right,
  }));
  expect(name.cut).toBe(true);
  expect(name.right).toBeLessThanOrEqual(sizes[0]!.width);
});

test("without the hub's list of boxes' folders, a box's conversation is as before", async ({
  page,
}) => {
  await setUp(page, false);
  await conversation(page);
  await expect(await menu(page)).toHaveCount(0);
});

test("Files of the host says Host", async ({ page }) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await page.locator("[data-agent$='/a-2-idle']").first().click();
  await browse(page);
  await expect(place(page)).toHaveText("Host");
});

async function another(page: Page, box = "api") {
  await page.getByRole("button", { name: "New agent" }).click();
  await page.getByRole("button", { name: "Another folder…" }).click();
  const sheet = page.getByRole("dialog", { name: "Another folder" });
  await apart(page);
  await sheet.getByRole("button", { name: box, exact: true }).click();
  await apart(page);
  return sheet;
}

for (const size of sizes)
  test(`${size.name}: Another folder goes through a box's folders`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await setUp(page);
    await patch(page, "b-api", {
      bindMounts: [{ path: "~/d/shop", at: "/home/me/shop" }],
    });
    const sheet = await another(page);
    // While the choice is there, it says which place this is.
    await expect(sheet.locator(".folder-place")).toHaveCount(0);
    await expect(rows(page)).toHaveText(["shop", "d"]);
    await expect(
      sheet.getByRole("list", { name: "Bind-mounted folders" }),
    ).toBeVisible();
    await expect(sheet.getByRole("button", { name: "New folder" })).toHaveCount(
      0,
    );
    await sheet.getByRole("button", { name: "d", exact: true }).click();
    await expect(sheet.locator(".folder-place")).toHaveText("Box api");
    await expect(rows(page)).toHaveText(["gone", "out", "shop"]);
    await expect(sheet.getByRole("button", { name: "New folder" })).toHaveCount(
      0,
    );
    await apart(page);
    await sheet.getByRole("button", { name: "shop", exact: true }).click();
    await apart(page);
    await sheet.getByRole("button", { name: "Use ~/d/shop" }).click();
    await expect(sheet).toHaveCount(0);
    await expect(
      page.getByTestId("new-agent").getByRole("button", { pressed: true }),
    ).toContainText("api · ~/d/shop");
  });

test("Another folder stays on the box that stops, and says so", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  const sheet = await another(page);
  await expect(rows(page)).toHaveText(["d"]);
  await patch(page, "b-api", { phase: "stopped" });
  await expect(sheet).toContainText("Box api is stopped.");
  await expect(sheet.locator(".folder-place")).toHaveText("Box api");
  await expect(sheet.locator(".folder-use")).toBeDisabled();
  await expect(typeButton(page)).toBeDisabled();
  await sheet.getByRole("button", { name: "Start box" }).click();
  await expect(rows(page)).toHaveText(["d"]);
});

test("Another folder stays on the ticked box when that one stops", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await page.getByRole("button", { name: "New agent" }).click();
  await page
    .getByTestId("new-agent")
    .locator(".place", { hasText: "Box api · /home/me/d" })
    .click();
  await apart(page);
  await page.getByRole("button", { name: "Another folder…" }).click();
  const sheet = page.getByRole("dialog", { name: "Another folder" });
  await expect(rows(page)).toHaveText(["d"]);
  await patch(page, "b-api", { phase: "stopped" });
  await expect(sheet).toContainText("Box api is stopped.");
  await expect(sheet.locator(".folder-place")).toHaveText("Box api");
});

test("Files of a box closes beside a hub that stops listing them", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await conversation(page);
  await browse(page);
  await expect(rows(page)).not.toHaveCount(0);
  await page.evaluate(() => {
    window.__mockHub!.offerBoxFolders(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
  await expect(files(page)).toHaveCount(0);
});

test("a box that can't list its folders keeps the typed path", async ({
  page,
}) => {
  await page.setViewportSize(sizes[0]!);
  await setUp(page);
  await page.evaluate(() => window.__mockHub!.boxUnlisted("b-api", "restart"));
  const sheet = await another(page);
  await expect(sheet.getByLabel("Folder", { exact: true })).toBeVisible();
  await expect(path(page)).toHaveCount(0);
  await sheet.getByLabel("Folder", { exact: true }).fill("src");
  await apart(page);
  await sheet.getByRole("button", { name: "Use ~/src" }).click();
  await expect(sheet).toHaveCount(0);
});
