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
  await ready(page, list);
  await record(page, held);
  await show(page);
}
async function ready(page: Page, list: Box[]) {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await boxes(page, list);
}
async function show(page: Page) {
  await page.getByRole("button", { name: "New agent", exact: true }).click();
  await expect(screen(page)).toBeVisible();
}
/** Answers what was asked of the harness meanwhile. */
const answer = (page: Page) =>
  page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
const hold = (page: Page) =>
  page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
/** To New agent from an agent's conversation, with the hub as it is. */
const another = (page: Page) =>
  page.evaluate(() => {
    history.pushState({}, "", "/new?mock=1&scenario=box-host");
    dispatchEvent(new PopStateEvent("popstate"));
  });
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

test("the first agent in a place has the models, and nothing waits for them", async ({
  page,
}) => {
  await ready(page, [host()]);
  await hold(page);
  await record(page);
  await show(page);
  await expect(button(page)).toHaveText("Usual model");
  await expect(button(page)).toHaveAccessibleName("Usual model. Change");
  await field(page).fill("go");
  await place(page, "Home").click();
  await expect(start(page)).toBeEnabled();
  await button(page).click();
  await expect(rows(page)).toHaveCount(1);
  await expect(rows(page)).toHaveAttribute("aria-pressed", "true");
  await expect(rows(page)).toContainText(
    "As set in Claude Code, or its own default",
  );
  const loading = picker(page).getByRole("status", { name: "Loading models" });
  await expect(loading).toBeVisible();
  const below = (await rows(page).boundingBox())!;
  expect((await loading.boundingBox())!.y).toBeGreaterThanOrEqual(
    below.y + below.height,
  );
  await expect(picker(page).getByRole("group", { name: "Effort" })).toHaveCount(
    0,
  );
  await answer(page);
  await expect(rows(page)).toHaveCount(4);
  await expect(loading).toHaveCount(0);
  await row(page, "Large 2.0").click();
  await close(page);
  await expect(button(page)).toHaveText("Large 2.0");
});

test("without a list a start names nothing, and the picker says so", async ({
  page,
}) => {
  await ready(page, [host()]);
  await page.evaluate(() => window.__mockHub!.failNextBox("no_models"));
  await record(page);
  await show(page);
  await button(page).click();
  await expect(rows(page)).toHaveCount(1);
  await expect(picker(page).getByRole("alert")).toHaveText(
    "Couldn't load the models.",
  );
  await close(page);
  await expect(screen(page)).not.toContainText("Couldn't load");
  await started(page);
  expect(await starts(page)).toEqual([{}]);
});

test("Retry asks again", async ({ page }) => {
  await ready(page, [host()]);
  await page.evaluate(() => window.__mockHub!.failNextBox("no_models"));
  await show(page);
  await button(page).click();
  await hold(page);
  await picker(page).getByRole("button", { name: "Retry" }).click();
  await expect(picker(page).getByRole("alert")).toHaveCount(0);
  await expect(
    picker(page).getByRole("status", { name: "Loading models" }),
  ).toBeVisible();
  await answer(page);
  await expect(rows(page)).toHaveCount(4);
});

