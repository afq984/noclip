import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";
import type { Box, TranscriptEvent } from "../shared/protocol.ts";

// Codex's commands in the "/" menu and in the conversation, of the mock hub's Codex agents.
const term = "a-2-idle",
  key = `claude/${term}`;
const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const line = (page: Page) => page.locator("#composer-hint");
const menu = (page: Page) => page.getByRole("listbox", { name: "Commands" });
const pending = (page: Page) => page.getByTestId("pending-message");
const transcript = (page: Page) => page.getByTestId("transcript");
const sent = (page: Page) =>
  page.evaluate(() =>
    window
      .__mockHub!.inspect()
      .sends.map((s) => (s.request.payload as { text: string }).text),
  );
const patch = (page: Page, patch: object) =>
  page.evaluate(({ term, patch }) => window.__mockHub!.boxScene(term, patch), {
    term,
    patch,
  });

async function open(page: Page) {
  await page.goto(`/a/box:host/${term}?mock=1&scenario=box-host-mixed`);
  await expect(field(page)).toBeVisible();
  await patch(page, { kind: "codex", harnessName: "Codex" });
  await page.evaluate(
    ({ key }) =>
      window.__mockHub!.append(
        "box:host",
        key,
        "Move the settings into their own file.",
      ),
    { key },
  );
}
/** Files what the last message sent did, under its name. */
const files = (page: Page, ...events: object[]) =>
  page.evaluate(
    ({ key, events }) => {
      const hub = window.__mockHub!;
      // As the mock hub names a message's row.
      const uid = `u${hub.inspect().sends.at(-1)!.request.rid.slice(1, 17)}`;
      hub.appendEvents(
        "box:host",
        key,
        events.map((e, i) => ({
          id: `${Date.now()}:${i}`,
          ts: new Date().toISOString(),
          ...(i ? {} : { uid }),
          ...e,
        })) as unknown as TranscriptEvent[],
      );
    },
    { key, events },
  );
const shot = async (page: Page, name: string) => {
  const dir = process.env.CODEX_COMMANDS_SHOTS;
  if (!dir) return;
  await page.waitForTimeout(300);
  await page.screenshot({
    path: `${dir}/${page.viewportSize()!.width < 500 ? "phone" : "desk"}-${name}.png`,
  });
};

