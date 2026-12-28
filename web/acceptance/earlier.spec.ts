import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { LongControl } from "../shared/mock-long.ts";

/* "Load earlier messages", over a conversation of many pages that the mock answers slowly. The
 * newest page is "Question 1.x", the one before it "2.x", and so on back to the first. */
const host = "/a/box:host/a-6-working?mock=1&scenario=long-host";
const terminal = "/a/local/claude?mock=1&scenario=long-terminal";

const log = (page: Page) => page.getByTestId("transcript");
const button = (page: Page) =>
  page.getByRole("button", { name: "Load earlier messages" });
const loading = (page: Page) =>
  log(page)
    .getByRole("status")
    .filter({ hasText: "Loading earlier messages…" });
const count = (page: Page) => log(page).getAttribute("data-event-count");
const asked = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().earlierReads);
const long = (page: Page, control: LongControl) =>
  page.evaluate((control) => window.__mockHub!.setLong(control), control);
/** Presses the button without scrolling to it, as one does who has it in sight. */
const press = (page: Page, name = "Load earlier messages") =>
  page
    .getByRole("button", { name })
    .evaluate((button) => (button as HTMLButtonElement).click());

async function open(page: Page, url = host, control: LongControl = {}) {
  await page.goto(url);
  await expect(log(page)).toHaveAttribute("data-event-count", /[1-9]/);
  await long(page, { wait: 50, ...control });
  await page.waitForTimeout(100);
}

/** The first message on screen, and how far below the top of the transcript it is. */
const top = (page: Page) =>
  log(page).evaluate((log) => {
    const edge = log.getBoundingClientRect().top;
    for (const row of log.querySelectorAll("[data-event-id]")) {
      const words = /(Question|Answer) \d+\.\d+/.exec(row.textContent ?? "");
      const rect = row.getBoundingClientRect();
      if (words && rect.height && rect.top >= edge)
        return { words: words[0], offset: Math.round(rect.top - edge) };
    }
    return undefined;
  });
/** How far below the top of the transcript the row with these words is now. */
const offsetOf = (page: Page, words: string) =>
  log(page).evaluate((log, words) => {
    const edge = log.getBoundingClientRect().top;
    const row = [...log.querySelectorAll("[data-event-id]")].find((row) =>
      new RegExp(`${words.replace(".", "\\.")}\\b`).test(row.textContent ?? ""),
    );
    return row ? Math.round(row.getBoundingClientRect().top - edge) : NaN;
  }, words);

test("loading is said from the press until the page comes", async ({
  page,
}) => {
  await open(page, host, { hold: true });
  await expect(button(page)).toHaveCount(1);
  await press(page);
  await expect(loading(page)).toHaveCount(1);
  await expect(button(page)).toHaveCount(0);
  expect(await asked(page)).toBe(1);
  await long(page, { hold: false });
  await expect.poll(() => count(page)).toBe("40");
  await expect(loading(page)).toHaveCount(0);
  await expect(button(page)).toHaveCount(1);
});

for (const [url, code, words] of [
  [host, "box_failed", "The conversation couldn’t be read from Host."],
  [host, "box_unavailable", "Host can’t be read right now."],
  [
    terminal,
    "coordinator",
    "The conversation could not be loaded from this machine. Try again.",
  ],
] as const)
  test(`a refusal (${code}) is said at the button and can be tried again`, async ({
    page,
  }) => {
    await open(page, url, { refuse: code });
    await press(page);
    await expect(log(page).getByRole("alert")).toHaveText(
      `Couldn’t load earlier messages. ${words}`,
    );
    // Said once, there: no banner besides.
    await expect(page.getByText(words)).toHaveCount(1);
    await long(page, { refuse: "" });
    await press(page, "Try again");
    await expect.poll(() => count(page)).toBe("40");
    await expect(log(page).getByRole("alert")).toHaveCount(0);
    await expect(button(page)).toHaveCount(1);
  });

test("a new page says nothing of what was refused of the old one", async ({
  page,
}) => {
  await open(page, host, { refuse: "box_failed" });
  await press(page);
  await expect(log(page).getByRole("alert")).toHaveCount(1);
  await page.evaluate(() => {
    const { model } = document.querySelector("hub-transcript")!;
    window.__mockHub!.resetPage(model.page!.m, model.page!.key);
  });
  await expect(log(page).getByRole("alert")).toHaveCount(0);
  await expect(button(page)).toHaveCount(1);
});

test("the button goes at the first message, also for an empty page", async ({
  page,
}) => {
  await open(page, host, { pages: ["nothing", "talk"] });
  await press(page);
  await expect.poll(() => asked(page)).toBe(1);
  await expect(button(page)).toHaveCount(0);
  await expect(loading(page)).toHaveCount(0);
  expect(await count(page)).toBe("20");
});

