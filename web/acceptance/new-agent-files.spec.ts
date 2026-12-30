import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// Files with a new agent's first message (host-files-ux.md, 'On "New agent"').
const url = "/new?mock=1&scenario=box-host-mixed";

const screen = (page: Page) => page.getByTestId("new-agent");
const field = (page: Page) =>
  screen(page).getByRole("textbox", { name: "Message" });
const start = (page: Page) =>
  screen(page).getByRole("button", { name: "Start", exact: true });
const why = (page: Page) => screen(page).getByTestId("start-why");
const chips = (page: Page) => screen(page).getByTestId("file-chip");
const paperclip = (page: Page) => screen(page).getByTestId("attach");
const input = (page: Page) =>
  screen(page).locator('[data-testid="attach"] + input[type=file]');
const place = (page: Page, name: string) =>
  screen(page).locator(".place", { hasText: name }).first();
const said = (page: Page) =>
  page.getByTestId("transcript").locator("hub-event .msg-user");

const notes = (name = "notes.md") => ({
  name,
  mimeType: "text/markdown",
  buffer: Buffer.from("# Notes\n"),
});

async function open(page: Page) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await place(page, "Host ·").click();
}
async function attach(page: Page, name = "notes.md") {
  await input(page).setInputFiles(notes(name));
  await expect(chips(page).filter({ hasText: name })).toContainText("8 B");
}
/** A paste into the message, or a drop on the page, as the browser would send it. */
const give = (page: Page, how: "paste" | "drop", name: string) =>
  page.evaluate(
    ({ how, name }) => {
      const data = new DataTransfer();
      data.items.add(new File(["# Notes\n"], name, { type: "text/markdown" }));
      const on = document.querySelector(".new-agent textarea")!;
      const init = { bubbles: true, cancelable: true, composed: true };
      on.dispatchEvent(
        how === "paste"
          ? new ClipboardEvent("paste", { ...init, clipboardData: data })
          : new DragEvent("drop", { ...init, dataTransfer: data }),
      );
    },
    { how, name },
  );

test("a first message takes files, and they are on it in the conversation", async ({
  page,
}) => {
  await open(page);
  await attach(page);
  await give(page, "paste", "pasted.md");
  await give(page, "drop", "dropped.md");
  await expect(chips(page)).toHaveCount(3);
  // The words give the agent its name.
  await expect(why(page)).toHaveText(
    "Add a few words: they give the agent its name.",
  );
  await expect(start(page)).toBeDisabled();
  await field(page).fill("Read these.");
  await expect(why(page)).toHaveText("");
  await start(page).click();
  const message = said(page).filter({ hasText: "Read these." });
  for (const name of ["notes.md", "pasted.md", "dropped.md"])
    await expect(message).toContainText(name);
  // Nothing of them is left for the next new agent.
  await page.goto(url);
  await expect(screen(page)).toBeVisible();
  await expect(field(page)).toHaveValue("");
  await expect(chips(page)).toHaveCount(0);
});

test("switching to a box keeps the chips for its first message", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-running");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.patchBox("b-scenario", { label: "web" });
    window.__mockHub!.upsert(
      [],
      [
        {
          box: "host",
          label: "Host",
          kind: "host",
          harnesses: ["claude"],
          phase: "running",
        },
      ],
    );
  });
  await page.getByRole("button", { name: "New agent", exact: true }).click();
  await place(page, "Host ·").click();
  await attach(page);
  await field(page).fill("Read this.");
  await expect(start(page)).toBeEnabled();
  await place(page, "Box web").click();
  await expect(chips(page)).toHaveCount(1);
  await expect(start(page)).toBeEnabled();
  await give(page, "drop", "run.log");
  await expect(chips(page)).toHaveCount(2);
  await start(page).click();
  const message = said(page).filter({ hasText: "Read this." });
  await expect(message).toContainText("notes.md");
  await expect(message).toContainText("run.log");
});

test("files can't go with a command", async ({ page }) => {
  await open(page);
  await attach(page);
  await field(page).fill("/compact");
  await expect(why(page)).toHaveText(
    "Files can't go with a command. Remove them.",
  );
  await expect(start(page)).toBeDisabled();
  await field(page).fill("/home/u/x.go is wrong");
  await expect(why(page)).toHaveText("");
  await expect(start(page)).toBeEnabled();
});

test("a refused start keeps words and files, and says which the hub lost", async ({
  page,
}) => {
  await open(page);
  await attach(page);
  await field(page).fill("Read this.");
  await page.evaluate(() => window.__mockHub!.loseBlobs());
  await start(page).click();
  await expect(screen(page).locator(".box-notice[role=alert]")).toHaveText(
    "Couldn't start: the hub no longer has one of the files. Attach it again.",
  );
  await expect(field(page)).toHaveValue("Read this.");
  await expect(chips(page)).toContainText("Not uploaded · attach it again");
  await expect(why(page)).toHaveText("Remove the file that wasn't uploaded");
  await expect(start(page)).toBeDisabled();
});

