import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

/* An agent goes on with an empty conversation after Claude Code's /clear, and so does its page. */
const scenario = "?mock=1&scenario=box-host-mixed";
const idle = "a-2-idle",
  working = "a-6-working";

const field = (page: Page) => page.getByTestId("composer-input");
const line = (page: Page) => page.locator("#composer-hint");
const transcript = (page: Page) => page.getByTestId("transcript");
const cleared = (page: Page) => transcript(page).getByTestId("cleared");
const clear = (page: Page) =>
  page.evaluate((term) => window.__mockHub!.clear(term), idle);
const appends = (page: Page, key: string, text: string) =>
  page.evaluate(
    ({ key, text }) => window.__mockHub!.append("box:host", key, text),
    { key, text },
  );

for (const [size, viewport] of [
  ["a desk", { width: 1106, height: 723 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test.describe(`at ${size}`, () => {
    const phone = viewport.width === 390;
    test.use({ viewport, hasTouch: phone, isMobile: phone });

    test("the page is empty, keeps what's being written and leads to the one before", async ({
      page,
    }) => {
      await page.goto(`/a/box:host/${idle}${scenario}`);
      await expect(field(page)).toBeVisible();
      await appends(page, `claude/${idle}`, "Mend the login page");
      await expect(transcript(page)).toContainText("Mend the login page");
      await field(page).fill("then the");
      await page
        .locator('[data-testid="attach"] + input[type=file]')
        .setInputFiles({
          name: "notes.md",
          mimeType: "text/markdown",
          buffer: Buffer.from("# Notes\n"),
        });
      const chip = page.getByTestId("file-chip");
      await expect(chip).toContainText("notes.md8 B");

      await clear(page);
      await expect(cleared(page)).toHaveText(
        /^\s*Cleared( \d+ \w+( \d+)?,| at) \d\d:\d\d ·\s+Show earlier conversation\s*$/,
      );
      await expect(transcript(page)).not.toContainText("Mend the login page");
      await expect(transcript(page)).not.toContainText("/clear");
      await expect(page.locator(".load-earlier")).toHaveCount(0);
      await expect(field(page)).toHaveValue("then the");
      await expect(chip).toHaveCount(1);
      await expect(chip).toContainText("notes.md8 B");
      await appends(page, `claude/${idle}-2`, "Now the settings");
      await expect(transcript(page)).toContainText("Now the settings");
      // Further on it's a command of the user's own that has this name.
      await page.evaluate(
        (key) =>
          window.__mockHub!.appendEvents("box:host", key, [
            { id: "9:0", kind: "user", source: "command", text: "/clear mine" },
          ]),
        `claude/${idle}-2`,
      );
      await expect(transcript(page)).toContainText("/clear mine");
      await expect(cleared(page)).toHaveCount(1);

      await cleared(page).getByRole("button").click();
      await expect(page).toHaveURL(new RegExp(`/c/local/claude/${idle}\\b`));
      await expect(transcript(page)).toContainText("Mend the login page");
      await expect(transcript(page)).not.toContainText("Now the settings");
      await expect(cleared(page)).toHaveCount(0);
      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`/a/box:host/${idle}`));
      await expect(field(page)).toHaveValue("then the");
      await expect(cleared(page)).toBeVisible();
    });
  });

/** The keys of the drafts that have files, as stored. */
const trays = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<string[]>((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          const read = open.result
            .transaction("data")
            .objectStore("data")
            .get("boxFiles");
          read.onsuccess = () => resolve(Object.keys(read.result ?? {}));
        };
      }),
  );

