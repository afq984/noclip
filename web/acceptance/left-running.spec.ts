import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// What an ended agent left running, said under its conversation and listed in a sheet over it
// (boxes.md). While the sheet is open, what is under the finger stays what it was.

const command = (n: number) => ({
  run: "j-scenario",
  pid: n,
  start: n,
  since: 0,
  command: `sleep ${n}`,
});

/** The line at the end of the conversation, and the sheet it opens. */
const list = (page: Page) => page.getByTestId("left-running");
const sheet = (page: Page) => page.getByTestId("left-sheet");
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
  page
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
        all = await place(
          sheet(page).getByRole("button", { name: "End all…" }),
        );
      await listed(page, 19, 20, 21);
      await expect(sheet(page)).toContainText(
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
      await expect(sheet(page)).toContainText("Ended");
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
      const button = sheet(page).getByRole("button", { name: "End all…" }),
        all = await place(button);
      await button.click();
      await expect(
        sheet(page).getByRole("button", { name: "Cancel" }),
      ).toBeInViewport();
      await expect(
        sheet(page).getByRole("button", { name: "End these 2", exact: true }),
      ).toBeInViewport();
      await settle(page);
      expect(await under(page, all)).not.toMatch(/^End/);
    });

    test("closed and opened again, it lists what has come since", async ({
      page,
    }) => {
      await open(page);
      await listed(page, 19, 20, 21);
      await expect(sheet(page)).toContainText("and 1 more");
      await sheet(page).page().getByLabel("Close dialog").click();
      await expect(sheet(page)).toHaveCount(0);
      await list(page)
        .getByRole("button", { name: "3 commands left running" })
        .click();
      await expect(end(page, 21)).toBeInViewport();
    });
  });
}