test("a start without an answer keeps the files over a reload, and takes them", async ({
  page,
}) => {
  await open(page);
  await attach(page);
  await field(page).fill("Read this.");
  // The hub never answers this page.
  await page.evaluate(() => {
    const { model } = document.querySelector("hub-new-agent")!;
    const ask = model.askRequest.bind(model);
    model.askRequest = (message) =>
      message.t === "agent.start" ? new Promise(() => {}) : ask(message);
  });
  await start(page).click();
  // Under way: what it takes can't be changed.
  await expect(
    screen(page).getByRole("button", { name: "Remove notes.md" }),
  ).toBeDisabled();
  await expect(paperclip(page)).toBeDisabled();
  await give(page, "drop", "late.md");
  await expect(chips(page)).toHaveCount(1);
  await page.reload();
  await expect(said(page).filter({ hasText: "Read this." })).toContainText(
    "notes.md",
  );
});

test("Start again brings the failed start's files with its words", async ({
  page,
}) => {
  await open(page);
  await attach(page);
  await field(page).fill("Read this.");
  await page.evaluate(() => window.__mockHub!.failNextBox("init_failed"));
  await start(page).click();
  await page.getByRole("button", { name: "Start again…" }).click();
  await expect(field(page)).toHaveValue("Read this.");
  await expect(chips(page)).toContainText("notes.md8 B");
  await expect(screen(page)).not.toContainText("taken along");
  await start(page).click();
  await expect(said(page).filter({ hasText: "Read this." })).toContainText(
    "notes.md",
  );
});

for (const [where, size] of [
  ["on a phone", { width: 390, height: 844 }],
  ["on a narrow phone", { width: 320, height: 640 }],
  ["at a desk", { width: 1100, height: 720 }],
] as const) {
  test(`${where} a refused start shows every line without moving the places`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await open(page);
    await field(page).fill("Read this.");
    const rows = () =>
      screen(page)
        .locator(".place")
        .evaluateAll((places) =>
          places.map((e) => e.getBoundingClientRect().top),
        );
    const alert = screen(page).getByRole("alert");
    for (const file of [false, true]) {
      if (file) await attach(page);
      const before = await rows();
      await page.evaluate((file) => {
        if (file) window.__mockHub!.loseBlobs();
        else window.__mockHub!.failNextBox("folder");
      }, file);
      await start(page).click();
      await expect(alert).toContainText(
        file ? "Attach it again." : "No such folder:",
      );
      await expect(alert).toBeInViewport({ ratio: 1 });
      // The box can fit while the end of the sentence is clipped.
      expect(
        await alert.evaluate((e) => {
          const text = document.createRange();
          text.selectNodeContents(e);
          const box = e.getBoundingClientRect();
          return [...text.getClientRects()].every(
            (r) =>
              r.top >= box.top &&
              r.bottom <= box.bottom &&
              r.left >= box.left &&
              r.right <= box.right,
          );
        }),
      ).toBe(true);
      expect(await rows()).toEqual(before);
      await place(page, "Host ·").click();
      await expect(alert).toHaveCount(0);
      expect(await rows()).toEqual(before);
    }
  });
  test(`${where} the files' notes move no place, and Start keeps its edge`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await page.goto("/?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(() =>
      window.__mockHub!.upsert(
        [],
        [
          {
            box: "b-web",
            label: "web",
            harnesses: ["claude"],
            phase: "running",
          },
        ],
      ),
    );
    await page.getByRole("button", { name: "New agent", exact: true }).click();
    const home = place(page, "Host ·");
    await home.click();
    await attach(page);
    await expect(why(page)).toContainText("Add a few words");
    const at = async () => ({
      home: (await home.boundingBox())!.y,
      start: (await start(page).boundingBox())!.x,
    });
    const before = await at();
    // The words are said: the note goes, its room stays.
    await field(page).fill("Read this.");
    await expect(why(page)).toHaveText("");
    expect(await at()).toEqual(before);
    await field(page).fill("/clear");
    await expect(why(page)).toContainText("command");
    expect(await at()).toEqual(before);
    await field(page).fill("Read this.");
    // An old box explains why it cannot take files.
    await place(page, "Box web").click();
    await expect(why(page)).toContainText(
      "Box web was started before it could take files.",
    );
    await expect(paperclip(page)).toBeVisible();
    expect(await at()).toEqual(before);
    await home.click();
    await expect(why(page)).toHaveText("");
    expect(await at()).toEqual(before);
    // A drop that a box refuses, with no files there.
    await screen(page).getByRole("button", { name: "Remove notes.md" }).click();
    await place(page, "Box web").click();
    await expect(why(page)).toHaveCount(0);
    const bare = await at();
    await give(page, "drop", "dropped.md");
    await expect(why(page)).toHaveText(
      "Box web was started before it could take files. Restart this box once, after its agents are done.",
    );
    expect(await at()).toEqual(bare);
  });
}

