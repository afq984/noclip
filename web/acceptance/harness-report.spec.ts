import { readFileSync } from "node:fs";
import type { Page } from "@playwright/test";
import type { HubFileView } from "../lit/file-view.ts";
import { expect, test } from "../shared/browser-test.ts";
import type { Box, BoxHarness } from "../shared/protocol.ts";

// The app offers of each harness what the hub reports noclip can do with it, and never
// another harness than the one picked (decisions.md 372–375).
const claude: BoxHarness = {
  kind: "claude",
  name: "Claude Code",
  agents: true,
  modes: ["bypassPermissions"],
  places: ["host", "box"],
  models: true,
  midTurn: true,
  commands: ["clear", "compact"],
  terminal: ["claude", "--resume"],
  folderPrograms: true,
};
const codex: BoxHarness = {
  kind: "codex",
  name: "Codex",
  agents: false,
  modes: ["bypassPermissions"],
  places: ["host"],
  terminal: ["codex", "resume"],
  folderPrograms: true,
};
const agy: BoxHarness = {
  kind: "agy",
  name: "Antigravity",
  agents: false,
  modes: ["fullAccess"],
  places: ["host"],
  folderPrograms: true,
};
const models = [
  { value: "default", name: "Default (recommended)", efforts: [] },
  { value: "large", name: "Large 2.0", efforts: [] },
];
const host = (...harnesses: string[]): Box => ({
  box: "host",
  label: "Host",
  kind: "host",
  harnesses,
  phase: "running",
  models,
});
const web = (...harnesses: string[]): Box => ({
  box: "b-web",
  label: "web",
  harnesses,
  phase: "running",
  models,
});
const both = [host("claude", "codex"), web("claude", "codex")];

/** Changes what the hub reports of the harnesses, and waits until the app has it. */
async function offer(page: Page, harnesses: BoxHarness[]) {
  await page.evaluate(
    (list) => window.__mockHub!.offerHarnesses(list),
    harnesses,
  );
  await page.waitForFunction((want) => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    return store.online && JSON.stringify(store.boxSupport?.harnesses) === want;
  }, JSON.stringify(harnesses));
}
const boxes = (page: Page, list: Box[]) =>
  page.evaluate((list) => window.__mockHub!.upsert([], list), list);

const screen = (page: Page) => page.getByTestId("new-agent");
const field = (page: Page) =>
  screen(page).getByRole("textbox", { name: "Message" });
const start = (page: Page) =>
  screen(page).getByRole("button", { name: "Start", exact: true });
const harness = (page: Page) =>
  screen(page).getByRole("combobox", { name: "Harness" });
const model = (page: Page) => screen(page).getByTestId("model-button");
const asSet = (page: Page) => screen(page).locator(".model-set");
const refusal = (page: Page) => screen(page).getByTestId("start-refusal");
const place = (page: Page, name: string) =>
  screen(page).locator(".place", { hasText: name }).first();
const picker = (page: Page) => page.getByRole("dialog", { name: "Model" });

type Started = { harness: string; model?: string; effort?: string };
/** Keeps what each agent.start named. */
const record = (page: Page) =>
  page.evaluate(() => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    const starts: Started[] = [];
    Object.assign(window, { starts });
    store.askRequest = (message) => {
      if (message.t === "agent.start")
        starts.push({
          harness: message.harness,
          ...(message.model ? { model: message.model } : {}),
          ...(message.effort ? { effort: message.effort } : {}),
        });
      return ask(message);
    };
  });
const starts = (page: Page) =>
  page.evaluate(() => (window as unknown as { starts: Started[] }).starts);

/** New agent, with Claude Code and Codex reported and both boxes holding them. */
async function newAgent(page: Page, list = both) {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await offer(page, [claude, codex]);
  await boxes(page, list);
  await record(page);
  // The places are those there are when the screen opens.
  await page.getByRole("button", { name: "New agent", exact: true }).click();
  await place(page, "Host ·").click();
  await expect(harness(page)).toBeVisible();
}
/** Where the rows and the message lie: a tap must not move them. */
const lie = async (page: Page) => [
  await place(page, "Host ·").boundingBox(),
  await place(page, "Box web").boundingBox(),
  (await field(page).boundingBox())!.y,
];

