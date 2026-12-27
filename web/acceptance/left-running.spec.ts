import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// What an ended agent left running, listed under its conversation (boxes.md). While the list is
// open, what is under the finger stays what it was.

const command = (n: number) => ({
  run: "j-scenario",
  pid: n,
  start: n,
  since: 0,
  command: `sleep ${n}`,
});

const list = (page: Page) => page.getByTestId("left-running");
const listed = (page: Page, ...ns: number[]) =>
  page.evaluate(
    (commands) =>
      window.__mockHub!.boxScene("a-scenario", {
        driver: { state: "stopped", run: "j-scenario" },
        left: { commands },
      }),
    ns.map(command),
  );
/** More of the conversation, above the list. */
const grow = (page: Page, from: number) =>
  page.evaluate(
    (from) =>
      window.__mockHub!.appendEvents(
        "box:b-scenario",
        "claude/a-scenario",
        Array.from({ length: 12 }, (_, i) => ({
          id: `${from + i * 10}:0` as const,
          kind: "text" as const,
          text: `Said ${from + i}.`,
        })),
      ),
    from,
  );
const place = async (at: Locator) => {
  const box = (await at.boundingBox())!;
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};
const end = (page: Page, n: number) =>
  list(page)
    .locator(".task-row", { hasText: `sleep ${n}` })
    .getByRole("button", { name: "End", exact: true });
/** What a press at this point would land on: a button, by its row's words. */
const under = (page: Page, at: { x: number; y: number }) =>
  page.evaluate(({ x, y }) => {
    const button = document.elementFromPoint(x, y)?.closest("button");
    if (!button) return "no button";
    const row = button.closest("li");
    return `${button.textContent!.trim()} ${row?.querySelector("code")?.textContent ?? ""}`.trim();
  }, at);
async function open(page: Page) {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await grow(page, 1000);
  await expect(page.getByText("Said 1011.")).toBeVisible();
  await listed(page, 19, 20);
  await list(page)
    .getByRole("button", { name: "2 commands left running" })
    .click();
  await expect(end(page, 20)).toBeInViewport();
  // Scrolled, and at its end.
  await expect
    .poll(() =>
      page
        .getByTestId("transcript")
        .evaluate(
          (log) =>
            log.scrollTop > 0 &&
            log.scrollHeight - log.clientHeight - log.scrollTop <= 1,
        ),
    )
    .toBe(true);
}
const settle = (page: Page) =>
  page.evaluate(
    () =>
      new Promise((done) =>
        requestAnimationFrame(() =>
          requestAnimationFrame(() => setTimeout(done, 100)),
        ),
      ),
  );

for (const size of [
  { width: 390, height: 700 },
  { width: 1150, height: 600 },
]) {
  test.describe(`${size.width}x${size.height}`, () => {
    test.use({ viewport: size });

    test("a new command leaves every button where it was", async ({ page }) => {
      await open(page);
      const first = await place(end(page, 19)),
        second = await place(end(page, 20)),
        all = await place(list(page).getByRole("button", { name: "End all…" }));
      await listed(page, 19, 20, 21);
      await expect(list(page)).toContainText(
        "and 1 more. Close and reopen this list to see it.",
      );
      await settle(page);
      expect(await under(page, first)).toBe("End sleep 19");
      expect(await under(page, second)).toBe("End sleep 20");
      expect(await under(page, all)).toBe("End these 2…");
    });

    test("a command that ends by itself leaves the others where they were", async ({
      page,
    }) => {
      await open(page);
      const first = await place(end(page, 19)),
        second = await place(end(page, 20));
      await listed(page, 19);
      await expect(list(page)).toContainText("Ended");
      await settle(page);
      expect(await under(page, first)).toBe("End sleep 19");
      expect(await under(page, second)).toBe("no button");
    });

    test("the conversation that grows leaves the list where it was", async ({
      page,
    }) => {
      await open(page);
      const first = await place(end(page, 19)),
        second = await place(end(page, 20));
      await grow(page, 2000);
      await expect(page.getByText("Said 2011.")).toHaveCount(1);
      await settle(page);
      expect(await under(page, first)).toBe("End sleep 19");
      expect(await under(page, second)).toBe("End sleep 20");
    });

    test("End all… brings its question into sight, with no End all under a second press", async ({
      page,
    }) => {
      await open(page);
      const button = list(page).getByRole("button", { name: "End all…" }),
        all = await place(button);
      await button.click();
      await expect(
        list(page).getByRole("button", { name: "Cancel" }),
      ).toBeInViewport();
      await expect(
        list(page).getByRole("button", { name: "End these 2", exact: true }),
      ).toBeInViewport();
      await settle(page);
      expect(await under(page, all)).not.toMatch(/^End/);
    });

    test("so it does for one who has scrolled up", async ({ page }) => {
      await open(page);
      const log = page.getByTestId("transcript");
      await log.evaluate((log) => (log.scrollTop -= 40));
      await settle(page);
      const first = await place(end(page, 19));
      await grow(page, 2000);
      await expect(page.getByText("Said 2011.")).toHaveCount(1);
      await settle(page);
      expect(await under(page, first)).toBe("End sleep 19");
    });
  });
}