test("pages of steps alone are read through, five in a row at most", async ({
  page,
}) => {
  await open(page, host, {
    pages: ["talk", ...Array<"steps">(6).fill("steps"), "talk"],
  });
  await press(page);
  await expect.poll(() => asked(page)).toBe(5);
  await expect(button(page)).toHaveCount(1);
  expect(await count(page)).toBe(String(20 + 5 * 16));
  await page.waitForTimeout(200);
  expect(await asked(page)).toBe(5);
  await press(page);
  // The last page of steps, and the one with messages.
  await expect.poll(() => count(page)).toBe(String(20 + 6 * 16 + 20));
  expect(await asked(page)).toBe(7);
  await expect(button(page)).toHaveCount(0);
});

test("offline, it says why there's no button", async ({ page }) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(
    log(page).getByText("Earlier messages load when you’re connected again."),
  ).toBeVisible();
  await expect(button(page)).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(button(page)).toHaveCount(1);
});

test("scrolling near the top reads by itself, and after a refusal only the button does", async ({
  page,
}) => {
  await open(page, host, { refuse: "box_failed" });
  // A scroll as the reader makes one. A wheel's glides on, and may read page after page.
  const scroll = async (top: number) => {
    await log(page).evaluate((log, top) => (log.scrollTop = top), top);
    await page.waitForTimeout(100);
  };
  await scroll(0);
  await expect.poll(() => asked(page)).toBe(1);
  await expect(log(page).getByRole("alert")).toHaveCount(1);
  await scroll(200);
  await scroll(0);
  expect(await asked(page)).toBe(1);
  await long(page, { refuse: "" });
  await press(page, "Try again");
  await expect.poll(() => count(page)).toBe("40");
  // From there, the next scroll up reads again, unasked.
  await scroll(0);
  // Two pages of steps, and the one with messages after them.
  await expect.poll(() => count(page)).toBe("92");
  expect(await asked(page)).toBe(5);
  // The page came in above: the reader isn't at the top of it.
  expect(await log(page).evaluate((log) => log.scrollTop)).toBeGreaterThan(500);
});

/** Reads three pages back and leaves the reader far up in them: the first message on screen. */
async function farUp(page: Page) {
  await open(page);
  for (const events of ["40", "92", "113"]) {
    await press(page);
    await expect.poll(() => count(page)).toBe(events);
  }
  await log(page).evaluate((log) => (log.scrollTop = 900));
  await page.waitForTimeout(200);
  return (await top(page))!;
}
const replace = (page: Page, joins: boolean) =>
  page.evaluate((joins) => {
    const { model } = document.querySelector("hub-transcript")!;
    const { m, key } = model.page!;
    // Something to see of the new page: a row the old one didn't have.
    window.__mockHub!.append(m, key, "Written meanwhile");
    window.__mockHub!.resetPage(m, key, {
      reason: "replaced",
      ...(joins ? { joins: true } : {}),
    });
  }, joins);

test("a page sent anew that joins keeps the older pages, and the reader's place", async ({
  page,
}) => {
  const before = await farUp(page);
  const reads = await asked(page);
  await replace(page, true);
  await expect.poll(() => count(page)).toBe("114");
  await page.waitForTimeout(300);
  expect(await count(page)).toBe("114");
  await expect
    .poll(() => offsetOf(page, before.words))
    .toBeCloseTo(before.offset, -0.5);
  // Nothing was read again for it, and the next page is the one before the oldest.
  expect(await asked(page)).toBe(reads);
  await press(page);
  await expect.poll(() => asked(page)).toBe(reads + 1);
  await expect.poll(() => count(page)).toBe("134");
});

test("a page sent anew that doesn't join replaces everything", async ({
  page,
}) => {
  await open(page);
  await press(page);
  await expect.poll(() => count(page)).toBe("40");
  await replace(page, false);
  await expect.poll(() => count(page)).toBe("21");
});

test("the end is still followed after Screen, when a word comes at once", async ({
  page,
}) => {
  await open(page, terminal);
  const view = (view: "screen" | "transcript") =>
    page.evaluate((view) => {
      const { model } = document.querySelector("hub-transcript")!;
      const { m, key } = model.page!;
      model.setView(view);
      window.__mockHub!.append(m, key, `Seen under ${view}`);
    }, view);
  const gap = () =>
    log(page).evaluate(
      (log) => log.scrollHeight - log.clientHeight - log.scrollTop,
    );
  await expect.poll(gap).toBeLessThanOrEqual(1);
  await view("screen");
  await expect(log(page)).toBeHidden();
  await page.waitForTimeout(100);
  // Back, and a word before the first frame.
  await view("transcript");
  await expect(page.getByText("Seen under transcript")).toBeInViewport();
  await page.waitForTimeout(100);
  expect(await gap()).toBeLessThanOrEqual(1);
});

test("the reader's place holds over Screen, when a word comes at once", async ({
  page,
}) => {
  await open(page, terminal);
  await log(page).evaluate(
    (log) => (log.scrollTop = log.scrollHeight - log.clientHeight - 300),
  );
  await page.waitForTimeout(100);
  const before = (await top(page))!;
  for (const view of ["screen", "transcript"] as const) {
    await page.evaluate((view) => {
      const { model } = document.querySelector("hub-transcript")!;
      const { m, key } = model.page!;
      model.setView(view);
      window.__mockHub!.append(m, key, `Seen under ${view}`);
    }, view);
    await page.waitForTimeout(100);
  }
  await expect
    .poll(() => offsetOf(page, before.words))
    .toBeCloseTo(before.offset, -0.5);
});