test("New box leaves out a harness offered only on Host", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await offer(page, [claude, codex]);
  await page.getByRole("button", { name: "New box" }).click();
  const sheet = page.getByRole("dialog", { name: "New box" });
  await expect(sheet).toContainText(
    "Your Claude Code login is copied in, if Host has one.",
  );
  await expect(sheet).not.toContainText("Codex");
  await expect(sheet.getByRole("checkbox")).toHaveCount(0);
});

test("New box ticks what the newest box has, and without a box the first harness", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await offer(page, [claude, { ...codex, places: ["host", "box"] }, agy]);
  await page.getByRole("button", { name: "New box" }).click();
  const sheet = page.getByRole("dialog", { name: "New box" });
  const ticks = async (...on: string[]) => {
    for (const name of ["Claude Code", "Codex"])
      await expect(sheet.getByRole("checkbox", { name })).toBeChecked({
        checked: on.includes(name),
      });
    await expect(sheet.getByRole("checkbox")).toHaveCount(2);
    if (on.length)
      await expect(sheet).toContainText(
        `Your ${on.join(" and ")} ${on.length > 1 ? "logins are copied in, where Host has them" : "login is copied in, if Host has one"}.`,
      );
    else await expect(sheet).not.toContainText("copied in");
  };
  await ticks("Claude Code");
  const named = (label: string, ...has: string[]) => ({
    ...web(...has),
    box: `b-${label}`,
    label,
  });
  const reopen = async () => {
    await sheet.getByRole("button", { name: "Close dialog" }).click();
    await page.getByRole("button", { name: "New box" }).click();
  };
  await boxes(page, [named("one", "claude", "codex")]);
  await ticks("Claude Code");
  await reopen();
  await ticks("Claude Code", "Codex");
  await boxes(page, [named("two", "codex", "agy")]);
  await ticks("Claude Code", "Codex");
  await reopen();
  await ticks("Codex");
  // Nothing of the newest one's can be had.
  await boxes(page, [named("three", "agy")]);
  await reopen();
  await ticks("Claude Code");
  await sheet.getByRole("checkbox", { name: "Claude Code" }).uncheck();
  await ticks();
  await sheet.getByLabel("Name").fill("four");
  await expect(
    sheet.getByRole("button", { name: "Create box" }),
  ).toBeDisabled();
});

test("a saved Create names every login even after the hub changes its offers", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await offer(page, [claude, codex]);
  await page.evaluate(() => {
    window.__mockHub!.holdBoxRequests(true);
    const { model } = document.querySelector<HubFileView>("hub-file-view")!;
    model.boxCreate.restore({
      key: "before",
      label: "work",
      harnesses: ["claude", "codex"],
    });
    void model.boxCreate.send(model);
  });
  await page.getByRole("button", { name: "New box" }).click();
  const sheet = page.getByRole("dialog", { name: "New box" });
  await expect(sheet.getByLabel("Name")).toBeDisabled();
  await expect(sheet).toContainText(
    "Your Claude Code and Codex logins are copied in, where Host has them. Your agents on Host may get logged out.",
  );
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(sheet.getByRole("alert")).toContainText("Codex");
  await expect(sheet).toContainText(
    "Your Claude Code login is copied in, if Host has one.",
  );
  await expect(sheet.getByLabel("Name")).toBeEnabled();
});

test("a lost file keeps the places still with a folder warning for every harness", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 640 });
  const all = ["claude", "codex", "agy"];
  const list = [host(...all), web(...all)];
  await newAgent(page, list);
  await offer(
    page,
    [claude, codex, agy].map((h) => ({ ...h, folderPrograms: true })),
  );
  await boxes(page, list);
  await expect(screen(page).locator(".host-note > span:visible")).toContainText(
    "Only use folders you trust",
  );
  await screen(page)
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles({
      name: "notes.md",
      mimeType: "text/markdown",
      buffer: Buffer.from("# Notes\n"),
    });
  const chip = screen(page).getByTestId("file-chip");
  await expect(chip).toContainText("8 B");
  await field(page).fill("Read this.");
  const before = await lie(page);
  await page.evaluate(() => window.__mockHub!.loseBlobs());
  await start(page).click();
  await expect(chip).toContainText("Not uploaded · attach it again");
  expect(await lie(page)).toEqual(before);
  await place(page, "Host ·").click();
  await expect(screen(page).getByRole("alert")).toHaveCount(0);
  expect(await lie(page)).toEqual(before);
});

