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

for (const viewport of [
  { width: 390, height: 844 },
  { width: 1106, height: 723 },
])
  test(`no model moves as the levels go and come, ${viewport.width} px`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await picking(page);
    const places = async () => [
      await picker(page).boundingBox(),
      ...(await Promise.all(
        (await models(page).all()).map((row) => row.boundingBox()),
      )),
    ];
    const before = await places();
    await model(page, "Small 1.5").click();
    await expect(efforts(page)).toHaveCount(0);
    expect(await places()).toEqual(before);
    // Nor as a phone's keyboard goes, or comes.
    await page.setViewportSize({ ...viewport, height: viewport.height - 40 });
    await page.setViewportSize(viewport);
    await expect.poll(places).toEqual(before);
    await model(page, "Medium 2.0").click();
    await expect(efforts(page)).toHaveCount(3);
    expect(await places()).toEqual(before);
  });

test("a tick marks what's chosen, and no word moves for it", async ({
  page,
}) => {
  await picking(page);
  const words = () =>
    picker(page)
      .locator(".model-words, .effort-choice")
      .evaluateAll((all) =>
        all.map((el) => {
          const words = document.createRange();
          words.selectNodeContents(el);
          words.setEndBefore(el.querySelector(".chosen") ?? el.lastChild!);
          return words.getBoundingClientRect().x;
        }),
      );
  const before = await words();
  await expect(picker(page).locator("button:has(.chosen)")).toHaveText([
    /Default/,
    /medium/,
  ]);
  await model(page, "Medium 2.0").click();
  await effort(page, "high").click();
  await expect(picker(page).locator("button:has(.chosen)")).toHaveText([
    /Medium 2.0/,
    /high/,
  ]);
  expect(await words()).toEqual(before);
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

/** A harness that takes another model only with the next turn. Its list says which effort goes with
 * each model. */
const later = {
  kind: "codex",
  harnessName: "Codex",
  model: "Swift 3.0",
  effort: "high",
} as const;

test("where a change waits for the next turn, the button says so", async ({
  page,
}) => {
  const term = "a-6-working";
  await open(page, term, false);
  await scene(page, term, { ...later, turn: "t-1" });
  await expect(button(page)).toHaveText("Swift 3.0 · high");
  await button(page).click();
  await expect(models(page)).toHaveCount(3);
  await expect(picker(page).locator(".model-note")).toHaveText(
    "The change applies to the next message that starts a turn.",
  );
  await model(page, "Vast 3.0").click();
  await expect(model(page, "Vast 3.0")).toHaveAttribute("aria-pressed", "true");
  await expect(model(page, "Swift 3.0")).toHaveAttribute(
    "aria-pressed",
    "false",
  );
  await expect(effort(page, "low")).toHaveAttribute("aria-pressed", "true");
  await expect(button(page)).toHaveText("Vast 3.0 · low · next turn");
  await effort(page, "max").click();
  await expect(button(page)).toHaveAccessibleName(
    "Model Vast 3.0, effort max, from the next turn. Change",
  );
  // One without that effort has its own default, and nothing more is asked.
  await model(page, "Swift 2.0").click();
  await expect(effort(page, "medium")).toHaveAttribute("aria-pressed", "true");

  // What's in use takes the pick back, with its own effort.
  await model(page, "Swift 3.0").click();
  await expect(effort(page, "high")).toHaveAttribute("aria-pressed", "true");
  await expect(button(page)).toHaveText("Swift 3.0 · high");

  // Once no turn runs, the next message goes to the pick.
  await model(page, "Swift 2.0").click();
  await expect(button(page)).toHaveText("Swift 2.0 · medium · next turn");
  await scene(page, term, { turn: undefined as never, status: "idle" });
  await expect(button(page)).toHaveText("Swift 2.0 · medium");
  await expect(picker(page).locator(".model-note")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await field(page).fill("Go.");
  await page.getByTestId("composer-send").click();
  await expect(button(page)).toHaveText("Swift 2.0 · medium");
  await expect(button(page)).toHaveAccessibleName(
    "Model Swift 2.0, effort medium. Change",
  );
});

test("opening the picker asks the harness where the hub has its list", async ({
  page,
}) => {
  await open(page, "a-2-idle", false);
  await scene(page, "a-2-idle", later);
  // The hub has none, until the harness has told it some.
  await page.evaluate(() => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    let none = true;
    const told = new Promise<void>((done) =>
      Object.assign(window, {
        tell: () => {
          none = false;
          done();
        },
      }),
    );
    store.askRequest = async (message) => {
      if (message.t === "models.ask") await told;
      return none && message.t === "agent.models"
        ? { t: "err", re: message.id, code: "not_supported", msg: "" }
        : ask(message);
    };
  });
  await button(page).click();
  const loading = picker(page).getByRole("status", { name: "Loading models" });
  await expect(loading).toBeVisible();
  await page.waitForTimeout(200);
  await expect(picker(page)).not.toContainText("Couldn't load");
  // Where nothing was before, a press counts at once.
  const pressed = page.evaluate(async () => {
    const rows = () => [
      ...document.querySelectorAll<HTMLElement>("hub-model-picker .model-row"),
    ];
    while (!rows().length) await new Promise(requestAnimationFrame);
    rows()
      .find((row) => row.textContent.includes("Swift 2.0"))!
      .click();
  });
  await page.evaluate(() => (window as unknown as { tell(): void }).tell());
  await pressed;
  await expect(button(page)).toHaveText("Swift 2.0 · medium");
  await expect(models(page)).toHaveCount(3);
  await expect(loading).toHaveCount(0);
  // Nothing comes, and Retry asks again.
  await page.keyboard.press("Escape");
  await page.evaluate(() => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    let fails = 2;
    store.askRequest = async (message) =>
      /models/.test(message.t) && fails-- > 0
        ? { t: "err", re: message.id, code: "not_supported", msg: "" }
        : ask(message);
  });
  await button(page).click();
  await expect(picker(page).getByRole("alert")).toHaveText(
    "Couldn't load the models.",
  );
  await picker(page).getByRole("button", { name: "Retry" }).click();
  await expect(models(page)).toHaveCount(3);
});

test("a pick made elsewhere for the next turn moves the mark", async ({
  page,
}) => {
  await open(page, "a-2-idle", false);
  await scene(page, "a-2-idle", later);
  await button(page).click();
  await expect(models(page)).toHaveCount(3);
  await scene(page, "a-2-idle", {
    nextModel: { model: "Swift 2.0", effort: "low" },
  });
  await expect(model(page, "Swift 2.0")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(effort(page, "low")).toHaveAttribute("aria-pressed", "true");
});

test("a pick of only the effort says so where there's no room for both", async ({
  page,
}) => {
  await open(page, "a-6-working", false);
  await scene(page, "a-6-working", {
    ...later,
    turn: "t-1",
    nextModel: { model: later.model, effort: "low" },
  });
  const shows = (text: string) =>
    expect(button(page)).toHaveText(text, { useInnerText: true });
  await shows("Effort low · next turn");
  await expect(button(page)).toHaveAccessibleName(
    "Model Swift 3.0, effort low, from the next turn. Change",
  );
  await scene(page, "a-6-working", {
    nextModel: { model: "Vast 3.0", effort: "low" },
  });
  await shows("Vast 3.0 · next turn");
  await page.setViewportSize({ width: 1106, height: 723 });
  await shows("Vast 3.0 · low · next turn");
  await scene(page, "a-6-working", {
    nextModel: { model: later.model, effort: "low" },
  });
  await shows("Swift 3.0 · low · next turn");
});

for (const width of [320, 360, 390])
  test(`the words beside Send and "next turn" fit at ${width} px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 780 });
    await open(page, "a-6-working", false);
    const line = page.locator("#composer-hint");
    const whole = () =>
      page
        .locator("#composer-hint, .model-level, .model-later")
        .evaluateAll((all) =>
          all
            .filter((e) => e.checkVisibility())
            .every(
              (e) =>
                e.scrollWidth <= e.clientWidth + 1 &&
                e.scrollHeight <= e.clientHeight + 1,
            ),
        );
    for (const nextModel of [
      { model: later.model, effort: "low" },
      { model: "GPT-6.3-Astra", effort: "high" },
      { model: "GPT-5.1-Codex-Max-Preview", effort: "high" },
    ]) {
      await field(page).fill("");
      await scene(page, "a-6-working", { ...later, turn: "t-1", nextModel });
      await expect(line).toHaveCount(0);
      const first =
        nextModel.model === later.model ? "Effort low" : nextModel.model;
      await expect(button(page)).toHaveText(`${first} · next turn`, {
        useInnerText: true,
      });
      const height = (await page.locator("form.composer").boundingBox())!
        .height;
      await field(page).fill("next");
      await expect(button(page)).toContainText("next turn", {
        useInnerText: true,
      });
      // The mark is what the message's sender has to know: it stays, and the line goes.
      if (width < 360) await expect(line).toBeHidden();
      else await expect(line).toBeVisible();
      expect(await whole()).toBe(true);
      expect((await page.locator("form.composer").boundingBox())!.height).toBe(
        height,
      );
      // One that says something else will happen is read at any width.
      await page.evaluate(() => window.__mockHub!.online(false));
      await expect(line).toHaveText("offline; sends when you reconnect");
      await expect(line).toBeVisible();
      await expect(button(page)).toContainText("next turn", {
        useInnerText: true,
      });
      expect(await whole()).toBe(true);
      await page.evaluate(() => window.__mockHub!.online(true));
      await expect(line).toHaveText(/safe point/);
    }
    // A sentence that mustn't be cut still has the row to itself.
    await scene(page, "a-6-working", {
      driver: { state: "live", run: "j-scenario", reason: "session_moved" },
    });
    await expect(button(page)).toBeHidden();
    await expect(line).toBeVisible();
    expect(await whole()).toBe(true);
  });

test("no level of effort touches its frame", async ({ page }) => {
  await open(page);
  await page.evaluate(() => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    store.askRequest = (message) =>
      message.t === "agent.models"
        ? Promise.resolve({
            t: "ok",
            re: message.id,
            models: [
              {
                value: "m-1",
                name: "Vast 3.0",
                efforts: "none minimal low medium high xhigh persistent".split(
                  " ",
                ),
              },
            ],
            value: "m-1",
            effort: "low",
          })
        : message.t === "agent.configure"
          ? new Promise(() => {})
          : ask(message);
  });
  await button(page).click();
  await expect(efforts(page)).toHaveCount(7);
  for (const width of [320, 390, 1106]) {
    await page.setViewportSize({ width, height: 780 });
    const room = await efforts(page).evaluateAll((all) =>
      all.map((e) => {
        const words = new Range();
        words.selectNodeContents(e);
        return (
          words.getBoundingClientRect().left - e.getBoundingClientRect().left
        );
      }),
    );
    expect(Math.min(...room), `${width} px`).toBeGreaterThanOrEqual(12);
  }

  // While a change is under way its mark stands there, and no level moves.
  await page.setViewportSize({ width: 390, height: 780 });
  const places = () =>
    efforts(page).evaluateAll((all) =>
      all.map((e) => {
        const { x, y, width } = e.getBoundingClientRect();
        return [x, y, width];
      }),
    );
  const before = await places();
  await effort(page, "medium").click();
  await expect(effort(page, "medium").locator(".spinner")).toBeVisible();
  expect(await places()).toEqual(before);
});

test("a model in use that isn't listed has a row of its own", async ({
  page,
}) => {
  await open(page, "a-2-idle", false);
  await scene(page, "a-2-idle", { ...later, model: "own-1" });
  await button(page).click();
  await expect(models(page)).toHaveCount(4);
  await expect(models(page).first()).toHaveText(
    "own-1In use, not in Codex's list",
  );
  await marked(page, "own-1");
  await expect(efforts(page)).toHaveCount(0);
  await model(page, "Vast 3.0").click();
  await marked(page, "Vast 3.0");
  await expect(model(page, "own-1")).toHaveAttribute("aria-pressed", "false");
  await expect(button(page)).toHaveText("Vast 3.0 · low");
  await model(page, "own-1").click();
  await marked(page, "own-1");
  await expect(model(page, "Vast 3.0")).toHaveAttribute(
    "aria-pressed",
    "false",
  );
  await expect(button(page)).toHaveText("own-1 · high");
});

test("a model in use that isn't known can be changed", async ({ page }) => {
  await open(page, "a-6-working", false);
  await scene(page, "a-6-working", {
    ...later,
    turn: "t-1",
    model: undefined as never,
    effort: undefined as never,
  });
  await expect(button(page)).toHaveText("Model");
  await expect(button(page)).toHaveAccessibleName("Model. Change");
  await field(page).fill("/model");
  await page.keyboard.press("Control+Enter");
  await expect(models(page)).toHaveCount(3);
  await expect(field(page)).toHaveValue("");
  await expect(
    picker(page).locator(".model-row[aria-pressed=true]"),
  ).toHaveCount(0);
  await expect(efforts(page)).toHaveCount(0);
  await expect(picker(page).locator(".model-note")).toHaveText(
    "The change applies to the next message that starts a turn.",
  );
  await model(page, "Vast 3.0").click();
  await expect(button(page)).toHaveText("Vast 3.0 · low · next turn");
});

test("a model that no effort goes with asks for one first", async ({
  page,
}) => {
  await open(page, "a-2-idle", false);
  await scene(page, "a-2-idle", later);
  // The hub's list with one more, which has no default and not the effort in use.
  await page.evaluate(() => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    const asked: unknown[] = [];
    store.askRequest = async (message) => {
      if (message.t === "agent.configure") {
        asked.push([message.model, message.effort]);
        if (message.model === "swift-2")
          return {
            t: "err",
            re: message.id,
            code: "harness_refused",
            msg: "Not this one.",
          };
        if (message.model !== "swift-3")
          return {
            t: "ok",
            re: message.id,
            value: message.model!,
            effort: message.effort ?? "high",
          };
      }
      const reply = await ask(message);
      if (message.t === "agent.models" && reply?.t === "ok")
        reply.models = [
          ...reply.models!,
          { value: "odd-1", name: "Odd 1.0", efforts: ["low", "max"] },
          { value: "even-1", name: "Even 1.0", efforts: ["high"] },
        ];
      return reply;
    };
    Object.assign(window, { asked });
  });
  const asked = () =>
    page.evaluate(() => (window as unknown as { asked: unknown[] }).asked);
  await button(page).click();
  await model(page, "Odd 1.0").click();
  await expect(model(page, "Odd 1.0")).toHaveAttribute("aria-pressed", "true");
  await expect(model(page, "Swift 3.0")).toHaveAttribute(
    "aria-pressed",
    "false",
  );
  await expect(efforts(page)).toHaveText(["low", "max"]);
  await expect(
    picker(page).locator(".effort-choice[aria-pressed=true]"),
  ).toHaveCount(0);
  await expect(picker(page)).toContainText("Pick an effort too.");
  await expect(button(page)).toHaveText("Swift 3.0 · high");
  // Closed, nothing has changed.
  await page.keyboard.press("Escape");
  await button(page).click();
  await expect(model(page, "Swift 3.0")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(picker(page)).not.toContainText("Pick an effort too.");
  // Nor once the marked one is pressed again.
  await model(page, "Odd 1.0").click();
  await model(page, "Swift 3.0").click();
  await expect(model(page, "Swift 3.0")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  expect(await asked()).toEqual([]);
  await model(page, "Odd 1.0").click();
  await effort(page, "max").click();
  await expect(effort(page, "max")).toHaveAttribute("aria-pressed", "true");
  await expect(picker(page)).not.toContainText("Pick an effort too.");
  expect(await asked()).toEqual([["odd-1", "max"]]);

  // Nothing more to pick where it has the effort in use, or is itself in use.
  await scene(page, "a-2-idle", { effort: "xhigh" });
  await marked(page, "Swift 3.0");
  await model(page, "Odd 1.0").click();
  await expect(picker(page)).toContainText("Pick an effort too.");
  await model(page, "Swift 2.0").click(); // refused, and the first one isn't meant any more
  await expect(picker(page).getByRole("alert")).toBeVisible();
  await expect(picker(page)).not.toContainText("Pick an effort too.");
  await marked(page, "Swift 3.0");
  await model(page, "Odd 1.0").click();
  await scene(page, "a-2-idle", { effort: "high" }); // a change elsewhere is newer
  await expect(effort(page, "high")).toHaveAttribute("aria-pressed", "true");
  await model(page, "Even 1.0").click();
  await marked(page, "Even 1.0");
  await scene(page, "a-2-idle", {
    model: "Odd 1.0",
    effort: "low",
    nextModel: { model: "Swift 3.0", effort: "high" },
  });
  await marked(page, "Swift 3.0");
  await model(page, "Odd 1.0").click();
  await expect.poll(asked).toEqual([
    ["odd-1", "max"],
    ["swift-2", undefined],
    ["even-1", undefined],
    ["odd-1", undefined],
  ]);
});

test("where a change starts at once, no effort is asked for", async ({
  page,
}) => {
  await picking(page);
  await models(page).nth(1).click();
  await effort(page, "max").click();
  await expect(effort(page, "max")).toHaveAttribute("aria-pressed", "true");
  await model(page, "Medium 2.0").click(); // which hasn't that one
  await expect(button(page)).toContainText("Medium 2.0");
  await expect(picker(page)).not.toContainText("Pick an effort too.");
});

for (const width of [360, 390])
  test(`the mark of the next turn stays in a row of ${width} px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 700 });
    await open(page, "a-6-working", false);
    await scene(page, "a-6-working", {
      ...later,
      turn: "t-1",
      nextModel: { model: "Swift 3.0 Extended", effort: "medium" },
    });
    const mark = button(page).locator(".model-later");
    const whole = async () => {
      await expect(mark).toBeVisible();
      await expect(button(page).locator(".model-effort")).toBeHidden();
      const [end, edge] = await mark.evaluate((e) => [
        e.getBoundingClientRect().right,
        e.parentElement!.getBoundingClientRect().right,
      ]);
      expect(end).toBeLessThanOrEqual(edge!);
      expect(await mark.evaluate((e) => e.scrollWidth - e.clientWidth)).toBe(0);
    };
    await whole();
    await field(page).fill("next");
    await expect(page.locator("#composer-hint")).toBeVisible();
    await whole();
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
    await page.keyboard.press("Escape");
    await expect(field(page)).toBeFocused();
    await expect(field(page)).toHaveValue("next");
  });

  test("it stands above its button, and nothing is dimmed", async ({
    page,
  }) => {
    await picking(page);
    const above = async () => {
      const at = (await button(page).boundingBox())!,
        box = (await picker(page).boundingBox())!;
      return [box.x - at.x, at.y - box.y - box.height].map(Math.round);
    };
    expect(await above()).toEqual([0, 4]);
    await expect(page.locator(".sheet-backdrop")).toHaveCSS(
      "background-color",
      "rgba(0, 0, 0, 0)",
    );
    await expect(button(page)).toHaveAttribute("aria-expanded", "true");
    await page.setViewportSize({ width: 1000, height: 500 });
    await expect.poll(above).toEqual([0, 4]);
    expect((await picker(page).boundingBox())!.y).toBeGreaterThan(0);
    // A press beside it closes it.
    await page.mouse.click(980, 100);
    await expect(picker(page)).toHaveCount(0);
    await expect(field(page)).toBeFocused();
    await expect(button(page)).toHaveAttribute("aria-expanded", "false");
  });

  test("the arrow keys go from the chosen model through the rest", async ({
    page,
  }) => {
    await picking(page);
    await page.keyboard.press("ArrowDown");
    await expect(model(page, "Default")).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(models(page).nth(1)).toBeFocused();
    await page.keyboard.press("ArrowUp");
    await page.keyboard.press("ArrowUp");
    await expect(effort(page, "high")).toBeFocused();
    // The levels stand side by side.
    await page.keyboard.press("ArrowLeft");
    await expect(effort(page, "medium")).toBeFocused();
    await page.keyboard.press("ArrowRight");
    await page.keyboard.press("ArrowRight");
    await expect(effort(page, "low")).toBeFocused();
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
    const phone = viewport.width < 900;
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
      if (phone) {
        const close = picker(page).getByRole("button", {
          name: "Close dialog",
        });
        await expect(close).toBeInViewport({ ratio: 1 });
        await close.click({ trial: true });
      }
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