for (const size of [
  { width: 390, height: 844 },
  { width: 1150, height: 800 },
]) {
  test.describe(`the sheet, ${size.width}x${size.height}`, () => {
    test.use({ viewport: size });
    const card = (page: Page) => page.getByRole("dialog");
    async function opened(page: Page, ...ns: number[]) {
      await page.goto(
        "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
      );
      await expect(page.getByTestId("composer-input")).toBeVisible();
      await listed(page, ...ns);
      await list(page).getByRole("button", { name: "left running" }).click();
      await expect(sheet(page)).toBeVisible();
    }
    const scene = (page: Page, change: string) =>
      page.evaluate(
        (change) =>
          window.__mockHub!.boxScene(
            "a-scenario",
            change === "unknown"
              ? ({ left: undefined } as object)
              : { driver: { state: "live", run: "j-next" } },
          ),
        change,
      );

    test("is lower for exactly one command", async ({ page }) => {
      await opened(page, 19);
      const one = (await card(page).boundingBox())!.height;
      await page.getByLabel("Close dialog").click();
      await listed(page, 19, 20);
      await list(page).getByRole("button", { name: "left running" }).click();
      expect((await card(page).boundingBox())!.height).toBeGreaterThan(
        one + 100,
      );
    });

    test("stays, with its rows and nothing to press, while the hub can't tell", async ({
      page,
    }) => {
      await opened(page, 19, 20);
      const first = await place(end(page, 19));
      await scene(page, "unknown");
      await expect(end(page, 19)).toBeDisabled();
      await expect(
        sheet(page).getByRole("button", { name: "End all\u2026" }),
      ).toBeDisabled();
      await expect(sheet(page)).not.toContainText("Ended");
      await expect(list(page)).toHaveCount(0);
      await settle(page);
      expect(await under(page, first)).toBe("End sleep 19");
      await listed(page, 19, 20);
      await expect(end(page, 19)).toBeEnabled();
    });

    test("says why nothing can be ended, with every row and button where it was", async ({
      page,
    }) => {
      await opened(page, 19, 20, 21);
      await listed(page, 20, 21);
      await expect(sheet(page)).toContainText("Ended");
      await settle(page);
      const all = sheet(page).getByRole("button", { name: /^End (all|these)/ }),
        at = [await place(end(page, 20)), await place(all)];
      const stays = async (words: string) => {
        await expect(
          sheet(page).locator(".left-says > p:not(.left-unsaid)"),
        ).toHaveText(`The agent started these. ${words}`);
        await settle(page);
        expect((await place(end(page, 20))).y).toBe(at[0]!.y);
        expect((await place(all)).y).toBe(at[1]!.y);
      };
      const usual = "Something else may be using them by now.";
      await stays(usual);
      const muted = () =>
        end(page, 20).evaluate((b) => getComputedStyle(b).color);
      const on = await muted();
      await scene(page, "unknown");
      await stays("Can’t tell right now what’s still running.");
      // What had ended has, and no button takes it up again.
      await expect(end(page, 19)).toHaveCount(0);
      await expect(sheet(page)).toContainText("Ended");
      expect(await muted()).not.toBe(on);
      await page.evaluate(() => window.__mockHub!.online(false));
      await stays("Needs a live connection.");
      await page.evaluate(() => window.__mockHub!.online(true));
      await listed(page, 20, 21);
      await stays(usual);
      await page.evaluate(() => window.__mockHub!.online(false));
      await stays("Needs a live connection.");
    });

    test("says the folder of a pressed row's command, where the box sends it", async ({
      page,
    }) => {
      await opened(page, 19);
      await page.getByLabel("Close dialog").click();
      await page.evaluate(
        (commands) =>
          window.__mockHub!.boxScene("a-scenario", { left: { commands } }),
        ["/home/someone/shop", "/home/someone/blog", undefined].map(
          (folder, i) => ({
            ...command(i + 1),
            command: "npm run dev",
            ...(folder ? { folder } : {}),
          }),
        ),
      );
      await list(page).getByRole("button", { name: "left running" }).click();
      const rows = sheet(page).locator("li"),
        full = sheet(page).locator(".left-full");
      for (const [n, words] of [
        "npm run dev In /home/someone/shop Process 1",
        "npm run dev In /home/someone/blog Process 2",
        "npm run dev Process 3",
      ].entries()) {
        await rows.nth(n).getByRole("button", { name: "npm run dev" }).click();
        await expect(full).toHaveText(words);
      }
    });

    test("says only who started them once all have ended and the hub can't tell", async ({
      page,
    }) => {
      await opened(page, 19, 20);
      await listed(page);
      await expect(sheet(page)).toContainText("Ended");
      const said = sheet(page).locator(".left-says > p:not(.left-unsaid)"),
        row = sheet(page).locator("li").first();
      await settle(page);
      const at = await place(row);
      for (const hub of ["knows", "can't tell"]) {
        if (hub === "can't tell") await scene(page, "unknown");
        // Neither sentence after it shows.
        await expect
          .poll(() =>
            said.evaluate((p: HTMLElement) =>
              p.innerText.replace(/\s+/g, " ").trim(),
            ),
          )
          .toBe("The agent started these.");
        await settle(page);
        expect(await place(row)).toEqual(at);
      }
    });

    test("of a resumed agent says these are from before", async ({ page }) => {
      await opened(page, 19);
      await scene(page, "resumed");
      await expect(card(page)).toHaveAccessibleName(
        "Left running before Resume",
      );
      await expect(card(page).getByRole("heading")).toHaveText(
        "Left running before Resume",
      );
    });

    test("keeps its title and × in view over a long list", async ({ page }) => {
      await opened(page, ...Array.from({ length: 24 }, (_, i) => 19 + i));
      const title = card(page).getByRole("heading"),
        close = page.getByLabel("Close dialog");
      const at = [await place(title), await place(close)];
      await end(page, 42).scrollIntoViewIfNeeded();
      await settle(page);
      await expect(title).toBeInViewport({ ratio: 1 });
      expect((await place(title)).y).toBeCloseTo(at[0]!.y, 0);
      expect((await place(close)).y).toBeCloseTo(at[1]!.y, 0);
      await close.click();
      await expect(sheet(page)).toHaveCount(0);
    });

    test("shows a pressed row's command nearer to it than to the next", async ({
      page,
    }) => {
      await opened(page, 19, 20);
      const words = (n: number) =>
        sheet(page)
          .locator("li .task-words", { hasText: `sleep ${n}` })
          .boundingBox();
      await sheet(page).getByRole("button", { name: "sleep 19" }).click();
      const full = (await sheet(page).locator(".left-full").boundingBox())!;
      const own = (await words(19))!,
        next = (await words(20))!;
      expect(full.y - (own.y + own.height)).toBeLessThan(
        next.y - (full.y + full.height),
      );
    });
  });
}