test("the harness refusal comes before Start box, files and the box description", async ({
  page,
}) => {
  const work = { ...web("claude"), label: "work" };
  await newAgent(page, [
    host("claude", "codex"),
    { ...work, phase: "stopped" },
  ]);
  await screen(page)
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles({
      name: "notes.md",
      mimeType: "text/markdown",
      buffer: Buffer.from("# Notes"),
    });
  await harness(page).selectOption("Codex");
  await place(page, "Box work").click();
  const power = screen(page).getByRole("button", { name: "Start box" });
  await expect(refusal(page)).toHaveText(
    "noclip can't run Codex in boxes yet. Pick Host or Claude Code.",
  );
  await expect(power).toBeHidden();
  await expect(screen(page).getByTestId("start-why")).toHaveText("");
  await boxes(page, [work]);
  await expect(screen(page).getByText("its own files")).toBeHidden();
  await expect(refusal(page)).toBeVisible();
  await boxes(page, [{ ...work, phase: "stopped" }]);
  await harness(page).selectOption("Claude Code");
  await expect(power).toBeVisible();
  await expect(refusal(page)).toBeHidden();
});

for (const size of [
  { name: "phone", width: 360, height: 700 },
  { name: "desk", width: 1280, height: 800 },
])
  test.describe(`New agent on a ${size.name}`, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("Codex has no model to pick, and Claude Code's pick stays", async ({
      page,
    }) => {
      await newAgent(page);
      await model(page).click();
      await picker(page).getByRole("button", { name: "Large 2.0" }).click();
      await page.keyboard.press("Escape");
      await harness(page).selectOption("Codex");
      await expect(asSet(page)).toHaveText("Model as set in Codex");
      await expect(model(page)).toHaveCount(0);
      await harness(page).selectOption("Claude Code");
      await expect(model(page)).toContainText("Large 2.0");
      await expect(asSet(page)).toHaveCount(0);
      await harness(page).selectOption("Codex");
      await field(page).fill("/model");
      await start(page).click();
      await expect.poll(() => starts(page)).toEqual([{ harness: "codex" }]);
      await expect(picker(page)).toHaveCount(0);
    });

    test("a box that can't start Codex keeps it picked and starts nothing", async ({
      page,
    }) => {
      await newAgent(page);
      await harness(page).selectOption("Codex");
      await field(page).fill("Fix the login bug");
      await expect(start(page)).toBeEnabled();
      await expect(refusal(page)).toHaveText("");
      const before = await lie(page);
      await place(page, "Box web").click();
      await expect(refusal(page)).toHaveText(
        "noclip can't run Codex in boxes yet. Pick Host or Claude Code.",
      );
      await expect(start(page)).toBeDisabled();
      await expect(harness(page)).toHaveValue("Codex");
      await field(page).press("Control+Enter");
      expect(await lie(page)).toEqual(before);
      await harness(page).selectOption("Claude Code");
      await expect(refusal(page)).toHaveText("");
      await expect(start(page)).toBeEnabled();
      await harness(page).selectOption("Codex");
      await place(page, "Host ·").click();
      await expect(refusal(page)).toHaveText("");
      expect(await lie(page)).toEqual(before);
      expect(await starts(page)).toEqual([]);
    });

    test("Start box and a harness refusal share a place without moving the rows", async ({
      page,
    }) => {
      await newAgent(page, [
        host("claude", "codex"),
        { ...web("claude"), phase: "stopped" },
      ]);
      const before = await lie(page);
      await place(page, "Box web").click();
      const power = screen(page).getByRole("button", { name: "Start box" });
      await expect(power).toBeVisible();
      expect(await lie(page)).toEqual(before);
      await harness(page).selectOption("Codex");
      await expect(power).toBeHidden();
      await expect(refusal(page)).toBeVisible();
      expect(await lie(page)).toEqual(before);
    });

    test("a place without the picked harness says what would work", async ({
      page,
    }) => {
      await newAgent(page);
      await harness(page).selectOption("Codex");
      await field(page).fill("Fix the login bug");
      await boxes(page, [host("claude"), web("claude", "codex")]);
      await expect(refusal(page)).toHaveText(
        "Host doesn't have Codex. Pick Claude Code.",
      );
      await expect(harness(page)).toHaveValue("Codex");
      await expect(start(page)).toBeDisabled();
      await boxes(page, [host("claude", "codex"), web()]);
      await expect(refusal(page)).toHaveText("");
      await expect(asSet(page)).toBeVisible();
      const before = await lie(page);
      await place(page, "Box web").click();
      await expect(refusal(page)).toHaveText(
        "No agent can be started here. Pick another place.",
      );
      await expect(start(page)).toBeDisabled();
      // No model where nothing starts, and leaving it out moves nothing.
      await expect(asSet(page)).toHaveCount(0);
      await expect(model(page)).toHaveCount(0);
      expect(await lie(page)).toEqual(before);
    });

    test("a harness that runs what's in the folder says so for Host, and nothing moves", async ({
      page,
    }) => {
      const said = screen(page).locator(".host-note > span:visible");
      const can = "Host. It can do anything you can, without asking.";
      const runs = `${can} Only use folders you trust: their files can run commands and send your messages and login elsewhere.`;
      const all = ["claude", "codex", "agy"];
      const list = [host(...all), web(...all)];
      const reports = async (own: BoxHarness) => {
        await offer(page, [claude, codex, own]);
        await boxes(page, list);
      };
      await newAgent(page, list);
      await reports(agy);
      await expect(said).toHaveText(runs);
      const before = await lie(page);
      for (const [name, words] of [
        ["Antigravity", runs],
        ["Codex", runs],
        ["Claude Code", runs],
        ["Antigravity", runs],
      ] as const) {
        await harness(page).selectOption(name);
        await expect(said).toHaveText(words);
        expect(await lie(page)).toEqual(before);
      }
      // It is all on the screen, and over nothing.
      const note = (await said.boundingBox())!;
      const typed = (await field(page).boundingBox())!;
      expect(note.y + note.height).toBeLessThanOrEqual(typed.y);
      // In a box it says only why nothing starts there, or what the box can reach.
      await place(page, "Box web").click();
      await expect(said).not.toContainText("trust");
      expect(await lie(page)).toEqual(before);
      await reports({ ...agy, places: ["host", "box"] });
      await expect(said).toHaveText(
        "Box web. It has its own files and can use the internet.",
      );
      // A hub that doesn't say it.
      await place(page, "Host ·").click();
      await expect(said).toHaveText(runs);
      const { folderPrograms: _, ...silent } = agy;
      await reports(silent);
      await expect(said).toHaveText(can);
    });

    test("with nothing to start, it says so", async ({ page }) => {
      await newAgent(page);
      await field(page).fill("Fix the login bug");
      await offer(page, [
        { kind: "claude", name: "Claude Code", agents: false },
        { kind: "codex", name: "Codex", agents: false },
      ]);
      await boxes(page, both);
      await expect(refusal(page)).toHaveText("No agent can be started now.");
      // The words about Host would lie over them.
      await expect(screen(page).locator(".host-note b:visible")).toHaveCount(0);
      await expect(start(page)).toBeDisabled();
      await expect(harness(page)).toHaveCount(0);
      await expect(model(page)).toHaveCount(0);
      await expect(asSet(page)).toHaveCount(0);
    });

    test("a command of Claude Code is a message for Codex, files and all", async ({
      page,
    }) => {
      await newAgent(page);
      await screen(page)
        .locator('[data-testid="attach"] + input[type=file]')
        .setInputFiles({
          name: "notes.md",
          mimeType: "text/markdown",
          buffer: Buffer.from("# Notes\n"),
        });
      await field(page).fill("/compact");
      const why = screen(page).getByTestId("start-why");
      await expect(why).not.toHaveText("");
      await expect(start(page)).toBeDisabled();
      await harness(page).selectOption("Codex");
      await expect(why).toHaveText("");
      await expect(start(page)).toBeEnabled();
    });
  });