for (const [size, viewport] of [
  ["a desk", { width: 1440, height: 900 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test.describe(`at ${size}`, () => {
    const phone = viewport.width === 390;
    test.use({ viewport, hasTouch: phone, isMobile: phone });

    test("the menu has the user's skills, then what Codex has", async ({
      page,
    }) => {
      await open(page);
      await field(page).click();
      await field(page).pressSequentially("/");
      await expect(menu(page).locator(".command-head")).toHaveText([
        "Your commands",
        "Codex",
      ]);
      await expect(menu(page).getByRole("option").locator("b")).toHaveText([
        "/tidy",
        "/release-notes",
        "/compact",
        "/review",
        "/imagegen",
        "/skill-creator",
      ]);
      await shot(page, "menu");
      await field(page).pressSequentially("re");
      await expect(menu(page).getByRole("option").locator("b")).toHaveText([
        "/release-notes",
        "/review",
        "/skill-creator",
      ]);
      await shot(page, "menu-re");
    });

    test("what can't run is held back and says why, whole", async ({
      page,
    }) => {
      await open(page);
      const before = (await sent(page)).length;
      for (const [name, text, says] of [
        ["diff", "/diff", "Codex's /diff doesn't work in noclip."],
        [
          "clear",
          "/clear",
          "Codex's /clear doesn't work in noclip yet. Start a new agent instead.",
        ],
        [
          "compact-words",
          "/compact keep the build notes",
          "Codex's /compact takes no words. Remove them to compact.",
        ],
        ["sweep", "/sweep up", "Codex no longer has the skill /sweep."],
      ] as const) {
        await field(page).fill(text);
        await expect(line(page)).toHaveText(says);
        await expect(send(page)).toBeDisabled();
        expect(
          await line(page).evaluate((p) => p.scrollWidth <= p.clientWidth),
        ).toBe(true);
        await shot(page, name);
        await field(page).press("Control+Enter");
        await expect(field(page)).toHaveValue(text);
      }
      expect((await sent(page)).length).toBe(before);

      await field(page).fill("/status page returns 500");
      await expect(line(page)).toHaveText(
        "This goes as a message: Codex's /status doesn't work in noclip.",
      );
      await shot(page, "status-words");
      await send(page).click();
      await expect.poll(() => sent(page)).toContain("/status page returns 500");
    });

    test("before the agent has listed its commands, their rules hold too", async ({
      page,
    }) => {
      await open(page);
      await page.evaluate(() => {
        const hub = document.querySelector<HTMLElement & { model: never }>(
          "hub-file-view",
        )!.model as unknown as { commands: { of: () => object[] } };
        hub.commands.of = () => [];
      });
      await patch(page, { status: "working", turn: "t-1" });
      await field(page).fill("/compact keep the build notes");
      await expect(line(page)).toHaveText(
        "Codex's /compact takes no words. Remove them to compact.",
      );
      await expect(send(page)).toBeDisabled();
      await field(page).fill("/compact");
      await expect(line(page)).toHaveText("goes in after this turn");
    });

    test("New agent says what a first message can't be, or goes as", async ({
      page,
    }) => {
      await page.goto("/?mock=1&scenario=box-host-mixed");
      await expect(page.getByTestId("app-ready")).toBeVisible();
      // Only Codex, so that there's nothing to pick but the place.
      await page.evaluate(() => {
        const { boxes } = document.querySelector<
          HTMLElement & { model: { boxes: Box[] } }
        >("hub-file-view")!.model;
        const host = boxes.find((b) => b.kind === "host")!;
        window.__mockHub!.upsert([], [{ ...host, harnesses: ["codex"] }]);
      });
      await page
        .getByRole("button", { name: "New agent", exact: true })
        .click();
      const screen = page.getByTestId("new-agent");
      await screen.locator(".place", { hasText: "Host ·" }).first().click();
      const message = screen.getByRole("textbox", { name: "Message" });
      const start = screen.getByRole("button", { name: "Start", exact: true });
      const why = screen.getByTestId("start-why");
      for (const [text, says, off] of [
        [
          "/compact extra",
          "Codex's /compact takes no words. Remove them to compact.",
          true,
        ],
        ["/diff", "Codex's /diff doesn't work in noclip.", true],
        [
          "/status page returns 500",
          "This goes as a message: Codex's /status doesn't work in noclip.",
          false,
        ],
      ] as const) {
        await message.fill(text);
        await expect(why).toHaveText(says);
        await expect(start).toBeEnabled({ enabled: !off });
        await shot(page, `new-${text.split(" ")[0]!.slice(1)}`);
      }
      await message.fill("Fix it");
      await expect(why).toHaveCount(0);
    });

    test("a compact waits for the turn, runs, and leaves only its mark", async ({
      page,
    }) => {
      await open(page);
      await patch(page, { status: "working", turn: "t-1" });
      await field(page).fill("/compact");
      await expect(line(page)).toHaveText("goes in after this turn");
      await send(page).click();
      await expect(pending(page)).toContainText(
        "Waiting · goes in after this turn",
      );
      await field(page).fill("Then the README.");
      await expect(line(page)).toHaveText("goes in after this turn");
      await field(page).fill("");
      await shot(page, "compact-waiting");

      await page.evaluate(
        (term) => window.__mockHub!.setStatus("box:host", term, "idle"),
        term,
      );
      await expect(pending(page)).not.toContainText("Waiting");
      await expect(pending(page)).toContainText("/compact");
      await field(page).fill("Then the README.");
      await expect(line(page)).toHaveText("goes in after this turn");
      await field(page).fill("");
      await shot(page, "compact-running");

      await files(page, { kind: "boundary", type: "compaction" });
      await patch(page, {
        status: "idle",
        turn: undefined,
        turnAlone: undefined,
      });
      await expect(transcript(page)).toContainText("Context compacted");
      await expect(pending(page)).toHaveCount(0);
      await expect(transcript(page)).not.toContainText("/compact");
      await shot(page, "compact-done");
    });

    test("a compact that fails stays, with why", async ({ page }) => {
      await open(page);
      await field(page).fill("/compact");
      await send(page).click();
      await expect.poll(() => sent(page)).toContain("/compact");
      await files(
        page,
        { kind: "user", source: "command", text: "/compact" },
        {
          kind: "notice",
          code: "failed",
          text: "The conversation is too long to compact.",
        },
      );
      await patch(page, {
        status: "idle",
        turn: undefined,
        turnAlone: undefined,
      });
      await expect(pending(page)).toHaveCount(0);
      await expect(transcript(page)).toContainText("/compact");
      await expect(transcript(page)).toContainText(
        "The conversation is too long to compact.",
      );
      await shot(page, "compact-failed");
    });

    test("a review is the user's message and then its text", async ({
      page,
    }) => {
      await open(page);
      await field(page).fill("/review the settings file");
      await send(page).click();
      await expect(transcript(page)).toContainText("/review the settings file");
      await expect(pending(page)).toHaveCount(0);
      await field(page).fill("Fix the first one.");
      await expect(line(page)).toHaveText("goes in after this turn");
      await field(page).fill("");
      await files(page, {
        kind: "text",
        text: "Two things to fix:\n\n1. `settings.ts` reads the file twice.\n2. A missing file isn't handled.",
      });
      await patch(page, {
        status: "idle",
        turn: undefined,
        turnAlone: undefined,
      });
      await expect(transcript(page)).toContainText("Two things to fix");
      await shot(page, "review-done");
    });

    test("a message whose skill went meanwhile says so and can be sent again", async ({
      page,
    }) => {
      await open(page);
      // The app hasn't heard yet that the skill has gone.
      await page.evaluate(() => {
        const hub = document.querySelector<HTMLElement & { model: never }>(
          "hub-file-view",
        )!.model as unknown as { commands: { of: () => object[] } };
        hub.commands.of = () => [{ name: "sweep", own: true, files: true }];
      });
      await field(page).fill("/sweep the old branches");
      await send(page).click();
      await expect(pending(page)).toContainText(
        "Not sent: Codex no longer has the skill /sweep.",
      );
      await expect(
        pending(page).getByRole("button", { name: "Send again" }),
      ).toBeVisible();
      await shot(page, "skill-gone");
    });
  });