// Nothing to scroll: what the conversation gains or loses moves all that is in it.
for (const size of [
  { width: 390, height: 844 },
  { width: 1150, height: 800 },
]) {
  test.describe(`short, ${size.width}x${size.height}`, () => {
    test.use({ viewport: size });

    test("a message and Working come and go, and every button stays", async ({
      page,
    }) => {
      await page.goto(
        "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
      );
      await expect(page.getByTestId("composer-input")).toBeVisible();
      await listed(page, 19, 20, 21);
      await list(page)
        .getByRole("button", { name: "3 commands left running" })
        .click();
      await expect(end(page, 21)).toBeInViewport();
      expect(
        await page
          .getByTestId("transcript")
          .evaluate((log) => log.scrollHeight - log.clientHeight),
      ).toBe(0);
      const at = [
        await place(end(page, 19)),
        await place(end(page, 20)),
        await place(end(page, 21)),
      ];
      const stays = async () => {
        await settle(page);
        for (const [i, p] of at.entries())
          expect(await under(page, p)).toBe(`End sleep ${19 + i}`);
      };
      const working = (status: "working" | "idle") =>
        page.evaluate(
          (status) =>
            window.__mockHub!.boxScene("a-scenario", {
              status,
              driver: {
                state: status === "working" ? "live" : "stopped",
                run: "j-scenario",
              },
            }),
          status,
        );
      await working("working");
      await expect(page.locator(".working-text")).toBeVisible();
      await stays();
      await page.evaluate(() =>
        window.__mockHub!.appendEvents("box:b-scenario", "claude/a-scenario", [
          { id: "900:0" as const, kind: "text" as const, text: "Said once." },
        ]),
      );
      await expect(page.getByText("Said once.")).toHaveCount(1);
      await stays();
      await working("idle");
      await expect(page.locator(".working-text")).toHaveCount(0);
      await stays();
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
      await expect(sheet(page)).toContainText(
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
    const rows = sheet(page).locator("li .task-row");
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
    await expect(sheet(page).locator(".left-full")).toContainText(long);
  });

  test("keeps the word that tells what an interpreter runs", async ({
    page,
  }) => {
    await page.goto(
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
    );
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-scenario", {
        driver: { state: "stopped", run: "j-scenario" },
        left: {
          commands: [
            "node /home/someone/src/app/node_modules/.bin/vite --port 5173",
            "node -r dotenv/config /srv/app.js",
            "2 together: node /a/b/node_modules/.bin/tsc, sleep 9",
          ].map((command, i) => ({
            run: "j-scenario",
            pid: i + 1,
            start: i + 1,
            since: 0,
            command,
          })),
        },
      }),
    );
    await list(page).getByRole("button", { name: "left running" }).click();
    await expect(sheet(page).locator("li code")).toHaveText([
      "node vite --port 5173",
      "node -r dotenv/config /srv/app.js",
      "2 together: node tsc, sleep 9",
    ]);
  });

  test("End all\u2026 at the foot of a long list shows its buttons whole, clear of where it stood", async ({
    page,
  }) => {
    await page.goto(
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
    );
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await listed(page, ...Array.from({ length: 12 }, (_, i) => 19 + i));
    await list(page)
      .getByRole("button", { name: "12 commands left running" })
      .click();
    const button = sheet(page).getByRole("button", { name: "End all\u2026" });
    await button.scrollIntoViewIfNeeded();
    await settle(page);
    const all = await place(button);
    await button.click();
    for (const name of ["Cancel", "End these 12"]) {
      const ask = sheet(page).getByRole("button", { name, exact: true });
      await expect(ask).toBeInViewport({ ratio: 1 });
      await settle(page);
      const box = (await ask.boundingBox())!;
      // To both its ends: nothing lies over it.
      for (const x of [box.x + 8, box.x + box.width - 8])
        expect(await under(page, { x, y: box.y + box.height - 2 })).toBe(name);
    }
    expect(await under(page, all)).not.toMatch(/^End/);
  });
});

