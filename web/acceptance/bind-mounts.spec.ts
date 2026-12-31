import { expect, test } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";
import type { Box } from "../shared/protocol.ts";

const sizes = [
  { name: "phone", width: 390, height: 844 },
  { name: "desk", width: 1106, height: 800 },
];
/** A sheet refuses a second tap that follows at once in the same place. */
const apart = (page: Page) => page.waitForTimeout(600);

async function open(page: Page, offered = true) {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  if (!offered) return;
  await page.evaluate(() => {
    window.__mockHub!.offerBindMounts(true);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
}
const dialog = (page: Page, name: string) =>
  page.getByRole("dialog", { name, exact: true });
async function newBox(page: Page) {
  await page.getByRole("button", { name: "New box" }).click();
  const sheet = dialog(page, "New box");
  await expect(sheet).toBeVisible();
  await apart(page);
  return sheet;
}
/** From a sheet with "Add folder…" to the picker, at `typed`. */
async function picker(page: Page, sheet: Locator, typed?: string) {
  await sheet.getByRole("button", { name: "Add folder…" }).click();
  const picking = dialog(page, "Add folder");
  await expect(picking).toBeVisible();
  await apart(page);
  if (typed) {
    await picking.getByRole("button", { name: "Type a path" }).click();
    await picking.getByLabel("Path", { exact: true }).fill(typed);
    await picking.getByLabel("Path", { exact: true }).press("Enter");
    await expect(
      picking.getByRole("button", { name: `Add ${typed}`, exact: true }),
    ).toBeEnabled();
    await apart(page);
  }
  return picking;
}
async function add(page: Page, sheet: Locator, folder: string, write = false) {
  const picking = await picker(page, sheet, folder);
  if (write) await picking.getByLabel("Read-write").check();
  await picking
    .getByRole("button", { name: `Add ${folder}`, exact: true })
    .click();
  await expect(picking).toHaveCount(0);
  await apart(page);
}
/** A box "api" that runs, with these folders. */
async function api(page: Page, mounts: NonNullable<Box["bindMounts"]> = []) {
  const sheet = await newBox(page);
  await sheet.getByLabel("Name").fill("api");
  await sheet.getByRole("button", { name: "Create box" }).click();
  await expect(sheet).toHaveCount(0);
  const group = page.getByTestId("box-group").filter({ hasText: "api" });
  await expect(
    group.getByRole("button", { name: "Box api actions" }),
  ).toBeVisible();
  await expect(group.getByText("Starting")).toHaveCount(0);
  const box = (await group.getAttribute("data-box"))!;
  if (mounts.length) await set(page, box, mounts);
  return { group, box };
}
const set = (page: Page, box: string, bindMounts: Box["bindMounts"]) =>
  page.evaluate(
    ([box, bindMounts]) =>
      window.__mockHub!.patchBox(box as string, {
        bindMounts: bindMounts as NonNullable<Box["bindMounts"]>,
      }),
    [box, bindMounts] as const,
  );
async function folders(page: Page, group: Locator) {
  await apart(page);
  await group.getByRole("button", { name: "Box api actions" }).click();
  await apart(page);
  await page.getByRole("button", { name: /^Bind-mounted folders ·/ }).click();
  const sheet = dialog(page, "Bind-mounted folders of box api");
  await expect(sheet).toBeVisible();
  await apart(page);
  return sheet;
}
const mounts = (sheet: Locator) => sheet.locator(".mount");
const warning =
  "Agents in this box can read everything in these folders, keys and hidden files too, and talk to programs on Host through sockets and pipes in them.";
/** What the picker says of the one folder, whatever's chosen. */
const oneReads =
  "Agents in this box can read everything in this folder, keys and hidden files too, and talk to programs on Host through sockets and pipes in it.";
/** New box's short words for its list. */
const brief =
  "Agents in this box can read everything in these folders, keys too.";

for (const [screen, viewport] of [
  ["a small phone on its side", { width: 568, height: 320 }],
  ["a phone with its keyboard open", { width: 390, height: 420 }],
] as const)
  test.describe(screen, () => {
    test.use({ viewport, hasTouch: true, isMobile: true });

    test(`on ${screen}, a folder can be browsed to and the warning read`, async ({
      page,
    }) => {
      await open(page);
      const picking = await picker(page, await newBox(page));
      const list = picking.locator(".folder-scroll");
      const row = picking.locator(".folder-row", { hasText: "blog" });
      const warned = picking.locator(".mount-warning");
      // It opens at its top, however far down New box was.
      await expect(
        picking.getByRole("heading", { name: "Add folder" }),
      ).toBeInViewport({ ratio: 1 });
      /** As a finger or a wheel does: what's merely cut off stays so. */
      const scroll = async (by: number) => {
        const at = (await picking.locator(".folder-foot").boundingBox())!;
        await page.mouse.move(
          at.x + at.width / 2,
          Math.min(at.y + 4, viewport.height - 8),
        );
        await page.mouse.wheel(0, by);
        await page.waitForTimeout(200);
      };
      for (const choice of ["Read-only", "Read-write"]) {
        await scroll(1000);
        await picking.getByLabel(choice).check();
        await scroll(1000);
        // The whole of what's said of this choice, and the button under it.
        await expect(warned).toBeInViewport({ ratio: 1 });
        await expect(
          picking.getByRole("button", { name: /^Add / }),
        ).toBeInViewport({ ratio: 1 });
        await scroll(-1000);
        // The path and two rows at least, however long the words below are.
        expect((await list.boundingBox())!.height).toBeGreaterThanOrEqual(132);
        await expect(row).toBeInViewport({ ratio: 1 });
      }
      await apart(page);
      await row.click();
      await expect(
        picking.getByRole("button", { name: "Add ~/blog", exact: true }),
      ).toBeEnabled();
    });

    test(`on ${screen}, New box keeps its × as it scrolls`, async ({
      page,
    }) => {
      await open(page);
      const sheet = await newBox(page);
      await sheet.evaluate((e) => (e.scrollTop = e.scrollHeight));
      expect(await sheet.evaluate((e) => e.scrollTop)).toBeGreaterThan(40);
      await expect(
        sheet.getByRole("heading", { name: "New box" }),
      ).toBeInViewport({ ratio: 1 });
      // A press at its middle reaches it: nothing lies over it.
      await sheet.getByRole("button", { name: "Close dialog" }).click();
      await expect(sheet).toHaveCount(0);
    });
  });

for (const size of sizes) {
  test.describe(size.name, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("restarting beside an older hub doesn't say that a message resumes", async ({
      page,
    }) => {
      await open(page);
      const { group, box } = await api(page, [{ path: "~/s", state: "next" }]);
      await page.evaluate((box) => {
        const hub = window.__mockHub!;
        hub.offerSendResumes(false);
        hub.online(false);
        hub.online(true);
        hub.upsert(
          [
            {
              m: `box:${box}`,
              term: "busy",
              box: { box, agent: "busy" },
              name: "busy",
              kind: "claude",
              status: "working",
              driver: { state: "live", run: "j-busy" },
            },
          ],
          [],
        );
      }, box);
      const sheet = await folders(page, group);
      await sheet.getByRole("button", { name: "Restart box…" }).click();
      const step = dialog(page, "Restart box api?");
      await expect(step).toContainText("Agents stop too.");
      await expect(step).not.toContainText("resumes");
    });

    test("New agent offers a box's mounted folders as places to start", async ({
      page,
    }) => {
      await open(page);
      await api(page, [
        {
          path: "~/projects/greeter",
          at: "/host/home/me/projects/greeter",
          write: true,
        },
        { path: "~/notes", at: "/host/home/me/notes" },
        { path: "~/later", at: "/host/home/me/later", state: "next" },
      ]);
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .first()
        .click();
      const screen = page.getByTestId("new-agent");
      const greeter = screen.getByRole("button", {
        name: "greeter Box api · mounted from ~/projects/greeter",
      });
      await expect(greeter).toBeVisible();
      await expect(screen).not.toContainText("mounted from ~/later");
      await expect(screen).toContainText("Choose where it should run.");
      await expect(screen.locator(".place-where")).toContainText([
        "Box api · mounted from ~/projects/greeter",
        "Box api · mounted from ~/notes",
        "Box api · ~/work",
      ]);
      await screen.getByRole("button", { name: "Another folder…" }).click();
      const sheet = dialog(page, "Another folder");
      await apart(page);
      await sheet.getByRole("button", { name: "api", exact: true }).click();
      const list = sheet.getByRole("list", { name: "Bind-mounted folders" });
      await expect(list.getByRole("button")).toHaveText([
        /greeter\s*~\/projects\/greeter/,
        /notes\s*~\/notes/,
      ]);
      await list.getByRole("button", { name: /greeter/ }).click();
      await expect(sheet).toHaveCount(0);
      await expect(greeter).toHaveAttribute("aria-pressed", "true");
      await screen.getByRole("textbox").fill("Say hello");
      await screen.getByRole("button", { name: "Start" }).click();
      await expect(page.getByTestId("conversation")).toContainText(
        "/host/home/me/projects/greeter",
      );
    });

    test("a long folder in an agent's header loses its start, not its name", async ({
      page,
    }) => {
      await open(page);
      const cwd = `/host/home/me/${"projects/".repeat(12)}greeter`;
      await api(page, [{ path: "~/projects/greeter", at: cwd }]);
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .first()
        .click();
      const screen = page.getByTestId("new-agent");
      await screen.getByRole("button", { name: /greeter Box api/ }).click();
      await screen.getByRole("textbox").fill("Say hello");
      await screen.getByRole("button", { name: "Start" }).click();
      const folder = page.locator(".conv-header .where-folder");
      await expect(folder).toContainText("greeter");
      expect(
        await folder.evaluate((el) => {
          const box = el.getBoundingClientRect();
          const all = el.querySelector("bdi")!.getBoundingClientRect();
          return [all.left < box.left, all.right <= box.right + 1];
        }),
      ).toEqual([true, true]);
      if (size.name === "phone") {
        await expect(folder).toBeInViewport();
        await page.setViewportSize({ width: 360, height: 844 });
        await expect(folder).not.toBeInViewport();
        await expect(page.locator(".where-program")).toHaveText(
          "· Claude Code",
        );
      }
    });

    test("a folder that no agent became ready in isn't remembered", async ({
      page,
    }) => {
      await open(page);
      await api(page);
      const start = async (folder: string) => {
        await page
          .getByRole("button", { name: "New agent", exact: true })
          .first()
          .click();
        const screen = page.getByTestId("new-agent");
        await screen.getByRole("button", { name: "Another folder…" }).click();
        const sheet = dialog(page, "Another folder");
        await apart(page);
        await sheet.getByRole("button", { name: "api", exact: true }).click();
        await sheet.getByLabel("Folder", { exact: true }).fill(folder);
        await sheet.getByRole("button", { name: `Use ~/${folder}` }).click();
        await screen.getByRole("textbox").fill("Say hello");
        await screen.getByRole("button", { name: "Start" }).click();
        await expect(screen).toHaveCount(0);
      };
      await page.evaluate(() => window.__mockHub!.failNextBox("init_failed"));
      await start("typo");
      await expect(page.getByTestId("start-failed")).toBeVisible();
      if (size.name === "phone") await page.getByTestId("back-agents").click();
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .first()
        .click();
      const screen = page.getByTestId("new-agent");
      await expect(
        screen.getByRole("button", { name: /~\/work/ }),
      ).toBeVisible();
      await expect(screen.getByRole("button", { name: /typo/ })).toHaveCount(0);
      await expect(
        screen.locator('.place[aria-pressed="true"]'),
      ).not.toContainText("typo");
    });

    test("New box takes folders and mounts them with Create box", async ({
      page,
    }) => {
      await open(page);
      const sheet = await newBox(page);
      await sheet.getByLabel("Name").fill("api");
      await expect(sheet).toContainText("Bind-mounted folders");
      await expect(sheet.locator(".mount-warning")).toHaveCount(0);
      const picking = await picker(page, sheet);
      await expect(picking.getByLabel("Read-only")).toBeChecked();
      const full = picking.locator(".mount-warning");
      await expect(full).toHaveText(
        `${oneReads} They can't change files there.`,
      );
      await picking.getByLabel("Read-write").check();
      await expect(full).toHaveText(
        `${oneReads} They can change and delete files, also programs, scripts and git hooks that you run on Host later.`,
      );
      // Back with nothing picked: nothing is lost, and the next picker is read-only again.
      await page.keyboard.press("Escape");
      await expect(sheet.getByLabel("Name")).toHaveValue("api");
      await expect(mounts(sheet)).toHaveCount(0);
      await expect(
        sheet.getByRole("button", { name: "Add folder…" }),
      ).toBeFocused();
      await apart(page);
      await add(page, sheet, "~/d/noclip");
      await expect(mounts(sheet)).toContainText(["~/d/noclip"]);
      // Short here, below the rows: the picker has said the whole of it.
      const short = sheet.locator(".mount-warning");
      await expect(short).toHaveText(brief);
      const under = (await short.boundingBox())!.y;
      expect(under).toBeGreaterThan((await mounts(sheet).boundingBox())!.y);
      expect(under).toBeLessThan(
        (await sheet
          .getByRole("button", { name: "Add folder…" })
          .boundingBox())!.y,
      );
      // It opens beside the last one added.
      const again = await picker(page, sheet);
      await expect(
        again.getByRole("navigation", { name: "Folder" }),
      ).toHaveText(/^\s*~\s*\/d\s*$/);
      await expect(again.getByLabel("Read-only")).toBeChecked();
      await again.getByRole("button", { name: "Close dialog" }).click();
      await apart(page);
      await add(page, sheet, "~/.ssh", true);
      await expect(mounts(sheet).nth(1)).toContainText("Has login keys");
      await expect(short).toHaveText(
        "Agents in this box can read everything in these folders, keys too, and change or delete files in the read-write ones, also scripts that you run on Host later.",
      );
      await sheet.getByLabel("Access to ~/.ssh").selectOption("Read-only");
      await expect(short).toHaveText(brief);
      // However low the window, Create box is in sight, and the login's words stand above the
      // folders.
      const create = sheet.getByRole("button", { name: "Create box" });
      await page.setViewportSize({ width: size.width, height: 480 });
      await expect(create).toBeInViewport({ ratio: 1 });
      const login = sheet.getByText("login is copied in");
      expect((await login.boundingBox())!.y).toBeLessThan(
        (await sheet.getByText("Bind-mounted folders").boundingBox())!.y,
      );
      await page.setViewportSize(size);
      await sheet.getByRole("button", { name: "Remove ~/.ssh" }).click();
      await expect(mounts(sheet)).toHaveCount(1);
      await apart(page);
      await sheet.getByRole("button", { name: "Create box" }).click();
      await expect(sheet).toHaveCount(0);
      const group = page.getByTestId("box-group").filter({ hasText: "api" });
      await expect(group.getByText("Starting")).toHaveCount(0);
      const listed = await folders(page, group);
      await expect(mounts(listed)).toHaveCount(1);
      await expect(listed.getByLabel("Access to ~/d/noclip")).toHaveValue("ro");
      await expect(listed).toContainText("In the box they're under /host.");
      await expect(listed).not.toContainText("Restart required");
    });

    test("a folder that can't be mounted makes no box, and says so on its row", async ({
      page,
    }) => {
      await open(page);
      const sheet = await newBox(page);
      await sheet.getByLabel("Name").fill("api");
      await add(page, sheet, "~/d/noclip");
      await add(page, sheet, "~/s");
      await page.evaluate(() =>
        window.__mockHub!.refuseMount({ why: "missing", folder: "~/s" }),
      );
      await sheet.getByRole("button", { name: "Create box" }).click();
      await expect(mounts(sheet).nth(1).getByRole("alert")).toHaveText(
        "No such folder: ~/s",
      );
      await expect(sheet.getByLabel("Name")).toHaveValue("api");
      await expect(page.getByTestId("box-group")).toHaveCount(1);
      await apart(page);
      await sheet.getByRole("button", { name: "Remove ~/s" }).click();
      await expect(sheet.getByRole("alert")).toHaveCount(0);
      await apart(page);
      await sheet.getByRole("button", { name: "Create box" }).click();
      await expect(sheet).toHaveCount(0);
      await expect(page.getByTestId("box-group")).toHaveCount(2);
    });

    test("the picker says why a folder isn't taken, and stays open", async ({
      page,
    }) => {
      await open(page);
      const { group } = await api(page);
      const sheet = await folders(page, group);
      const picking = await picker(page, sheet, "~/s");
      for (const [why, what, words] of [
        ["holds", "noclip", "Can't mount ~/s: noclip's own files are in it."],
        ["holds", "box", "Can't mount ~/s: another box's files are in it."],
        [
          "holds",
          "system",
          "Can't mount ~/s: this computer's running programs are in it.",
        ],
        [
          "holds",
          "keys",
          "Can't mount ~/s: the program that holds your keys listens there.",
        ],
        [
          "too_many",
          undefined,
          "A box can have 32 bind-mounted folders at most.",
        ],
        ["too_long", undefined, "This path is too long."],
        [
          "failed",
          undefined,
          "Couldn't add this folder. The hub's log says why.",
        ],
      ] as const) {
        await page.evaluate(
          ([why, what]) =>
            window.__mockHub!.refuseMount({
              why: why as "holds",
              ...(what ? { what } : {}),
            }),
          [why, what] as const,
        );
        await apart(page);
        await picking
          .getByRole("button", { name: "Add ~/s", exact: true })
          .click();
        await expect(picking.getByRole("alert")).toHaveText(words);
      }
      await apart(page);
      await picking
        .getByRole("button", { name: "Add ~/s", exact: true })
        .click();
      await expect(picking).toHaveCount(0);
      await expect(mounts(sheet)).toContainText(["~/s"]);
    });

    test("a Used before row goes to its folder, and Add adds it", async ({
      page,
    }) => {
      await open(page);
      // An agent that Host has run.
      await page.evaluate(() =>
        window.__mockHub!.upsert(
          [
            {
              m: "box:host",
              term: "a-9000",
              name: "notes",
              kind: "claude",
              agent: "claude",
              box: { box: "host", agent: "a-9000" },
              status: "idle",
              since: 0,
              cwd: "~/d/notes",
            },
          ],
          [],
        ),
      );
      const fresh = await newBox(page);
      const picking = await picker(page, fresh);
      const row = picking
        .getByRole("list", { name: "Used before" })
        .getByRole("button", { name: /notes/ });
      await row.click();
      await expect(
        picking.getByRole("navigation", { name: "Folder" }),
      ).toHaveText(/d\s*\/\s*notes/);
      await expect(mounts(fresh)).toHaveCount(0);
      await picking
        .getByRole("button", { name: "Add ~/d/notes", exact: true })
        .click();
      await expect(mounts(fresh)).toHaveCount(1);
    });

    test("an Add that waits takes no other choice, and is refused by its own folder", async ({
      page,
    }) => {
      await open(page);
      // An agent that Host has run.
      await page.evaluate(() =>
        window.__mockHub!.upsert(
          [
            {
              m: "box:host",
              term: "a-9000",
              name: "notes",
              kind: "claude",
              agent: "claude",
              box: { box: "host", agent: "a-9000" },
              status: "idle",
              since: 0,
              cwd: "~/d/notes",
            },
          ],
          [],
        ),
      );
      const fresh = await newBox(page);
      await add(page, fresh, "~/d/noclip");
      // It opens on ~/d, which holds the folder just added: the Add of it will be refused.
      const picking = await picker(page, fresh);
      const row = picking
        .getByRole("list", { name: "Used before" })
        .getByRole("button", { name: /notes/ });
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
      await picking
        .getByRole("button", { name: "Add ~/d", exact: true })
        .click();
      await expect(row).toBeDisabled();
      // The list itself goes on, as it did: the words that come late are of ~/d alone.
      await picking
        .getByRole("navigation", { name: "Folder" })
        .getByRole("button", { name: "~" })
        .click();
      await expect(
        picking.getByRole("button", { name: "Add ~", exact: true }),
      ).toBeDisabled();
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
      await expect(
        picking.getByRole("button", { name: "Add ~", exact: true }),
      ).toBeEnabled();
      await expect(picking.getByRole("alert")).toHaveCount(0);
      await picking.getByRole("button", { name: "Close dialog" }).click();
      await expect(mounts(fresh)).toHaveCount(1);
    });

    test("a remembered folder whose mount is out isn't said to be mounted", async ({
      page,
    }) => {
      await open(page);
      const mount = { path: "~/proj", at: "/host/home/me/proj" };
      const { box } = await api(page, [mount]);
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .first()
        .click();
      const screen = page.getByTestId("new-agent");
      await screen.getByRole("button", { name: /proj Box api/ }).click();
      await screen.getByRole("textbox").fill("Say hello");
      await screen.getByRole("button", { name: "Start" }).click();
      await expect(screen).toHaveCount(0);
      if (size.name === "phone") await page.getByTestId("back-agents").click();
      await set(page, box, [{ ...mount, state: "out", why: "gone" }]);
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .first()
        .click();
      const row = screen.locator(".place", { hasText: "/host/home/me/proj" });
      await expect(row).toContainText(
        "Box api · not mounted · /host/home/me/proj",
      );
      await expect(screen).not.toContainText("mounted from ~/proj");
    });

    test("one folder in another isn't taken", async ({ page }) => {
      await open(page);
      const fresh = await newBox(page);
      await add(page, fresh, "~/d/noclip");
      for (const folder of ["~/d", "~/d/noclip/web"]) {
        const picking = await picker(page, fresh, folder);
        await picking
          .getByRole("button", { name: `Add ${folder}`, exact: true })
          .click();
        await expect(picking.getByRole("alert")).toHaveText(
          `Can't mount ${folder}: it and ~/d/noclip can't both be bind-mounted.`,
        );
        await picking.getByRole("button", { name: "Close dialog" }).click();
        await apart(page);
        await expect(mounts(fresh)).toHaveCount(1);
      }
      await fresh.getByRole("button", { name: "Close dialog" }).click();
      await apart(page);
      const { group } = await api(page);
      const sheet = await folders(page, group);
      const picking = await picker(page, sheet, "~/d");
      await picking
        .getByRole("button", { name: "Add ~/d", exact: true })
        .click();
      await expect(picking.getByRole("alert")).toHaveText(
        "Can't mount ~/d: it and ~/d/noclip can't both be bind-mounted.",
      );
    });

    test("a running box's folders say what waits for a restart", async ({
      page,
    }) => {
      await open(page);
      const { group } = await api(page, [{ path: "~/d/noclip" }]);
      await expect(
        group.getByRole("button", { name: "Box api actions" }),
      ).toBeVisible();
      const sheet = await folders(page, group);
      const row = mounts(sheet).first();
      await expect(sheet).not.toContainText("Restart required");
      await expect(sheet).toContainText("They can't change files there.");
      // Changed: it shows at once, and waits for the next start.
      await sheet.getByLabel("Access to ~/d/noclip").selectOption("Read-write");
      await expect(row).toContainText("Read-write from the next start");
      await expect(sheet.locator(".mounts-foot > p")).toHaveText(
        "Restart required.",
      );
      // Back to read-only, the running box may still write: nothing says otherwise.
      const warned = sheet.locator(".mount-warning");
      await apart(page);
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
      await sheet.getByLabel("Access to ~/d/noclip").selectOption("Read-only");
      await expect(warned).toHaveText(/pipes in them\.\s*$/);
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
      await expect(row).toContainText("Read-only from the next start");
      await expect(warned).toHaveText(/pipes in them\.\s*$/);
      await apart(page);
      await sheet.getByLabel("Access to ~/d/noclip").selectOption("Read-write");
      await expect(sheet).toContainText("In read-write ones");
      // Refused: the row goes back and has the words.
      await page.evaluate(() =>
        window.__mockHub!.refuseMount({ why: "no_access" }),
      );
      await apart(page);
      await sheet.getByLabel("Access to ~/d/noclip").selectOption("Read-only");
      await expect(row.getByRole("alert")).toHaveText(
        "No access to ~/d/noclip",
      );
      await expect(sheet.getByLabel("Access to ~/d/noclip")).toHaveValue("rw");
      await page.evaluate(() =>
        window.__mockHub!.refuseMount({ why: "failed" as "holds" }),
      );
      await apart(page);
      await sheet.getByLabel("Access to ~/d/noclip").selectOption("Read-only");
      await expect(row.getByRole("alert")).toHaveText(
        "Couldn't change this folder. The hub's log says why.",
      );
      // Removed: it stays until the box stops, and can be kept.
      await apart(page);
      await sheet.getByRole("button", { name: "Remove ~/d/noclip" }).click();
      await expect(row).toContainText("Mounted until the box stops");
      await expect(row.getByRole("combobox")).toHaveCount(0);
      await apart(page);
      await sheet.getByRole("button", { name: "Keep ~/d/noclip" }).click();
      await expect(sheet.getByLabel("Access to ~/d/noclip")).toHaveValue("rw");
      // One that was never mounted just goes.
      await apart(page);
      await add(page, sheet, "~/s");
      await expect(mounts(sheet).nth(1)).toContainText(
        "Read-only from the next start",
      );
      await sheet.getByRole("button", { name: "Remove ~/s" }).click();
      await expect(mounts(sheet)).toHaveCount(1);
      await apart(page);
      await add(page, sheet, "~/s");
      // Restart: a step in this sheet, which Cancel leaves with nothing done.
      await sheet.getByRole("button", { name: "Restart box…" }).click();
      const step = dialog(page, "Restart box api?");
      await expect(step).toContainText("No agents running. Files stay.");
      await expect(step).not.toContainText("Agents stop too.");
      await expect(step.getByRole("button", { name: "Cancel" })).toBeFocused();
      await apart(page);
      await step.getByRole("button", { name: "Cancel" }).click();
      await expect(step).toHaveCount(0);
      await expect(group).not.toContainText("Stopp");
      const again = await folders(page, group);
      await again.getByRole("button", { name: "Restart box…" }).click();
      await apart(page);
      // The Stop is under way until the hub confirms it, and the Start follows.
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
      await step
        .getByRole("button", { name: "Restart box", exact: true })
        .click();
      await expect(step).toHaveCount(0);
      await expect(group).toContainText("Stopping…");
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
      await expect(group).not.toContainText(/Stopp|Starting/);
      // Started again: the box has what's listed, and nothing waits.
      const after = await folders(page, group);
      await expect(mounts(after)).toHaveCount(2);
      await expect(after).not.toContainText("Restart required");
      await expect(mounts(after)).not.toContainText(["next start"]);
    });

    test("a Stop that's refused or unanswered starts nothing", async ({
      page,
    }) => {
      await open(page);
      const { group } = await api(page, [{ path: "~/s", state: "next" }]);
      for (const failure of ["setup", "stop_unconfirmed"] as const) {
        const sheet = await folders(page, group);
        await sheet.getByRole("button", { name: "Restart box…" }).click();
        await apart(page);
        await page.evaluate(
          (failure) => window.__mockHub!.failNextBox(failure),
          failure,
        );
        await dialog(page, "Restart box api?")
          .getByRole("button", { name: "Restart box", exact: true })
          .click();
        await expect(group).toContainText(
          failure === "setup" ? "Couldn't stop" : "Not confirmed",
        );
        await expect(group).not.toContainText("Starting");
      }
      // The box says why it waits: a Start might not follow, so the Stop is offered alone.
      const sheet = await folders(page, group);
      await expect(sheet.locator(".mounts-foot > p")).toHaveText(
        "Restart required: stop the box and start it again.",
      );
      await expect(
        sheet.getByRole("button", { name: "Restart box…" }),
      ).toHaveCount(0);
      await sheet.getByRole("button", { name: "Stop box…" }).click();
      const actions = dialog(page, "Box api");
      await expect(
        actions.getByRole("button", { name: "Stop box", exact: true }),
      ).toBeFocused();
      await expect(
        actions.getByRole("button", { name: "Bind-mounted folders · 1" }),
      ).toBeVisible();
    });

    test("a folder removed while the box runs still counts", async ({
      page,
    }) => {
      await open(page);
      const { group } = await api(page, [
        { path: "~/d/noclip", state: "removed" },
      ]);
      await apart(page);
      await group.getByRole("button", { name: "Box api actions" }).click();
      await expect(
        page.getByRole("button", { name: "Bind-mounted folders · 1" }),
      ).toBeVisible();
    });

    test("after a lost answer the box's list says what came of it", async ({
      page,
    }) => {
      await open(page);
      const { group, box } = await api(page, [{ path: "~/d/noclip" }]);
      const sheet = await folders(page, group);
      const access = sheet.getByLabel("Access to ~/d/noclip");
      const hold = (on: boolean) =>
        page.evaluate((on) => window.__mockHub!.holdBoxRequests(on), on);
      const drop = () =>
        page.evaluate(() => {
          window.__mockHub!.online(false);
          window.__mockHub!.online(true);
        });
      await hold(true);
      await access.selectOption("Read-write");
      await expect(access).toHaveValue("rw");
      // The hub's row changes first: it wins over the choice that's still asked.
      await set(page, box, [{ path: "~/d/noclip", state: "next" }]);
      await expect(access).toHaveValue("ro");
      await set(page, box, [{ path: "~/d/noclip" }]);
      // The connection drops: no words of a failure, and the list as the hub has it.
      await drop();
      await expect(access).toHaveValue("ro");
      await expect(access).toBeEnabled();
      await expect(sheet.getByRole("alert")).toHaveCount(0);
      // It had gone through after all, and the list comes to say so.
      await hold(false);
      await expect(access).toHaveValue("rw");
      await expect(sheet.getByRole("alert")).toHaveCount(0);
      // An add likewise: back at the list, with no words.
      const picking = await picker(page, sheet, "~/s");
      await hold(true);
      await picking
        .getByRole("button", { name: "Add ~/s", exact: true })
        .click();
      await drop();
      await expect(picking).toHaveCount(0);
      await expect(mounts(sheet)).toHaveCount(1);
      await expect(sheet.getByRole("alert")).toHaveCount(0);
      await hold(false);
      await expect(mounts(sheet)).toHaveCount(2);
    });

    test("a saved Create isn't sent to a hub that can't mount its folders", async ({
      page,
    }) => {
      await open(page);
      const sheet = await newBox(page);
      await sheet.getByLabel("Name").fill("api");
      await add(page, sheet, "~/d/noclip");
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
      await sheet.getByRole("button", { name: "Create box" }).click();
      await expect(sheet).toContainText("Creating…");
      await page.evaluate(() => {
        window.__mockHub!.offerBindMounts(false);
        window.__mockHub!.online(false);
        window.__mockHub!.online(true);
      });
      await expect(sheet.getByRole("alert")).toHaveText(
        "This hub can't bind-mount folders. If the box isn't in the list, Create box makes it without them.",
      );
      await expect(sheet.getByLabel("Name")).toHaveValue("api");
      await expect(sheet).not.toContainText("Creating…");
      // Back at a hub that mounts folders, the words still hold: none is listed, none is sent.
      await page.evaluate(() => {
        // What was held for the hub before is gone with it.
        window.__mockHub!.holdBoxRequests(true);
        window.__mockHub!.holdBoxRequests(false);
        window.__mockHub!.offerBindMounts(true);
        window.__mockHub!.online(false);
        window.__mockHub!.online(true);
      });
      await expect(
        sheet.getByRole("button", { name: "Add folder…" }),
      ).toBeEnabled();
      await expect(mounts(sheet)).toHaveCount(0);
      await apart(page);
      await sheet.getByRole("button", { name: "Create box" }).click();
      await expect(sheet).toHaveCount(0);
      const group = page.getByTestId("box-group").filter({ hasText: "api" });
      await apart(page);
      await group.getByRole("button", { name: "Box api actions" }).click();
      await expect(
        page.getByRole("button", { name: "Bind-mounted folders · None" }),
      ).toBeVisible();
    });

    test("the browser's Back drops the folder that New box was looking at", async ({
      page,
    }) => {
      // At a desk the list, with New box, stands beside the page that Back leaves.
      test.skip(size.name !== "desk");
      await open(page);
      await page.getByRole("button", { name: "Settings" }).click();
      const sheet = await newBox(page);
      const picking = await picker(page, sheet, "~/s");
      await picking.getByLabel("Read-write").check();
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
      await picking
        .getByRole("button", { name: "Add ~/s", exact: true })
        .click();
      await page.goBack();
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
      await apart(page);
      const again = await newBox(page);
      await expect(
        again.getByRole("button", { name: "Add folder…" }),
      ).toBeVisible();
      await expect(mounts(again)).toHaveCount(0);
    });

    test("a folder left out at the last start is said under the box", async ({
      page,
    }) => {
      await open(page);
      const { group, box } = await api(page);
      await set(page, box, [{ path: "~/d/noclip", state: "out", why: "gone" }]);
      await group
        .getByRole("button", { name: "Can't mount ~/d/noclip" })
        .click();
      const sheet = dialog(page, "Bind-mounted folders of box api");
      await expect(mounts(sheet)).toContainText([
        "Can't be mounted: no such folder now. The next start tries again.",
      ]);
      await expect(sheet).not.toContainText("Restart required");
      await page.keyboard.press("Escape");
      await expect(sheet).toHaveCount(0);
      await set(page, box, [
        { path: "~/d/noclip", state: "out", why: "link" },
        { path: "~/s", state: "out", why: "protected" },
        { path: "~/src", state: "unknown", keys: ["~/src/x/.ssh"] },
        { path: "~/.claude", keys: ["~/.claude"] },
      ]);
      await apart(page);
      await group
        .getByRole("button", { name: "Can't mount 2 folders" })
        .click();
      await expect(mounts(sheet)).toContainText([
        "it leads somewhere else now. Remove it and add it again.",
        "it holds files that a box can't have. The next start tries again.",
        "noclip can't tell whether it's mounted",
        "Has login keys and conversations",
      ]);
      await expect(mounts(sheet).nth(0)).not.toContainText("The next start");
      await expect(mounts(sheet).nth(2)).toContainText(
        "Has login keys: ~/src/x/.ssh",
      );
      await expect(sheet).toContainText("Restart required");
      await expect(
        page.getByTestId("needs-you").getByText(/mount/i),
      ).toHaveCount(0);
    });

    test("New agent says what's mounted in the box", async ({ page }) => {
      await open(page);
      const { box } = await api(page, [{ path: "~/d/noclip" }]);
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .click();
      const screen = page.getByTestId("new-agent");
      await expect(
        screen.getByRole("button", { name: /Box api/ }),
      ).toHaveAttribute("aria-pressed", "true");
      const note = screen.locator(".box-note");
      await expect(note).toContainText(
        "Bind-mounted folders: ~/d/noclip, read-only.",
      );
      for (const [second, said] of [
        [{ path: "~/s" }, "2 bind-mounted folders, read-only."],
        [{ path: "~/s", write: true }, "2 bind-mounted folders, 1 read-write."],
      ] as const) {
        await set(page, box, [{ path: "~/d/noclip" }, second]);
        await expect(note).toContainText(said);
      }
      await set(page, box, [
        { path: "~/d/noclip", write: true },
        { path: "~/s", write: true },
        { path: "~/src", state: "out", why: "gone" },
      ]);
      await expect(note).toContainText("2 bind-mounted folders, read-write.");
      // While a row waits for a restart, the list isn't what the box has.
      for (const state of ["next", "removed", "unknown"] as const) {
        await set(page, box, [{ path: "~/d/noclip" }]);
        await expect(note).toContainText("~/d/noclip, read-only.");
        await set(page, box, [{ path: "~/d/noclip" }, { path: "~/s", state }]);
        await expect(note).toContainText(
          "Bind-mounted folders: restart required.",
        );
        await expect(note).not.toContainText("read-only");
      }
      await set(page, box, []);
      await expect(note).not.toContainText("ind-mounted");
    });

    test("a hub without bind mounts shows nothing of them", async ({
      page,
    }) => {
      await open(page, false);
      const sheet = await newBox(page);
      await expect(sheet).not.toContainText("Bind-mounted");
      await sheet.getByLabel("Name").fill("api");
      await sheet.getByRole("button", { name: "Create box" }).click();
      await expect(sheet).toHaveCount(0);
      const group = page.getByTestId("box-group").filter({ hasText: "api" });
      await expect(group.getByText("Starting")).toHaveCount(0);
      await apart(page);
      await group.getByRole("button", { name: "Box api actions" }).click();
      await expect(dialog(page, "Box api")).toBeVisible();
      await expect(page.getByRole("dialog")).not.toContainText("Bind-mounted");
    });

    test("the choice of access stays where it is as its words come", async ({
      page,
    }) => {
      await open(page);
      const picking = await picker(page, await newBox(page));
      const write = picking.getByLabel("Read-write");
      const before = (await write.boundingBox())!;
      await write.check();
      await expect(picking).toContainText("They can change and delete files");
      expect((await write.boundingBox())!).toEqual(before);
    });

    test("with many folders, Restart box… is in sight at once", async ({
      page,
    }) => {
      await open(page);
      const { group } = await api(
        page,
        "abcdefghijklmnop".split("").map((name) => ({
          path: `~/${name}`,
          state: "next" as const,
        })),
      );
      const sheet = await folders(page, group);
      await expect(
        sheet.getByRole("button", { name: "Restart box…" }),
      ).toBeInViewport({ ratio: 1 });
      // The keyboard goes to no row that's behind it.
      const foot = sheet.locator(".mounts-foot");
      await sheet.getByLabel("Access to ~/a").focus();
      for (let n = 0; n < 31; n++) {
        const at = (await page.locator(":focus").boundingBox())!;
        expect(at.y + at.height).toBeLessThanOrEqual(
          (await foot.boundingBox())!.y,
        );
        await page.keyboard.press("Tab");
      }
      // And covers none of what's under the rows, once that is scrolled to.
      await sheet.evaluate((el) => el.scrollTo(0, el.scrollHeight));
      const last = (await sheet.getByText("under /host.").boundingBox())!;
      expect(last.y + last.height).toBeLessThan((await foot.boundingBox())!.y);
    });
  });
}
