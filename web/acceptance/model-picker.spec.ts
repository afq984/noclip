import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";
import type { HubFileView } from "../lit/file-view.ts";
import type { HubModelPicker } from "../lit/model-picker.ts";
import type { Agent } from "../shared/protocol.ts";

// Choosing the model and effort of a running agent (api.md §2.9, "Models").
const url = (term: string) =>
  `/a/box:host/${term}?mock=1&scenario=box-host-mixed`;

const button = (page: Page) => page.getByTestId("model-button");
const picker = (page: Page) => page.getByRole("dialog", { name: "Model" });
const models = (page: Page) =>
  picker(page).getByRole("group", { name: "Model" }).getByRole("button");
const model = (page: Page, name: string) =>
  models(page).filter({ hasText: name }).first();
const efforts = (page: Page) =>
  picker(page).getByRole("group", { name: "Effort" }).getByRole("button");
const effort = (page: Page, name: string) =>
  picker(page)
    .getByRole("group", { name: "Effort" })
    .getByRole("button", { name, exact: true });
const field = (page: Page) => page.getByTestId("composer-input");
const scene = (page: Page, term: string, change: Partial<Agent>) =>
  page.evaluate(
    ({ term, change }) => window.__mockHub!.boxScene(term, change),
    { term, change },
  );
const failNext = (
  page: Page,
  failure:
    "no_models" | "models_unanswered" | "change_refused" | "change_unanswered",
) => page.evaluate((f) => window.__mockHub!.failNextBox(f), failure);

async function open(page: Page, term = "a-2-idle", names = true) {
  await page.goto(url(term));
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
  if (names) await scene(page, term, { model: "Large 2.0", effort: "medium" });
}
async function picking(page: Page) {
  await open(page);
  await button(page).click();
  await expect(models(page)).toHaveCount(4);
}

test("the field's row names the model that runs, where the hub does", async ({
  page,
}) => {
  await open(page, "a-2-idle", false);
  await expect(button(page)).toHaveCount(0);
  await scene(page, "a-2-idle", { model: "Large 2.0", effort: "medium" });
  await expect(button(page)).toHaveText("Large 2.0 · medium");
  await expect(button(page)).toHaveAccessibleName(
    "Model Large 2.0, effort medium. Change",
  );
  await scene(page, "a-2-idle", { model: "Small 1.5" });
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", { effort: undefined as never }),
  );
  await expect(button(page)).toHaveText("Small 1.5");
  await scene(page, "a-2-idle", {
    driver: { state: "stopped", run: "j-scenario", resume: true },
  });
  await expect(button(page)).toHaveCount(0);
});