test("Back to a conversation left under Screen keeps the reader's place", async ({
  page,
}) => {
  await open(page, terminal);
  await log(page).evaluate(
    (log) => (log.scrollTop = log.scrollHeight - log.clientHeight - 300),
  );
  await page.waitForTimeout(100);
  const before = (await top(page))!;
  await page.evaluate(() => {
    const { model } = document.querySelector("hub-transcript")!;
    model.setView("screen");
  });
  await expect(log(page)).toBeHidden();
  await page.evaluate(() => {
    const app = document.querySelector("hub-app") as unknown as {
      navigate(path: string): void;
    };
    app.navigate("/a/local/codex");
  });
  await page.waitForTimeout(200);
  await page.goBack();
  await page.waitForTimeout(200);
  await page.evaluate(() => {
    const { model } = document.querySelector("hub-transcript")!;
    model.setView("transcript");
  });
  await expect
    .poll(() => offsetOf(page, before.words))
    .toBeCloseTo(before.offset, -0.5);
});

for (const [size, viewport] of [
  ["a desk", { width: 1106, height: 723 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test.describe(`at ${size}`, () => {
    test.use({ viewport });

    test("the reader's place holds back to the first message, while the agent writes", async ({
      page,
    }) => {
      test.setTimeout(60_000);
      await open(page);
      // Away from the end, and not so near the top that it reads by itself.
      await log(page).evaluate(
        (log) => (log.scrollTop = log.scrollHeight - log.clientHeight - 300),
      );
      await page.waitForTimeout(100);
      const before = (await top(page))!;
      let reads = 0;
      for (let written = 0; await button(page).count(); written++) {
        await long(page, { hold: true });
        await press(page);
        await expect(loading(page)).toHaveCount(1);
        await page.evaluate((written) => {
          const { model } = document.querySelector("hub-transcript")!;
          const { m, key } = model.page!;
          window.__mockHub!.append(m, key, `Meanwhile ${written}`);
        }, written);
        await long(page, { hold: false });
        await expect.poll(() => asked(page)).toBeGreaterThan(reads);
        await expect(loading(page)).toHaveCount(0);
        reads = await asked(page);
        await expect
          .poll(() => offsetOf(page, before.words))
          .toBeCloseTo(before.offset, -0.5);
      }
      // Two of the seven pages were steps alone, read without a press.
      expect(reads).toBe(7);
      await log(page).evaluate((log) => (log.scrollTop = 0));
      await expect(
        page.getByText("Question 7.1: what does this part do?"),
      ).toBeInViewport();
    });

    for (const from of ["the end", "the middle"])
      test(`a jump from ${from} to the first message stays when a word comes before it's told`, async ({
        page,
      }) => {
        // Long enough that only the rows in sight are built.
        await open(page, host, { pages: Array(12).fill("talk") });
        await page.evaluate(() => {
          const { m, key } =
            document.querySelector("hub-transcript")!.model.page!;
          window.__mockHub!.resetPage(m, key);
        });
        for (let pages = 2; pages <= 12; pages++) {
          await press(page);
          await expect.poll(() => count(page)).toBe(`${20 * pages}`);
        }
        await log(page).evaluate((log, end) => {
          log.scrollTop = end ? log.scrollHeight : log.scrollHeight / 2;
        }, from === "the end");
        await page.waitForTimeout(100);
        // The word is there before the next frame, which is what tells of the scroll.
        const at = await log(page).evaluate(async (log) => {
          const { m, key } =
            document.querySelector("hub-transcript")!.model.page!;
          log.scrollTop = 0;
          window.__mockHub!.append(m, key, "Meanwhile");
          for (let i = 0; i < 2; i++)
            await new Promise((done) => requestAnimationFrame(done));
          return log.scrollTop;
        });
        await expect.poll(() => count(page)).toBe("241");
        expect(at).toBe(0);
        await expect(
          page.getByText("Question 12.1: what does this part do?"),
        ).toBeInViewport();
      });

    test("a reader at the top of a page that begins with steps keeps their place", async ({
      page,
    }) => {
      // A terminal agent's events have no `uid`, and its group of steps takes the older ones.
      await open(page, terminal, {
        pages: ["talk", "unended", "midturn"],
        hold: true,
      });
      await page.evaluate(() => {
        const { model } = document.querySelector("hub-transcript")!;
        window.__mockHub!.resetPage(model.page!.m, model.page!.key);
      });
      await expect(page.getByText("All checks pass.")).toHaveCount(1);
      await log(page).evaluate((log) => (log.scrollTop = 0));
      await expect.poll(() => asked(page)).toBe(1);
      await page.waitForTimeout(100);
      const before = (await top(page))!;
      expect(before.words).toBe("Answer 1.0");
      await long(page, { hold: false });
      await expect(loading(page)).toHaveCount(0);
      await page.waitForTimeout(100);
      await expect
        .poll(() => offsetOf(page, before.words))
        .toBeCloseTo(before.offset, -0.5);
    });
  });