test("after a lost connection the models are asked for again", async ({
  page,
}) => {
  await ready(page, [host()]);
  await page.evaluate(() => window.__mockHub!.failNextBox("no_models"));
  await show(page);
  await button(page).click();
  await expect(picker(page).getByRole("alert")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(
    picker(page).getByRole("button", { name: "Retry" }),
  ).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(rows(page)).toHaveCount(4);
});

test("a saved list shows at once, and a new one takes its place", async ({
  page,
}) => {
  await ready(page, [host(models.filter((m) => m.value !== "large"))]);
  await hold(page);
  await show(page);
  await button(page).click();
  await expect(rows(page)).toHaveCount(3);
  await expect(picker(page).getByRole("status")).toHaveCount(0);
  // What the harness tells changes the rows under the finger: no press counts for a moment, and
  // no row looks any different. The levels of effort aren't moved by it.
  await row(page, "Medium 2.0").click();
  await row(page, "Medium 2.0").focus();
  const settled = await page.evaluate(
    async (list) => {
      const sheet = document.querySelector("hub-start-picker")!;
      const all = () => [...sheet.querySelectorAll<HTMLElement>(".model-row")];
      const until = async (done: () => boolean) => {
        while (!done()) await new Promise(requestAnimationFrame);
      };
      window.__mockHub!.upsert([], list);
      await until(() => all().length === 4);
      const since = performance.now();
      const large = all().find((e) => e.textContent.includes("Large 2.0"))!;
      const looks = () =>
        [getComputedStyle(large).color, getComputedStyle(large).opacity].join();
      const before = looks();
      large.click();
      sheet.querySelector<HTMLElement>(".effort-choice")!.click();
      await until(() => !sheet.querySelector("[aria-disabled]"));
      return { took: performance.now() - since, same: looks() === before };
    },
    [host(models)],
  );
  expect(settled.same).toBe(true);
  expect(settled.took).toBeGreaterThan(400);
  await expect(row(page, "Medium 2.0")).toBeFocused();
  await expect(button(page)).toHaveText("Medium 2.0 · low");
  await row(page, "Large 2.0").click();
  await expect(button(page)).toHaveText("Large 2.0 · low");
  // The same list again moves nothing.
  await boxes(page, [host(models)]);
  await expect(picker(page).locator("[aria-disabled]")).toHaveCount(0);
});

test("levels that change under the finger take no press for a moment", async ({
  page,
}) => {
  await open(page);
  await button(page).click();
  await row(page, "Medium 2.0").click();
  /** Changes the levels and presses one as soon as they're there. */
  const press = (level: string, by: { row?: string; list?: Box[] }) =>
    page.evaluate(
      async ({ level, row, list }) => {
        const sheet = document.querySelector("hub-start-picker")!;
        const all = (of: string) => [
          ...sheet.querySelectorAll<HTMLElement>(of),
        ];
        const levels = all(".effort-choice").length;
        if (list) window.__mockHub!.upsert([], list);
        else
          all(".model-row")
            .find((e) => e.textContent.includes(row!))!
            .click();
        while (all(".effort-choice").length === levels)
          await new Promise(requestAnimationFrame);
        all(".effort-choice")
          .find((e) => e.textContent.trim() === level)!
          .click();
      },
      { level, ...by },
    );
  // Those of a model that was just picked take one at once.
  await press("max", { row: "Large 2.0" });
  await expect(button(page)).toHaveText("Large 2.0 · max");
  const more = models.map((m) =>
    m.value === "large" ? { ...m, efforts: ["least", ...m.efforts!] } : m,
  );
  await press("high", { list: [host(more)] });
  await page.waitForTimeout(100);
  await expect(button(page)).toHaveText("Large 2.0 · max");
  await level(page, "high").click();
  await expect(button(page)).toHaveText("Large 2.0 · high");
  expect(await picker(page).locator("[aria-disabled]").count()).toBe(0);
});

test("a picked model and level go with the start, and the next has the usual one", async ({
  page,
}) => {
  await open(page, [host()]);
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

test("a pick stays in a place whose list lacks the model", async ({ page }) => {
  const small = models.filter((m) => m.value === "small");
  await open(page, [host(models), web(small)]);
  await place(page, "Home").click();
  await pick(page, "Large 2.0", "high");
  await place(page, "web").first().click();
  await expect(button(page)).toHaveText("Large 2.0 · high");
  await place(page, "Home").click();
  await expect(button(page)).toHaveText("Large 2.0 · high");
});

test("a model that's no longer listed stays picked", async ({ page }) => {
  await open(page);
  await place(page, "Home").click();
  await pick(page, "Large 2.0", "high");
  await boxes(page, [host(models.filter((m) => m.value !== "large"))]);
  await field(page).fill("go");
  await expect(button(page)).toHaveText("Large 2.0 · high");
  await start(page).click();
  await page.waitForURL(/\/a\//);
  expect(await starts(page)).toEqual([{ model: "large", effort: "high" }]);
});

test("the picker has a row for a pick that isn't listed", async ({ page }) => {
  const less = models.filter((m) => m.value !== "large");
  await open(page);
  await pick(page, "Large 2.0", "high");
  await boxes(page, [host(less)]);
  await button(page).click();
  await expect(rows(page)).toHaveCount(4);
  const own = rows(page).nth(1);
  await expect(own).toHaveText(
    /^\s*Large 2.0\s*Picked, not in Claude Code's list\s*$/,
  );
  await expect(own).toHaveAttribute("aria-pressed", "true");
  await expect(row(page, "Usual model")).toHaveAttribute(
    "aria-pressed",
    "false",
  );
  await expect(picker(page).getByRole("group", { name: "Effort" })).toHaveCount(
    0,
  );
  // The way back to it stays until the picker closes.
  await row(page, "Medium 2.0").click();
  await expect(button(page)).toHaveText("Medium 2.0 · high");
  await expect(own).toContainText("Large 2.0");
  await own.click();
  await expect(button(page)).toHaveText("Large 2.0 · high");
  await row(page, "Small 1.5").click();
  await close(page);
  await button(page).click();
  await expect(rows(page)).toHaveCount(3);
});

test("a pick without any list has its row by its name alone", async ({
  page,
}) => {
  await open(page);
  await pick(page, "Large 2.0");
  await boxes(page, [host([])]);
  await button(page).click();
  await expect(rows(page)).toHaveText([/Usual model/, /^\s*Large 2.0\s*$/]);
  await expect(rows(page).nth(1)).toHaveAttribute("aria-pressed", "true");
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
  await open(page, [host()], true);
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
  await open(page, [host()]);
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