test("a press applies at once, and the picker stays", async ({ page }) => {
  await picking(page);
  await expect(model(page, "Default")).toHaveAttribute("aria-pressed", "true");
  await expect(efforts(page)).toHaveText(["low", "medium", "high"]);
  await expect(effort(page, "medium")).toHaveAttribute("aria-pressed", "true");

  await effort(page, "high").click();
  await expect(effort(page, "high")).toHaveAttribute("aria-pressed", "true");
  await expect(button(page)).toHaveText("Large 2.0 · high");

  await model(page, "Small 1.5").click();
  await expect(model(page, "Small 1.5")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(model(page, "Default")).toHaveAttribute("aria-pressed", "false");
  await expect(picker(page).getByRole("group", { name: "Effort" })).toHaveCount(
    0,
  );
  await expect(button(page)).toHaveText("Small 1.5");
  await page.keyboard.press("Escape");
  await expect(picker(page)).toHaveCount(0);
});

test("the rows have the sheet's whole width", async ({ page }) => {
  await picking(page);
  const [left, right] = await model(page, "Default").evaluate((row) => {
    const sheet = row.closest(".sheet")!.getBoundingClientRect(),
      own = row.getBoundingClientRect();
    return [own.left - sheet.left, sheet.right - own.right];
  });
  expect(right).toBeCloseTo(left!, 0);
});

test("the mark moves when the harness has answered", async ({ page }) => {
  await picking(page);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await model(page, "Small 1.5").click();
  await expect(model(page, "Small 1.5")).toHaveAttribute("aria-busy", "true");
  await expect(model(page, "Default")).toHaveAttribute("aria-pressed", "true");
  for (const other of await models(page).all())
    await expect(other).toBeDisabled();
  await expect(effort(page, "low")).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(model(page, "Small 1.5")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
});

test("a refusal shows the harness's sentence, and nothing moves", async ({
  page,
}) => {
  await picking(page);
  await failNext(page, "change_refused");
  await model(page, "Small 1.5").click();
  await expect(picker(page).getByRole("alert")).toHaveText(
    "Your organization doesn't allow this model.",
  );
  await expect(model(page, "Default")).toHaveAttribute("aria-pressed", "true");
  await expect(picker(page).getByRole("button", { name: "Retry" })).toHaveCount(
    0,
  );
});

test("a change that was made without an answer is found out", async ({
  page,
}) => {
  await picking(page);
  await failNext(page, "change_unanswered");
  await model(page, "Small 1.5").click();
  // The record says it, so the list is asked again and there's nothing left to report.
  await expect(model(page, "Small 1.5")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(picker(page).getByRole("alert")).toHaveCount(0);
});

test("a change that isn't answered can be asked again", async ({ page }) => {
  await picking(page);
  // The hub hears nothing from the harness, and nothing changes.
  await page.evaluate(() => {
    const picker = document.querySelector<HubModelPicker>("hub-model-picker")!;
    const ask = picker.model.askRequest.bind(picker.model);
    picker.model.askRequest = (message) => {
      picker.model.askRequest = ask;
      return Promise.resolve({
        t: "err",
        re: message.id,
        code: "outcome_unknown",
        msg: "no answer",
      });
    };
  });
  await model(page, "Small 1.5").click();
  await expect(picker(page).getByRole("alert")).toHaveText(
    "No answer. It may have changed anyway.",
  );
  await expect(model(page, "Default")).toHaveAttribute("aria-pressed", "true");
  await picker(page).getByRole("button", { name: "Retry" }).click();
  await expect(model(page, "Small 1.5")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(picker(page).getByRole("alert")).toHaveCount(0);
});

for (const failure of ["no_models", "models_unanswered"] as const)
  test(`no list (${failure}) can be asked for again`, async ({ page }) => {
    await open(page);
    await failNext(page, failure);
    await button(page).click();
    await expect(picker(page)).toContainText("Couldn't load the models.");
    await picker(page).getByRole("button", { name: "Retry" }).click();
    await expect(models(page)).toHaveCount(4);
  });

test("without a connection the picker says so, and asks when it's back", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await button(page).click();
  await expect(picker(page)).toContainText(
    "Offline. You can change this when you reconnect.",
  );
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(models(page)).toHaveCount(4);
  await expect(picker(page)).not.toContainText("Offline");
});

test("the picker closes when the agent stops", async ({ page }) => {
  await picking(page);
  await scene(page, "a-2-idle", {
    driver: { state: "stopped", run: "j-scenario", resume: true },
  });
  await expect(picker(page)).toHaveCount(0);
  await scene(page, "a-2-idle", {
    driver: { state: "live", run: "j-next" },
    model: "Large 2.0",
  });
  await expect(button(page)).toBeVisible();
  await expect(picker(page)).toHaveCount(0);
});

test("a change from elsewhere moves the mark", async ({ page }) => {
  await picking(page);
  // Not asked by the picker, as from another device.
  await page.evaluate(() => {
    const picker = document.querySelector<HubModelPicker>("hub-model-picker")!;
    const a = picker.model.agents.find((a) => a.term === "a-2-idle")!;
    void picker.model.askRequest({
      t: "agent.configure",
      id: "elsewhere",
      key: "elsewhere",
      box: a.box!,
      run: a.driver!.run!,
      model: "small",
    });
  });
  await expect(model(page, "Small 1.5")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
});

/** From here the picker's requests are answered as `how` says, and `elsewhere` changes the model
 * as another device would. */
const answers = (
  page: Page,
  how: "agent.models lost once" | "agent.models held" | "agent.configure held",
) =>
  page.evaluate((how) => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    let release!: () => void;
    const gate = new Promise<void>((done) => (release = done));
    let lost = false;
    store.askRequest = async (message) => {
      if (how === "agent.models lost once") {
        if (message.t !== "agent.models" || lost) return ask(message);
        lost = true;
        await gate;
        return undefined;
      }
      // Answered by the hub at once, and a while on its way.
      const reply = await ask(message);
      if (how === `${message.t} held`) await gate;
      return reply;
    };
    Object.assign(window, {
      release,
      elsewhere: (model: string) => {
        const a = store.agents.find((a) => a.term === "a-2-idle")!;
        return ask({
          t: "agent.configure",
          id: `elsewhere-${model}`,
          key: `elsewhere-${model}`,
          box: a.box!,
          run: a.driver!.run!,
          model,
        });
      },
    });
  }, how);
type Held = Window & {
  release(): void;
  elsewhere(model: string): Promise<unknown>;
};
const elsewhere = (page: Page, model: string) =>
  page.evaluate(
    (model) => void (window as unknown as Held).elsewhere(model),
    model,
  );
const release = (page: Page) =>
  page.evaluate(() => (window as unknown as Held).release());
const marked = (page: Page, name: string) =>
  expect(model(page, name)).toHaveAttribute("aria-pressed", "true");

test("a change that lands while the list is on its way is asked after", async ({
  page,
}) => {
  await picking(page);
  await answers(page, "agent.models held");
  await elsewhere(page, "small");
  await expect(button(page)).toHaveText("Small 1.5");
  await elsewhere(page, "medium");
  await expect(button(page)).toHaveText("Medium 2.0 · medium");
  await release(page);
  await marked(page, "Medium 2.0");
});

test("one that lands while a change is unanswered is asked after", async ({
  page,
}) => {
  await picking(page);
  await answers(page, "agent.configure held");
  await model(page, "Small 1.5").click();
  await expect(button(page)).toHaveText("Small 1.5");
  await elsewhere(page, "medium");
  await expect(button(page)).toHaveText("Medium 2.0 · medium");
  await release(page);
  await marked(page, "Medium 2.0");
});

test("a list lost with the connection is asked again when it's back", async ({
  page,
}) => {
  await open(page);
  await answers(page, "agent.models lost once");
  await button(page).click();
  await expect(
    picker(page).getByRole("status", { name: "Loading models" }),
  ).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(picker(page)).toContainText("Offline.");
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(models(page)).toHaveCount(4);
  // The lost one's wait runs out, which changes nothing.
  await release(page);
  await expect(models(page)).toHaveCount(4);
  await expect(picker(page)).not.toContainText("Couldn't load");
});

for (const command of ["/model", "/effort "])
  test(`"${command}" alone opens the picker and isn't sent`, async ({
    page,
  }) => {
    await open(page);
    await field(page).fill(command);
    await page.getByTestId("composer-send").click();
    await expect(picker(page)).toBeVisible();
    await expect(field(page)).toHaveValue("");
    await expect(page.getByTestId("pending-message")).toHaveCount(0);
  });

test("a command with more to it, or with no button, is a message", async ({
  page,
}) => {
  await open(page);
  await field(page).fill("/model sonnet");
  await page.getByTestId("composer-send").click();
  await expect(field(page)).toHaveValue("");
  await expect(picker(page)).toHaveCount(0);
  await expect(page.getByTestId("transcript")).toContainText("/model sonnet");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", { model: undefined as never }),
  );
  await expect(button(page)).toHaveCount(0);
  await field(page).fill("/model");
  await page.getByTestId("composer-send").click();
  await expect(field(page)).toHaveValue("");
  await expect(picker(page)).toHaveCount(0);
});

test("a working agent's picker says when a change takes hold", async ({
  page,
}) => {
  await open(page, "a-6-working");
  await scene(page, "a-6-working", { turn: "t-1" });
  await button(page).click();
  await expect(picker(page)).toContainText(
    "A new model starts with its next step, a new effort after this turn.",
  );
});

test("a phone's row makes room for how Send will go", async ({ page }) => {
  await open(page, "a-6-working");
  await scene(page, "a-6-working", { turn: "t-1" });
  // Nothing else in the row: all of the button.
  await expect(button(page)).toHaveText("Large 2.0 · medium");
  await expect(button(page).locator(".model-effort")).toBeVisible();
  await field(page).fill("next");
  const line = page.locator("#composer-hint");
  await expect(line).toBeVisible();
  await expect(button(page)).toBeVisible();
  await expect(button(page).locator(".model-effort")).toBeHidden();
  await expect(line.locator(".hint-more")).toBeHidden();
  expect(
    await line.evaluate((e) => e.scrollWidth - e.clientWidth),
  ).toBeLessThanOrEqual(0);
  // A whole sentence has the row to itself.
  await field(page).fill("");
  await scene(page, "a-6-working", {
    driver: { state: "live", run: "j-scenario", reason: "session_moved" },
  });
  await expect(line).toBeVisible();
  await expect(button(page)).toBeHidden();
});

test.describe("desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("the row has both, and the cursor goes back to the field", async ({
    page,
  }) => {
    await open(page, "a-6-working");
    await scene(page, "a-6-working", { turn: "t-1" });
    await field(page).fill("next");
    await expect(button(page).locator(".model-effort")).toBeVisible();
    await expect(page.locator("#composer-hint .hint-more")).toBeVisible();
    await button(page).click();
    await expect(models(page)).toHaveCount(4);
    await picker(page).getByRole("button", { name: "Close dialog" }).click();
    await expect(field(page)).toBeFocused();
    await expect(field(page)).toHaveValue("next");
  });
});

