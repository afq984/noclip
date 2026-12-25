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

test("with a box ticked the chips stay, and Start is off", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.upsert(
      [],
      [{ box: "b-web", label: "web", harnesses: ["claude"], phase: "running" }],
    ),
  );
  await page.getByRole("button", { name: "New agent" }).click();
  await place(page, "Host ·").click();
  await attach(page);
  await field(page).fill("Read this.");
  await expect(start(page)).toBeEnabled();
  await place(page, "Box web").click();
  await expect(why(page)).toHaveText(
    "Files only work on Host for now. Remove them or choose another place.",
  );
  await expect(chips(page)).toHaveCount(1);
  await expect(start(page)).toBeDisabled();
  await expect(paperclip(page)).toHaveCount(0);
  await give(page, "drop", "dropped.md");
  await expect(why(page)).toHaveText("Files only work on Host for now.");
  await expect(chips(page)).toHaveCount(1);
  await place(page, "Host ·").click();
  await expect(start(page)).toBeEnabled();
});

test("files can't go with a command", async ({ page }) => {
  await open(page);
  await attach(page);
  await field(page).fill("/compact");
  await expect(why(page)).toHaveText(
    "Files can't go with a command. Remove them or write a message.",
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
  ["at a desk", { width: 1100, height: 720 }],
] as const)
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
    await page.getByRole("button", { name: "New agent" }).click();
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
    // The longest note, two lines on a phone, and no paperclip.
    await place(page, "Box web").click();
    await expect(why(page)).toContainText("Files only work on Host for now.");
    await expect(paperclip(page)).toHaveCount(0);
    expect(await at()).toEqual(before);
    await home.click();
    await expect(why(page)).toHaveText("");
    expect(await at()).toEqual(before);
  });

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