test("what moves to the new conversation is stored there, for after a reload", async ({
  page,
}) => {
  await page.goto(`/a/box:host/${idle}${scenario}`);
  await field(page).fill("then the");
  await page
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles({
      name: "notes.md",
      mimeType: "text/markdown",
      buffer: Buffer.from("# Notes\n"),
    });
  const chip = page.getByTestId("file-chip");
  await expect(chip).toContainText("notes.md8 B");
  await expect.poll(() => trays(page)).toHaveLength(1);
  const [before] = await trays(page);
  await clear(page);
  await expect(cleared(page)).toBeVisible();
  await expect.poll(() => trays(page)).toEqual([`${before}-2`]);
  // The next run's hub has the agent in its new conversation from the start, so the app is told
  // of no move: it shows what is stored for that one.
  await page.addInitScript(() => {
    let hub: Window["__mockHub"];
    Object.defineProperty(window, "__mockHub", {
      configurable: true,
      get: () => hub,
      set: (made: NonNullable<Window["__mockHub"]>) => {
        hub = made;
        made.clear("a-2-idle");
      },
    });
  });
  await page.reload();
  await expect(cleared(page)).toBeVisible();
  await expect(chip).toContainText("notes.md8 B");
  await expect(field(page)).toHaveValue("then the");
});

test("one that waits for the turn's end says so", async ({ page }) => {
  await page.goto(`/a/box:host/${working}${scenario}`);
  await field(page).fill("/clear");
  await expect(line(page)).toHaveText("clears after this turn");
  await field(page).fill("/clearly");
  await expect(line(page)).toHaveText(
    "goes in at a safe point, without interrupting",
  );
  await field(page).fill("/clear login");
  await expect(line(page)).toHaveText("clears after this turn");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toContainText(
    "Waiting · clears after this turn",
  );
});

test("a message answered before it doesn't come back below the new conversation", async ({
  page,
}) => {
  await page.goto(`/a/box:host/${idle}${scenario}`);
  await expect(field(page)).toBeVisible();
  // Delivered, and the harness never said that it started on it.
  await page.evaluate(() => window.__mockHub!.failNextBox("waiting"));
  await field(page).fill("Alpha two.");
  await page.getByTestId("composer-send").click();
  await expect(transcript(page)).toContainText("Alpha two.");
  await expect(page.getByTestId("pending-message")).toHaveCount(0);
  await clear(page);
  await expect(cleared(page)).toBeVisible();
  await expect(transcript(page)).not.toContainText("Alpha two.");
  await expect(page.getByTestId("pending-message")).toHaveCount(0);
  // A later Stop cannot make the old conversation's echo visible again.
  await page.evaluate((term) => {
    const run =
      document.querySelector("hub-transcript")!.model.agent!.driver!.run;
    window.__mockHub!.patchAgent("box:host", term, {
      status: "unknown",
      driver: { run, state: "stopped", resume: true, userStopped: true },
    });
  }, idle);
  await page.waitForFunction(
    () =>
      document.querySelector("hub-transcript")!.model.agent?.driver
        ?.userStopped,
  );
  await expect(page.getByTestId("pending-message")).toHaveCount(0);
});

test("an answered message doesn't flash while the new conversation is on its way", async ({
  page,
}) => {
  await page.goto(`/a/box:host/${idle}${scenario}`);
  await expect(field(page)).toBeVisible();
  const pending = page.getByTestId("pending-message");
  const send = async (words: string) => {
    await field(page).fill(words);
    await page.getByTestId("composer-send").click();
  };
  // The conversation has it, and the harness hasn't said that it started on it.
  await page.evaluate(() => window.__mockHub!.failNextBox("waiting"));
  await send("Alpha two.");
  await expect(transcript(page)).toContainText("Alpha two.");
  await expect(pending).toHaveCount(0);
  // This one waits for the turn to end.
  await send("Gamma.");
  await expect(pending).toContainText("Waiting");
  // The agent is in its new conversation, and that one's page hasn't come.
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", true),
  );
  await clear(page);
  await page.waitForFunction(() =>
    document
      .querySelector("hub-transcript")!
      .model.agent?.conv?.key.endsWith("-2"),
  );
  await expect(transcript(page)).not.toContainText("Alpha two.");
  await expect(pending).toHaveCount(1);
  await expect(pending).toContainText("Gamma.");
  // Neither when the harness says so only now.
  await page.evaluate(() => {
    // What the hub pushes, which the app's own code alone takes.
    const model = document.querySelector("hub-transcript")!.model as any;
    const sent = model.boxSends.all.find(
      (m: { text: string }) => m.text === "Alpha two.",
    )!;
    model.receive({
      ...sent.state!,
      version: sent.state!.version + 100,
      receipt: ["acknowledged", "started"],
    });
  });
  await expect(transcript(page)).not.toContainText("Alpha two.");
  await expect(pending).toHaveCount(1);
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", false),
  );
  await expect(cleared(page)).toBeVisible();
  await expect(transcript(page)).not.toContainText("Alpha two.");
  await expect(pending).toContainText("Gamma.");
});