// A shell loop changes what a command says, and the folder it says it in, with nobody touching
// anything.
for (const size of [
  { width: 320, height: 640 },
  { width: 390, height: 844 },
  { width: 1150, height: 800 },
]) {
  test.describe(`a pressed row, ${size.width}x${size.height}`, () => {
    test.use({ viewport: size });

    test("moves no button, whatever its command and folder turn into", async ({
      page,
    }) => {
      const long = (word: string) => `/home/someone/${`${word}/`.repeat(30)}`;
      const commands = [
        "sleep 1",
        `sh -c 'for p in ${"./internal/hub ".repeat(12)}; do go test "$p"; done'`,
        "go test ./internal/hub",
      ];
      const folders = [undefined, "/srv", long("packages"), long("p")];
      const say = (command: string, folder?: string, ns = [1, 2, 3]) =>
        page.evaluate(
          (commands) =>
            window.__mockHub!.boxScene("a-scenario", {
              driver: { state: "stopped", run: "j-scenario" },
              left: { commands },
            }),
          ns.map((pid) => ({
            run: "j-scenario",
            pid,
            start: pid,
            since: 0,
            ...(pid === 1
              ? { command, ...(folder ? { folder } : {}) }
              : { command: `sleep ${19 + pid}` }),
          })),
        );
      await page.goto(
        "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-suspended",
      );
      await expect(page.getByTestId("composer-input")).toBeVisible();
      await say(commands[0]!);
      await list(page).getByRole("button", { name: "left running" }).click();
      const dialog = page.getByRole("dialog");
      const rows = sheet(page).locator("li");
      await rows.first().locator(".left-command").click();
      const full = sheet(page).locator(".left-full");
      await expect(full).toContainText("sleep 1");
      /** Where each button is, by its row and words. */
      const buttons = async () => {
        await settle(page);
        return dialog.locator("button").evaluateAll((all) =>
          all.map((b) => {
            const row = [
              ...document.querySelectorAll(".left-list > li"),
            ].indexOf(b.closest("li")!);
            const { x, y, width, height } = b.getBoundingClientRect();
            const words = b.matches(".left-command")
              ? "command"
              : (b.getAttribute("aria-label") ?? b.textContent!.trim());
            return { at: `${row} ${words}`, x, y, width, height };
          }),
        );
      };
      const before = await buttons();
      expect(before.map((b) => b.at)).toContain("2 End");
      for (const command of commands)
        for (const folder of folders) {
          await say(command, folder);
          await expect(full).toContainText(command);
          expect(await buttons()).toEqual(before);
        }
      // One line of folder, cut at its start: the name at its end is in sight.
      await say(commands[1]!, `${long("packages")}last`);
      const path = full.locator(".left-folder-path");
      expect(
        await path.evaluate((el) => {
          const range = document.createRange();
          range.selectNodeContents(el.querySelector("code")!);
          const words = range.getBoundingClientRect(),
            box = el.getBoundingClientRect();
          return [
            words.left < box.left,
            words.right <= box.right + 1,
            el.scrollHeight <= el.clientHeight + 1,
          ];
        }),
      ).toEqual([true, true, true]);

      // A row whose command ended keeps the last that was said of it.
      await say(commands[2]!, "/srv");
      await say(commands[2]!, "/srv", [2, 3]);
      await expect(rows.first()).toContainText("Ended");
      await expect(full).toContainText(commands[2]!);
      await expect(full).toContainText("/srv");
      const after = before.filter((b) => b.at !== "0 End");
      expect(
        (await buttons()).filter((b) => !b.at.endsWith("command")),
      ).toEqual(after.filter((b) => !b.at.endsWith("command")));

      // Nor when an End that was pressed turns out not to have worked.
      await rows.nth(1).getByRole("button", { name: "End" }).click();
      await expect(rows.nth(1)).toContainText("Ending…");
      await page.evaluate(() => {
        const open = document.querySelector("hub-left-sheet")!;
        open.model.leftEnds.now = () => Date.now() + 20_000;
      });
      await say(commands[2]!, "/srv", [2, 3]);
      await expect(rows.nth(1)).toContainText("It didn’t end.");
      const last = (all: Awaited<ReturnType<typeof buttons>>) =>
        all.filter((b) => b.at.startsWith("2 ") || b.at.startsWith("-1 "));
      expect(last(await buttons())).toEqual(last(before));
      const again = (await rows.nth(1).getByText("Try again").boundingBox())!;
      const was = before.find((b) => b.at === "1 End")!;
      expect([again.y, again.x + again.width]).toEqual([
        was.y,
        was.x + was.width,
      ]);
    });
  });
}