// End stands only in an opened list: a closed line comes, goes and counts, with nothing on it
// that a press could end.
for (const size of [
  { width: 390, height: 700 },
  { width: 1150, height: 600 },
]) {
  test.describe(`closed, ${size.width}x${size.height}`, () => {
    test.use({ viewport: size });
    const line = (page: Page, name: string) =>
      list(page).getByRole("button", { name });
    const ends = (page: Page) =>
      list(page).getByRole("button", { name: /^(End|Try again)/ });
    async function closed(page: Page, ...ns: number[]) {
      await page.goto(
        "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
      );
      await expect(page.getByTestId("composer-input")).toBeVisible();
      await grow(page, 1000);
      await listed(page, ...ns);
      await expect(list(page)).toBeInViewport();
    }

    test("one command has End only once opened, also when another takes its place", async ({
      page,
    }) => {
      await closed(page, 19);
      await expect(line(page, "1 command left running")).toBeVisible();
      await expect(ends(page)).toHaveCount(0);
      await listed(page, 20);
      await settle(page);
      await expect(ends(page)).toHaveCount(0);
      await line(page, "1 command left running").click();
      await expect(list(page)).toContainText(
        "Something else may be using it by now.",
      );
      await expect(end(page, 20)).toBeVisible();
    });

    test("two that shrink to one leave no End under the line's press", async ({
      page,
    }) => {
      await closed(page, 19, 20);
      const box = (await line(page, "2 commands left running").boundingBox())!;
      // Where a row's End stands: the line's right end.
      const right = { x: box.x + box.width - 24, y: box.y + box.height / 2 };
      await listed(page, 20);
      await expect(line(page, "1 command left running")).toBeVisible();
      await settle(page);
      expect(await under(page, right)).toContain("left running");
      await expect(ends(page)).toHaveCount(0);
    });
  });
}

test.describe("a phone's row", () => {
  test.use({
    viewport: { width: 390, height: 700 },
    hasTouch: true,
    isMobile: true,
  });

  test("says what End ends in two lines, without the program's folder, at the same height", async ({
    page,
  }) => {
    await page.goto(
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
    );
    await expect(page.getByTestId("composer-input")).toBeVisible();
    const long =
      "/home/someone/.cache/bazelisk/downloads/0123456789/bin/bazel test //web:acceptance_test --local_test_jobs=2";
    await page.evaluate(
      (long) =>
        window.__mockHub!.boxScene("a-scenario", {
          driver: { state: "stopped", run: "j-scenario" },
          left: {
            commands: [long, "sleep 20"].map((command, i) => ({
              run: "j-scenario",
              pid: i + 1,
              start: i + 1,
              since: 0,
              command,
            })),
          },
        }),
      long,
    );
    await list(page)
      .getByRole("button", { name: "2 commands left running" })
      .click();
    const rows = list(page).locator("li .task-row");
    await expect(rows.first().locator("code")).toHaveText(
      "bazel test //web:acceptance_test --local_test_jobs=2",
    );
    const [two, short] = [
      (await rows.nth(0).boundingBox())!,
      (await rows.nth(1).boundingBox())!,
    ];
    expect(two.height).toBe(short.height);
    expect(
      (await rows.first().locator(".task-words").boundingBox())!.height,
    ).toBe(32);
    await rows.first().getByRole("button").first().click();
    await expect(list(page).locator(".left-full")).toContainText(long);
  });

  test("End all\u2026 pressed at the foot shows its buttons whole, clear of all else", async ({
    page,
  }) => {
    await open(page);
    const button = list(page).getByRole("button", { name: "End all\u2026" });
    // Its button just shows above the foot, as for one who has scrolled up to it.
    await page
      .getByTestId("transcript")
      .evaluate((log) => (log.scrollTop -= 24));
    await settle(page);
    await button.click();
    await expect(page.getByTestId("jump-latest")).toHaveCount(0);
    for (const name of ["Cancel", "End these 2"]) {
      const ask = list(page).getByRole("button", { name, exact: true });
      await expect(ask).toBeInViewport({ ratio: 1 });
      await settle(page);
      const box = (await ask.boundingBox())!;
      // To both its ends: nothing lies over it.
      for (const x of [box.x + 8, box.x + box.width - 8])
        expect(await under(page, { x, y: box.y + box.height - 2 })).toBe(name);
    }
  });
});