test.describe("with a finger", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });
  test("a chip that offers Retry shows its whole name", async ({ page }) => {
    await page.route("**/v1/blob/**", (route) =>
      route.fulfill({ status: 500, body: "" }),
    );
    await open(page);
    await input(page).setInputFiles(notes());
    const chip = chips(page);
    await expect(chip.locator("button.att-text")).toBeVisible();
    const box = (await chip.boundingBox())!;
    const name = (await chip
      .getByText("notes.md", { exact: true })
      .boundingBox())!;
    // Clear of the chip's top edge.
    expect(name.y - box.y).toBeGreaterThanOrEqual(4);
  });
});

/** From the next welcome, a message takes `n` files. */
const takes = (page: Page, n: number) =>
  page.evaluate((n) => {
    window.__mockHub!.offerAttach({ perMessage: n });
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  }, n);

test('"Edit" beside other files says that there are too many, and Send waits', async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  const composer = page.getByTestId("composer-input"),
    send = page.getByTestId("composer-send"),
    line = page.locator("#composer-hint"),
    chip = page.getByTestId("file-chip"),
    picker = page.locator('[data-testid="attach"] + input[type=file]');
  await expect(page.getByTestId("attach")).toBeVisible();
  await takes(page, 2);
  await picker.setInputFiles([notes("a.md"), notes("b.md")]);
  await expect(chip.filter({ hasText: "8 B" })).toHaveCount(2);
  // The message is held, and another file waits in the field as it's taken back.
  await page.evaluate(() => window.__mockHub!.online(false));
  await composer.fill("Read these.");
  await send.click();
  await expect(chip).toHaveCount(0);
  await picker.setInputFiles(notes("c.md"));
  await page
    .getByTestId("pending-message")
    .getByRole("button", { name: "Cancel" })
    .click();
  await expect(chip).toHaveCount(3);
  await expect(line).toHaveText("Too many files · max 2 per message");
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(chip.filter({ hasText: "8 B" })).toHaveCount(3);
  await expect(line).toHaveText("Too many files · max 2 per message");
  await expect(send).toBeDisabled();
  await composer.press("Control+Enter");
  await expect(composer).toHaveValue("Read these.");
  // Nor by a submit that doesn't ask the button.
  await composer.evaluate((el: HTMLTextAreaElement) =>
    el.form!.requestSubmit(),
  );
  await expect(composer).toHaveValue("Read these.");
  await expect(chip).toHaveCount(3);
  // Over the limit already, so none of these is added.
  await picker.setInputFiles([notes("d.md"), notes("e.md")]);
  await expect(
    page.getByText("Only 2 files per message. 2 weren't added."),
  ).toBeVisible();
  await expect(chip).toHaveCount(3);
  await page.getByRole("button", { name: "Remove c.md" }).click();
  await expect(send).toBeEnabled();
  await expect(line).toHaveCount(0);
});

test('"Start again" leaves other files alone, and brings its own to an empty form', async ({
  page,
}) => {
  // A file waits on "New agent" while a message with two is on its way elsewhere.
  await open(page);
  await attach(page, "c.md");
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("attach")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.boxScene("a-2-idle", {
      driver: { state: "starting", run: "j-scenario" },
    });
    window.__mockHub!.holdSendRequests(true);
  });
  await page
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles([notes("a.md"), notes("b.md")]);
  await expect(
    page.getByTestId("file-chip").filter({ hasText: "8 B" }),
  ).toHaveCount(2);
  await page.getByTestId("composer-input").fill("Read these.");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toContainText("a.md");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", {
      driver: { state: "failed", run: "j-scenario", reason: "init_failed" },
    }),
  );
  await takes(page, 2);
  const again = page.getByRole("button", { name: "Start again…" });
  await again.click();
  await expect(screen(page)).toContainText("Your draft was kept.");
  await expect(chips(page)).toHaveCount(1);
  await expect(chips(page)).toContainText("c.md");
  await expect(field(page)).toHaveValue("");
  await screen(page).getByRole("button", { name: "Remove c.md" }).click();
  await page.goBack();
  // A hub that takes fewer by now.
  await takes(page, 1);
  // By key: a click where the last one was, this soon after it, is taken for a double tap.
  await again.press("Enter");
  await expect(field(page)).toHaveValue("Read these.");
  await expect(chips(page)).toHaveCount(2);
  await expect(why(page)).toHaveText("Too many files · max 1 per message");
  await expect(start(page)).toBeDisabled();
  await screen(page).getByRole("button", { name: "Remove a.md" }).click();
  await expect(start(page)).toBeEnabled();
  await expect(why(page)).toHaveText("");
});
