import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { HubFileView } from "../lit/file-view.ts";
import type { Box, ModelChoice } from "../shared/protocol.ts";

// Choosing the model and effort of a new agent (api.md, "The model and effort of a new agent").
const efforts = ["low", "medium", "high"];
const models: ModelChoice[] = [
  { value: "default", name: "Default (recommended)", efforts },
  {
    value: "large",
    name: "Large 2.0",
    description: "For complex work",
    efforts: [...efforts, "max"],
  },
  { value: "medium", name: "Medium 2.0", efforts },
  { value: "small", name: "Small 1.5" },
];
const host = (list?: ModelChoice[]): Box => ({
  box: "host",
  label: "Host",
  kind: "host",
  harnesses: ["claude"],
  phase: "running",
  ...(list ? { modelsOf: { claude: list } } : {}),
});
const web = (list: ModelChoice[]): Box => ({
  box: "b-web",
  label: "web",
  harnesses: ["claude"],
  phase: "running",
  modelsOf: { claude: list },
});

const screen = (page: Page) => page.getByTestId("new-agent");
const field = (page: Page) =>
  screen(page).getByRole("textbox", { name: "Message" });
const start = (page: Page) =>
  screen(page).getByRole("button", { name: "Start", exact: true });
const button = (page: Page) => screen(page).getByTestId("model-button");
const picker = (page: Page) => page.getByRole("dialog", { name: "Model" });
const rows = (page: Page) =>
  picker(page).getByRole("group", { name: "Model" }).getByRole("button");
const row = (page: Page, name: string) => rows(page).filter({ hasText: name });
const levels = (page: Page) =>
  picker(page).getByRole("group", { name: "Effort" }).getByRole("button");
const level = (page: Page, name: string) =>
  picker(page)
    .getByRole("group", { name: "Effort" })
    .getByRole("button", { name, exact: true });
const place = (page: Page, name: string) =>
  screen(page).locator(".place", { hasText: name });
const close = (page: Page) =>
  picker(page).getByRole("button", { name: "Close dialog" }).click();

type Started = { model?: string; effort?: string };
type Recording = Window & { starts: Started[]; answer(): void };

/** Keeps what each agent.start named. With `held`, their answers wait for `answer`. */
const record = (page: Page, held = false) =>
  page.evaluate((held) => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    let answer!: () => void;
    const gate = new Promise<void>((done) => (answer = done));
    const starts: Started[] = [];
    Object.assign(window, { starts, answer });
    store.askRequest = async (message) => {
      if (message.t !== "agent.start") return ask(message);
      starts.push({
        ...("model" in message ? { model: message.model } : {}),
        ...("effort" in message ? { effort: message.effort } : {}),
      } as Started);
      const reply = await ask(message);
      if (held) await gate;
      return reply;
    };
  }, held);
const starts = (page: Page) =>
  page.evaluate(() => (window as unknown as Recording).starts);
const boxes = (page: Page, list: Box[]) =>
  page.evaluate((list) => window.__mockHub!.upsert([], list), list);

async function open(page: Page, list: Box[] = [host(models)], held = false) {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await boxes(page, list);
  await record(page, held);
  await page.getByRole("button", { name: "New agent", exact: true }).click();
  await expect(screen(page)).toBeVisible();
}
/** To New agent from an agent's conversation, with the hub as it is. */
const another = (page: Page) =>
  page.evaluate(() => {
    history.pushState({}, "", "/new?mock=1&scenario=box-host");
    dispatchEvent(new PopStateEvent("popstate"));
  });
/** The mock lists what it offers once an agent has run, and takes no model before. So one does,
 * with the usual model, and New agent is opened again. */