// A start that can name a model and effort, from the lists the box has for each harness.
const namesModels: BoxHarness = { ...codex, models: true, asSet: true };
const own = [
  { value: "gpt-a", name: "GPT A", efforts: ["low", "high"] },
  { value: "gpt-b", name: "GPT B" },
  {
    value: "gpt-c",
    name: "GPT C",
    efforts: ["low", "medium", "high"],
    defaultEffort: "medium",
  },
  {
    value: "gpt-d",
    name: "GPT D",
    efforts: ["low", "high"],
    defaultEffort: "low",
  },
];
const listed = (modelsOf: Box["modelsOf"]): Box => ({
  box: "host",
  label: "Host",
  kind: "host",
  harnesses: ["claude", "codex"],
  phase: "running",
  modelsOf: modelsOf!,
});
const row = (page: Page, name: string) =>
  picker(page).getByRole("button", { name });
const close = (page: Page) => page.keyboard.press("Escape");

for (const size of [
  { name: "phone", width: 360, height: 700 },
  { name: "desk", width: 1280, height: 800 },
])
  test.describe(`a model for Codex on a ${size.name}`, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("its first row says where it's set, and names nothing", async ({
      page,
    }) => {
      await newAgent(page);
      await offer(page, [claude, namesModels]);
      await boxes(page, [
        listed({ claude: models, codex: own }),
        web("claude", "codex"),
      ]);
      // The words on the button take no more room than a model's name: nothing moves.
      const before = await lie(page);
      await harness(page).selectOption("Codex");
      await expect(model(page)).toHaveText("Model as set in Codex");
      await expect(asSet(page)).toHaveCount(0);
      expect(await lie(page)).toEqual(before);
      // The choice is as wide as its word, and wide enough for a finger.
      const { width } = (await harness(page).boundingBox())!;
      expect(width).toBeGreaterThanOrEqual(44);
      expect(width).toBeLessThan(100);
      // Nothing of the button's two lines is cut away at it.
      await expect(model(page)).toHaveCSS("overflow", "visible");
      await place(page, "Box web").click();
      await expect(refusal(page)).not.toHaveText("");
      expect(await lie(page)).toEqual(before);
      await place(page, "Host ·").click();
      await model(page).click();
      const first = picker(page).locator(".model-list button").first();
      await expect(first).toHaveText("Model as set in Codex");
      await expect(first).toHaveAttribute("aria-pressed", "true");
      await expect(picker(page)).not.toContainText("Usual model");
      await expect(row(page, "Large 2.0")).toHaveCount(0);
      // No effort without a model.
      await expect(row(page, "high")).toHaveCount(0);
      await close(page);
      await field(page).fill("Fix the login bug");
      await start(page).click();
      await expect.poll(() => starts(page)).toEqual([{ harness: "codex" }]);
    });

    test("each harness keeps its own pick, and a start names only its own", async ({
      page,
    }) => {
      await newAgent(page);
      await offer(page, [claude, namesModels]);
      await boxes(page, [listed({ claude: models, codex: own })]);
      await model(page).click();
      await row(page, "Large 2.0").click();
      await close(page);
      await harness(page).selectOption("Codex");
      await expect(model(page)).toHaveText("Model as set in Codex");
      await field(page).fill("/model");
      await field(page).press("Control+Enter");
      await row(page, "GPT A").click();
      await row(page, "high").click();
      await close(page);
      await expect(model(page)).toContainText("GPT A");
      await harness(page).selectOption("Claude Code");
      await expect(model(page)).toHaveText("Large 2.0");
      await harness(page).selectOption("Codex");
      await field(page).fill("Fix the login bug");
      await start(page).click();
      await expect
        .poll(() => starts(page))
        .toEqual([{ harness: "codex", model: "gpt-a", effort: "high" }]);
    });

    test("a model without a picked effort shows its own default", async ({
      page,
    }) => {
      const pressed = picker(page).locator(".effort-list [aria-pressed=true]");
      await newAgent(page);
      await offer(page, [claude, namesModels]);
      await boxes(page, [listed({ claude: models, codex: own })]);
      await harness(page).selectOption("Codex");
      await model(page).click();
      await row(page, "GPT C").click();
      await expect(pressed).toHaveText("medium");
      await expect(model(page)).toHaveText("GPT C · medium");
      // Each has its own, and a pick goes along to another. The sheet has grown, and this row may
      // lie where the last one was: a click there this soon is a double click (lit/press-guard.ts).
      await page.waitForTimeout(600);
      await row(page, "GPT D").click();
      await expect(pressed).toHaveText("low");
      await row(page, "high").click();
      await row(page, "GPT C").click();
      await expect(pressed).toHaveText("high");
      // Pressed again, it's as the model has it.
      await row(page, "high").click();
      await expect(pressed).toHaveText("medium");
      await row(page, "medium").click();
      await expect(pressed).toHaveText("medium");
      // One that lists no default has none marked.
      await row(page, "GPT A").click();
      await expect(row(page, "low")).toBeVisible();
      await expect(pressed).toHaveCount(0);
      await row(page, "GPT C").click();
      await close(page);
      await field(page).fill("Fix the login bug");
      await start(page).click();
      await expect
        .poll(() => starts(page))
        .toEqual([{ harness: "codex", model: "gpt-c" }]);
    });

    test("a long name with nowhere to break stays clear of Start", async ({
      page,
    }) => {
      const name = "a_model_named_by_its_id_with_no_place_in_it_to_break";
      await newAgent(page);
      await offer(page, [claude, namesModels]);
      await boxes(page, [listed({ codex: [{ value: "long", name }] })]);
      await harness(page).selectOption("Codex");
      await model(page).click();
      await row(page, name).click();
      await close(page);
      await expect(model(page)).toHaveText(name);
      // Where its words are drawn, which may be outside the button.
      const right = await model(page).evaluate((button) => {
        const words = document.createRange();
        words.selectNodeContents(button);
        return words.getBoundingClientRect().right;
      });
      expect(right).toBeLessThanOrEqual((await start(page).boundingBox())!.x);
    });

    test("without a list of its own the button is there, and its first row", async ({
      page,
    }) => {
      await newAgent(page);
      await offer(page, [claude, namesModels]);
      await boxes(page, [listed({ claude: models })]);
      await page.evaluate(() => window.__mockHub!.failNextBox("no_models"));
      await harness(page).selectOption("Codex");
      await expect(asSet(page)).toHaveCount(0);
      await expect(model(page)).toHaveText("Model as set in Codex");
      await model(page).click();
      await expect(picker(page).locator(".model-list button")).toHaveText(
        "Model as set in Codex",
      );
      await close(page);
      await field(page).fill("Fix the login bug");
      await start(page).click();
      await expect.poll(() => starts(page)).toEqual([{ harness: "codex" }]);
    });
  });