test("a subagent's page goes on over it, with the way back to its part before", async ({
  page,
}) => {
  const old = `claude/${idle}/a1`,
    now = `claude/${idle}-2/a1`;
  await page.clock.setFixedTime(new Date(2026, 5, 3, 12, 34));
  await page.goto(`/a/box:host/${idle}${scenario}`);
  await expect(field(page)).toBeVisible();
  await page.evaluate(
    ({ old, now }) => {
      const says = (text: string): TranscriptEvent[] => [
        { id: "1:0", kind: "text", text },
      ];
      const info = { type: "Explore", desc: "Check the links" };
      const at = Date.now() - 48 * 60 * 60_000;
      const hub = window.__mockHub!;
      hub.setSubagent(old, says("Reading the docs."), info);
      hub.setSubagent(now, says("Two are broken."), info, { at, before: old });
      hub.clear("a-2-idle");
    },
    { old, now },
  );
  await expect(cleared(page)).toBeVisible();
  await page.evaluate(
    (path) => document.querySelector("hub-transcript")!.model.navigate(path),
    `/c/local/${now}`,
  );
  await expect(transcript(page)).toContainText("Two are broken.");
  // Another day is said.
  await expect(cleared(page)).toHaveText(/^\s*Cleared 1 Jun, 12:34 ·/);
  const top = (await cleared(page).boundingBox())!;
  const said = (await transcript(page)
    .getByText("Two are broken.")
    .boundingBox())!;
  expect(top.y + top.height).toBeLessThanOrEqual(said.y);
  await cleared(page).getByRole("button").click();
  await expect(transcript(page)).toContainText("Reading the docs.");
  await expect(cleared(page)).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(new RegExp(now));
});

test("a subagent's page that is open goes on with it, if the subagent runs", async ({
  page,
}) => {
  const old = `claude/${idle}`;
  await page.goto(`/a/box:host/${idle}${scenario}`);
  await expect(field(page)).toBeVisible();
  await page.evaluate(
    ({ old, term }) => {
      const hub = window.__mockHub!;
      const info = { type: "Explore", desc: "Check the links" };
      for (const [key, text] of [
        [`${old}/a1`, "Reading the docs."],
        [`${old}-2/a2`, "All of it is read."],
        [`${old}-2/a1`, "Two are broken."],
      ] as const)
        hub.setSubagent(key, [{ id: "1:0", kind: "text", text }], info);
      hub.boxScene(term, {
        background: { agents: 1, tasks: [{ id: "a1", kind: "agent" }] },
      });
    },
    { old, term: idle },
  );
  const open = (key: string) =>
    page.evaluate((key) => {
      const { model } = document.querySelector("hub-transcript")!;
      model.navigate(`/c/local/${key}`);
      history.replaceState({ over: true }, "", location.href);
    }, key);
  await open(`${old}/a1`);
  await expect(transcript(page)).toContainText("Reading the docs.");
  await clear(page);
  await expect(page).toHaveURL(
    new RegExp(`/c/local/${old}-2/a1\\?.*scenario=box-host-mixed`),
  );
  await expect(transcript(page)).toContainText("Two are broken.");
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(new RegExp(`/a/box:host/${idle}`));
  await expect(cleared(page)).toBeVisible();

  // One that had ended stays where it was.
  await open(`${old}-2/a2`);
  await expect(transcript(page)).toContainText("All of it is read.");
  await clear(page);
  await page.goBack();
  await expect(cleared(page)).toBeVisible();
  await page.goForward();
  await expect(page).toHaveURL(new RegExp(`/c/local/${old}-2/a2`));
  await expect(transcript(page)).toContainText("All of it is read.");
});