async function run(page: Page, held = false) {
  await open(page, [host()]);
  await started(page);
  await another(page);
  await expect(screen(page)).toBeVisible();
  await record(page, held);
}
/** Picks in the picker, and closes it. */
async function pick(page: Page, model: string, effort?: string) {
  await button(page).click();
  await row(page, model).click();
  if (effort) await level(page, effort).click();
  await close(page);
}
/** A start on the Host, up to its agent's conversation. */
async function started(page: Page) {
  await place(page, "Home").click();
  await field(page).fill("look into it");
  await start(page).click();
  await page.waitForURL(/\/a\//);
}

test("an older hub's one list is the model button's", async ({ page }) => {
  await open(page, [{ ...host(), models }]);
  await button(page).click();
  await expect(row(page, "Large 2.0")).toBeVisible();
});

test("with no list yet there's the usual model, and a start names nothing", async ({
  page,
}) => {
  await open(page, [host()]);
  await expect(button(page)).toHaveText("Usual model");
  await expect(button(page)).toHaveAccessibleName("Usual model. Change");
  await button(page).click();
  await expect(rows(page)).toHaveCount(1);
  await expect(rows(page)).toHaveAttribute("aria-pressed", "true");
  await expect(rows(page)).toContainText(
    "As set in Claude Code, or its own default",
  );
  await expect(picker(page)).toContainText(
    "Other models show here once an agent has run in this place. You can also change the model while the agent runs.",
  );
  await expect(picker(page).getByRole("group", { name: "Effort" })).toHaveCount(
    0,
  );
  await close(page);
  await started(page);
  expect(await starts(page)).toEqual([{}]);
});

test("a picked model and level go with the start, and the next has the usual one", async ({
  page,
}) => {
  await run(page);
  await expect(button(page)).toHaveText("Usual model");
  await button(page).click();
  // Claude Code's own "default" isn't offered beside the usual one.
  await expect(rows(page)).toHaveCount(4);
  await expect(row(page, "Default (recommended)")).toHaveCount(0);
  await expect(row(page, "Usual model")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(picker(page).getByRole("group", { name: "Effort" })).toHaveCount(
    0,
  );
  await expect(picker(page)).not.toContainText("Other models show here");

  await row(page, "Large 2.0").click();
  await expect(button(page)).toHaveText("Large 2.0");
  await expect(levels(page)).toHaveText(["low", "medium", "high", "max"]);
  for (const one of await levels(page).all())
    await expect(one).toHaveAttribute("aria-pressed", "false");
  await level(page, "high").click();
  await expect(button(page)).toHaveText("Large 2.0 · high");
  await expect(button(page)).toHaveAccessibleName(
    "Model Large 2.0, effort high. Change",
  );
  // Pressed again, the level is taken back.
  await level(page, "high").click();
  await expect(button(page)).toHaveText("Large 2.0");
  await level(page, "max").click();
  await page.keyboard.press("Escape");
  await expect(picker(page)).toHaveCount(0);
  expect(await starts(page)).toEqual([]);

  await started(page);
  expect(await starts(page)).toEqual([{ model: "large", effort: "max" }]);
  // The agent's own button names what it has.
  await expect(page.getByTestId("model-button")).toContainText("Large 2.0");
  await another(page);
  await expect(button(page)).toHaveText("Usual model");
});

test("another model keeps the level if it has it", async ({ page }) => {
  await open(page);
  await pick(page, "Large 2.0", "max");
  await pick(page, "Medium 2.0");
  await expect(button(page)).toHaveText("Medium 2.0");
  await pick(page, "Medium 2.0", "high");
  await pick(page, "Large 2.0");
  await expect(button(page)).toHaveText("Large 2.0 · high");
  await button(page).click();
  await row(page, "Small 1.5").click();
  await expect(picker(page).getByRole("group", { name: "Effort" })).toHaveCount(
    0,
  );
  await row(page, "Usual model").click();
  await close(page);
  await expect(button(page)).toHaveText("Usual model");
});

test("a place whose list hasn't the model has the usual one", async ({
  page,
}) => {
  const small = models.filter((m) => m.value === "small");
  await open(page, [host(models), web(small)]);
  await place(page, "Home").click();
  await pick(page, "Small 1.5");
  await place(page, "web").first().click();
  await expect(button(page)).toHaveText("Small 1.5");
  await place(page, "Home").click();
  await pick(page, "Large 2.0", "high");
  await place(page, "web").first().click();
  await expect(button(page)).toHaveText("Usual model");
  // It stays so, back where the model is listed.
  await place(page, "Home").click();
  await expect(button(page)).toHaveText("Usual model");
});

test("a model that's no longer listed isn't named", async ({ page }) => {
  await open(page);
  await place(page, "Home").click();
  await pick(page, "Large 2.0", "high");
  await boxes(page, [host(models.filter((m) => m.value !== "large"))]);
  await expect(button(page)).toHaveText("Usual model");
  await field(page).fill("go");
  await start(page).click();
  await page.waitForURL(/\/a\//);
  expect(await starts(page)).toEqual([{}]);
});

test("a pick stays with what's typed, over a reload and a refused start", async ({
  page,
}) => {
  await open(page);
  await place(page, "Home").click();
  await pick(page, "Large 2.0", "high");
  await field(page).fill("later");
  // A reload this soon can come before the words are saved.
  await expect
    .poll(() =>
      page.evaluate(async () => {
        const { storage } =
          document.querySelector<HubFileView>("hub-file-view")!.model;
        return (await storage.get<{ text?: string }>("newForm"))?.text;
      }),
    )
    .toBe("later");
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await boxes(page, [host(models)]);
  await record(page);
  await expect(button(page)).toHaveText("Large 2.0 · high");
  await page.evaluate(() => window.__mockHub!.failNextBox("folder"));
  await start(page).click();
  await expect(screen(page).getByRole("alert")).toBeVisible();
  await expect(field(page)).toHaveValue("later");
  await expect(button(page)).toHaveText("Large 2.0 · high");
});

test("a start under way shows what it names", async ({ page }) => {
  await run(page, true);
  await place(page, "Home").click();
  await pick(page, "Large 2.0", "max");
  await field(page).fill("go");
  await start(page).click();
  await expect(start(page)).toHaveCount(0);
  await expect(button(page)).toHaveText("Large 2.0 · max");
  await expect(button(page)).toBeDisabled();
  await page.evaluate(() => (window as unknown as Recording).answer());
  await page.waitForURL(/\/a\//);
});

test("the model stands on Start's line, before it", async ({ page }) => {
  await open(page);
  const [model, go] = await Promise.all(
    [button(page), start(page)].map((e) => e.boundingBox()),
  );
  expect(model!.x + model!.width).toBeLessThanOrEqual(go!.x);
  expect(model!.y + model!.height / 2).toBeCloseTo(go!.y + go!.height / 2, 0);
});

for (const command of ["/model", "/effort "])
  test(`"${command}" alone opens the picker and starts nothing`, async ({
    page,
  }) => {
    await open(page);
    // No place is ticked: nothing could start.
    await field(page).fill(command);
    await start(page).click();
    await expect(picker(page)).toBeVisible();
    await expect(field(page)).toHaveValue("");
    await close(page);
    await place(page, "Home").click();
    await field(page).fill(command);
    await field(page).press("Control+Enter");
    await expect(picker(page)).toBeVisible();
    await expect(field(page)).toHaveValue("");
    expect(await starts(page)).toEqual([]);
  });

test('"Start again…" brings the pick back with the words', async ({ page }) => {
  await run(page);
  await pick(page, "Large 2.0", "high");
  await started(page);
  const term = page.url().split("?")[0]!.split("/").at(-1)!;
  await page.evaluate(
    (term) =>
      window.__mockHub!.boxScene(term, {
        status: "unknown",
        driver: { state: "failed", run: "j-1", reason: "start_failed" },
      }),
    term,
  );
  await page.getByRole("button", { name: "Start again…" }).click();
  await expect(field(page)).toHaveValue("look into it");
  await expect(button(page)).toHaveText("Large 2.0 · high");
});

test('"Start again…" leaves words already typed, and their pick', async ({
  page,
}) => {
  await open(page, [host()]);
  await started(page);
  const older = page.url();
  await another(page);
  await record(page);
  await started(page);
  const to = (url: string) =>
    page.evaluate((url) => {
      history.pushState({}, "", url);
      dispatchEvent(new PopStateEvent("popstate"));
    }, url);
  // The older one's choice isn't known: only the last start's is.
  await another(page);
  await field(page).fill("next");
  await pick(page, "Large 2.0", "high");
  await to(older);
  const term = older.split("?")[0]!.split("/").at(-1)!;
  await page.evaluate(
    (term) =>
      window.__mockHub!.boxScene(term, {
        status: "unknown",
        driver: { state: "failed", run: "j-1", reason: "start_failed" },
      }),
    term,
  );
  await page.getByRole("button", { name: "Start again…" }).click();
  await expect(page.getByTestId("new-agent")).toContainText(
    "Your draft was kept.",
  );
  await expect(field(page)).toHaveValue("next");
  await expect(button(page)).toHaveText("Large 2.0 · high");
});

test.describe("desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("the picker gives the cursor back to the message", async ({ page }) => {
    await open(page);
    await field(page).fill("next");
    await button(page).click();
    const at = (await button(page).boundingBox())!,
      box = (await picker(page).boundingBox())!;
    expect(Math.round(at.y - box.y - box.height)).toBe(4);
    expect(box.y).toBeGreaterThan(0);
    await row(page, "Medium 2.0").click();
    await page.keyboard.press("Escape");
    await expect(field(page)).toBeFocused();
    await expect(field(page)).toHaveValue("next");
  });
});