// What a hub from before the report says, as one does after going back a version.
const olderClaude: BoxHarness = {
  kind: "claude",
  name: "Claude Code",
  agents: true,
  modes: ["bypassPermissions"],
};
for (const [which, told] of [
  [
    "can't start it",
    [olderClaude, { kind: "codex", name: "Codex", agents: false }],
  ],
  ["doesn't list it", [olderClaude]],
] as const)
  test(`no other harness takes the picked one's place where an older hub ${which}`, async ({
    page,
  }) => {
    await newAgent(page);
    await harness(page).selectOption("Codex");
    await field(page).fill("Fix the login bug");
    await offer(page, [...told]);
    await boxes(page, both);
    await expect(refusal(page)).toHaveText(
      "noclip can't run Codex now. Pick Claude Code.",
    );
    await expect(harness(page)).toHaveValue("Codex");
    await expect(start(page)).toBeDisabled();
    await field(page).press("Control+Enter");
    expect(await starts(page)).toEqual([]);
    await harness(page).selectOption("Claude Code");
    await expect(refusal(page)).toHaveText("");
    await expect(model(page)).toBeVisible();
    await start(page).click();
    await expect.poll(() => starts(page)).toEqual([{ harness: "claude" }]);
  });

/** The one agent of a box, working, as Codex runs it. */
async function codexAgent(page: Page) {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await offer(page, [claude, { ...codex, places: ["host", "box"] }]);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      kind: "codex",
      harnessName: "Codex",
    }),
  );
}