/** Whether a row is in the sheet's view, between its title and the part that stays at its end. */
const seen = (page: Page, name: string) =>
  model(page, name).evaluate((row) => {
    const sheet = row.closest(".sheet")!,
      end = sheet.querySelector(".model-end")!;
    const at = row.getBoundingClientRect(),
      { bottom } = sheet.querySelector(".model-title")!.getBoundingClientRect();
    return at.top >= bottom && at.bottom <= end.getBoundingClientRect().top;
  });

for (const [size, viewport] of [
  ["a desk", { width: 1280, height: 720 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test.describe(`a list longer than ${size}`, () => {
    test.use({ viewport });

    test("scrolls above the effort, and keeps the marked model in view", async ({
      page,
    }) => {
      await open(page);
      await page.evaluate(() => {
        const store =
          document.querySelector<HubFileView>("hub-file-view")!.model;
        const ask = store.askRequest.bind(store);
        const efforts = ["low", "medium", "high"];
        const models = Array.from({ length: 16 }, (_, i) => ({
          value: `m-${i + 1}`,
          name: `Model ${i + 1}.0`,
          description: "For everyday work",
          // One has no levels.
          ...(i === 15 ? {} : { efforts }),
        }));
        let value = "m-14",
          refuse = false;
        Object.assign(window, { refuse: () => (refuse = true) });
        store.askRequest = (message) => {
          if (message.t === "agent.models")
            return Promise.resolve({
              t: "ok",
              re: message.id,
              models,
              value,
              effort: "low",
            });
          if (message.t !== "agent.configure") return ask(message);
          if (refuse)
            return Promise.resolve({
              t: "err",
              re: message.id,
              code: "harness_refused",
              msg: "Not now.\n".repeat(4),
            });
          value = message.model ?? value;
          return Promise.resolve({
            t: "ok",
            re: message.id,
            value,
            ...(value === "m-16" ? {} : { effort: "low" }),
          });
        };
      });
      await button(page).click();
      await expect(models(page)).toHaveCount(16);
      await marked(page, "Model 14.0");
      await expect.poll(() => seen(page, "Model 14.0")).toBe(true);
      // It opens amid its neighbours, and the way out is there.
      expect(await seen(page, "Model 13.0")).toBe(true);
      expect(await seen(page, "Model 15.0")).toBe(true);
      const close = picker(page).getByRole("button", { name: "Close dialog" });
      await expect(close).toBeInViewport({ ratio: 1 });
      await close.click({ trial: true });
      await expect(effort(page, "high")).toBeInViewport({ ratio: 1 });
      // The levels stay where they are while the models scroll.
      // A scrolled sheet may place them a part of a pixel off.
      const top = async () => (await effort(page, "high").boundingBox())!.y;
      const at = await top();
      await model(page, "Model 2.0").scrollIntoViewIfNeeded();
      expect(Math.abs((await top()) - at)).toBeLessThan(0.5);

      // Tab goes to a level without moving the models, and to a model below it comes into view.
      const first = await model(page, "Model 1.0").boundingBox();
      await effort(page, "low").focus();
      expect(await model(page, "Model 1.0").boundingBox()).toEqual(first);
      await model(page, "Model 13.0").focus();
      await expect.poll(() => seen(page, "Model 13.0")).toBe(true);

      // Without levels there's nothing to keep there. With them again, they don't hide the row.
      await model(page, "Model 16.0").click();
      await marked(page, "Model 16.0");
      await expect(efforts(page)).toHaveCount(0);
      await expect(picker(page).locator(".model-end")).toHaveCount(0);
      await model(page, "Model 15.0").click();
      await marked(page, "Model 15.0");
      await expect(effort(page, "high")).toBeInViewport({ ratio: 1 });
      await expect.poll(() => seen(page, "Model 15.0")).toBe(true);

      // What's said of a change stands there too, and doesn't hide it either.
      await page.evaluate(() =>
        (window as unknown as { refuse(): void }).refuse(),
      );
      await effort(page, "high").click();
      await expect(picker(page).getByRole("alert")).toBeInViewport({
        ratio: 1,
      });
      await expect.poll(() => seen(page, "Model 15.0")).toBe(true);

      // Whoever looks further up isn't taken back by it.
      await model(page, "Model 1.0").scrollIntoViewIfNeeded();
      await scene(page, "a-2-idle", { turn: "t-1" });
      await expect(picker(page)).toContainText("The agent is working.");
      await expect(model(page, "Model 1.0")).toBeInViewport({ ratio: 1 });
    });
  });