for (const size of [
  { name: "phone", width: 390, height: 844 },
  { name: "desk", width: 1440, height: 900 },
])
  test.describe(`a Codex conversation on a ${size.name}`, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("messages go in after the turn, and only the first says how to hurry", async ({
      page,
    }) => {
      await codexAgent(page);
      const input = page.getByTestId("composer-input");
      const send = page.getByTestId("composer-send");
      const hint = page.locator("#composer-hint");
      await input.fill("Then the README.");
      await expect(hint).toHaveText("goes in after this turn");
      await send.click();
      await input.fill("And the changelog.");
      await send.click();
      const waiting = page.getByTestId("pending-message");
      await expect(waiting).toHaveCount(2);
      await expect(waiting.first()).toContainText(
        "Waiting · goes in after this turn, or when you press Stop",
      );
      // Where it takes two lines, both end under the message.
      await expect(waiting.first().locator(".msg-meta")).toHaveCSS(
        "text-align",
        "right",
      );
      await expect(waiting.last()).toContainText("Waiting");
      await expect(waiting.last()).not.toContainText("after this turn");
    });

    test("no word after a slash is a command", async ({ page }) => {
      await codexAgent(page);
      const input = page.getByTestId("composer-input");
      const hint = page.locator("#composer-hint");
      await input.fill("/compact");
      await expect(hint).toHaveText(
        "noclip can't run Codex's commands yet. This goes as a message.",
      );
      await expect(page.getByTestId("composer-send")).toBeEnabled();
      // noclip's name is written small.
      expect(
        await hint.evaluate(
          (p) => getComputedStyle(p, "::first-letter").textTransform,
        ),
      ).toBe("none");
      await expect(page.getByRole("listbox")).toHaveCount(0);
      await input.fill("/home/me/notes.md is out of date");
      await expect(hint).toHaveText("goes in after this turn");
    });
  });

/** A host agent of this harness, at rest. */
async function hostAgent(page: Page, list: BoxHarness[], sessionId?: string) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await offer(page, list);
  await page.evaluate(
    (sessionId) =>
      window.__mockHub!.boxScene("a-2-idle", {
        kind: "codex",
        harnessName: "Codex",
        cwd: "~/s",
        sessionId,
      }),
    sessionId ?? "",
  );
  await page.getByRole("button", { name: "More", exact: true }).click();
}

test("Continue in a terminal writes the command the hub reports", async ({
  page,
}) => {
  await hostAgent(page, [claude, codex], "0199c2f4-5e1a");
  await page.getByRole("button", { name: "Continue in a terminal…" }).click();
  const sheet = page.getByRole("dialog", { name: "Continue in a terminal" });
  await sheet.getByRole("button", { name: "Stop agent" }).click();
  await expect(sheet.locator("code")).toHaveText(
    "cd ~/s && codex resume 0199c2f4-5e1a",
  );
});

test("a harness without a command for a terminal has no item for it", async ({
  page,
}) => {
  const { terminal, ...without } = codex;
  await hostAgent(page, [claude, without], "0199c2f4-5e1a");
  await expect(page.getByRole("button", { name: "Stop agent…" })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Continue in a terminal…" }),
  ).toHaveCount(0);
});

for (const [when, session, words] of [
  [
    "something was said",
    "0199c2f4-5e1a",
    "Ends the agent. The conversation stays, and a message resumes it.",
  ],
  ["nothing was said", undefined, "Ends the agent. The conversation stays."],
] as const)
  test(`the Stop question where ${when}`, async ({ page }) => {
    await hostAgent(page, [claude, codex], session);
    await page.getByRole("button", { name: "Stop agent…" }).click();
    const dialog = page.getByRole("dialog", { name: "Stop agent" });
    await expect(dialog).toContainText(words);
    if (!session) await expect(dialog).not.toContainText("resume");
  });

for (const [place, term, scenario] of [
  ["host", "a-2-idle", "box-host-mixed"],
  ["b-scenario", "a-scenario", "box-agent-working"],
] as const)
  test(`Antigravity on ${place} keeps /clear in the field`, async ({
    page,
  }) => {
    const { harnesses } = JSON.parse(
      readFileSync(
        new URL("../shared/testdata/box-examples.json", import.meta.url),
        "utf8",
      ),
    );
    await page.goto(`/a/box:${place}/${term}?mock=1&scenario=${scenario}`);
    const input = page.getByTestId("composer-input");
    await expect(input).toBeVisible();
    await offer(page, harnesses);
    await page.evaluate((id) => {
      window.__mockHub!.boxScene(id, {
        kind: "agy",
        harnessName: "Antigravity",
      });
    }, term);
    for (const text of ["/clear", "/new", "/reset"]) {
      await input.fill(text);
      await expect(page.locator("#composer-hint")).toHaveText(
        `Antigravity's ${text} doesn't work in noclip yet. Start a new agent instead.`,
      );
      await expect(page.getByTestId("composer-send")).toBeDisabled();
      await input.press("Control+Enter");
      await expect(input).toHaveValue(text);
    }
    expect(
      await page.evaluate(() => window.__mockHub!.inspect().sends),
    ).toEqual([]);
  });
