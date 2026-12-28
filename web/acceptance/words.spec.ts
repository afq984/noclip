import { expect, test } from "../shared/browser-test.ts";

// Words the app says where it has little else to show.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

test("the line under an agent's name has its program's name, and Settings counts only what's saved", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1150, height: 800 });
  await page.goto(idle);
  await expect(page.locator(".where")).toContainText("· Claude Code");
  await expect(page.locator(".where")).not.toContainText("claude");
  const saved = page.getByRole("heading", { name: "Saved on this device" });
  const open = () => page.getByRole("button", { name: "Settings" }).click();
  await open();
  await expect(page.getByRole("region", { name: "Settings" })).toBeVisible();
  await expect(saved).toHaveCount(0);
  await page.getByRole("button", { name: "Close settings" }).click();
  await page.getByTestId("composer-input").fill("Not yet sent.");
  await open();
  await expect(saved).toBeVisible();
  await expect(
    page.getByText(/1\s+draft\s+·\s+0\s+held\s+messages/),
  ).toBeVisible();
});

test("a search of History without a hit says what it looked for", async ({
  page,
}) => {
  await page.goto("/history?mock=1");
  const search = page.locator("#history-search");
  await search.fill("zzzz");
  await expect(
    page.getByRole("heading", { name: "Nothing found for “zzzz”" }),
  ).toBeVisible();
  await expect(page.getByText("No conversations yet")).toHaveCount(0);
  await expect(page.getByText(/Search also finds/)).toHaveCount(0);
});

test("History says nothing was found only of the search that was answered", async ({
  page,
}) => {
  await page.goto("/history?mock=1");
  const search = page.locator("#history-search");
  const nothing = page.getByRole("heading", { name: /^Nothing found/ });
  await expect(page.getByText("No conversations yet")).toBeVisible();
  // The hub's answers wait until let through.
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { send(message: { t: string }): void };
    };
    const send = hub.send.bind(hub),
      held: { t: string }[] = [];
    hub.send = (message) =>
      message.t === "history.query" ? void held.push(message) : send(message);
    Object.assign(window, {
      answer: () => held.splice(0).forEach((message) => send(message)),
    });
  });
  const answer = () =>
    page.evaluate(() => (window as unknown as { answer(): void }).answer());
  await search.fill("zz");
  await expect(nothing).toHaveCount(0);
  await answer();
  await expect(nothing).toHaveText("Nothing found for “zz”");
  await search.fill("zzq");
  await expect(nothing).toHaveText("Nothing found for “zz”");
  await answer();
  await expect(nothing).toHaveText("Nothing found for “zzq”");
  // Offline nobody searches, and only that is said.
  await page.evaluate(() => window.__mockHub!.online(false));
  await search.fill("other");
  await expect(page.getByText("Search needs the hub.")).toBeVisible();
  await expect(page.locator(".history-page .empty")).toHaveCount(0);
  // Back online, the field's words are searched for.
  await page.evaluate(() => window.__mockHub!.online(true));
  await answer();
  await expect(nothing).toHaveText("Nothing found for “other”");
});

test("History searches for the words without their blanks, and offline shows no old miss", async ({
  page,
}) => {
  await page.goto("/history?mock=1");
  const search = page.locator("#history-search");
  const nothing = page.getByRole("heading", { name: /^Nothing found/ });
  await expect(page.getByText("No conversations yet")).toBeVisible();
  // What's asked of the hub, and what the app still waits for.
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { send(message: { t: string; q?: string }): void };
    };
    const send = hub.send.bind(hub),
      asked: (string | undefined)[] = [];
    hub.send = (message) => {
      if (message.t === "history.query") asked.push(message.q);
      send(message);
    };
    Object.assign(window, { asked });
  });
  const asked = () =>
    page.evaluate(() => (window as unknown as { asked: unknown[] }).asked);
  await search.fill("  zz  ");
  await expect(nothing).toHaveText("Nothing found for “zz”");
  expect((await asked()).at(-1)).toBe("zz");
  await search.fill("   ");
  await expect(page.getByText("No conversations yet")).toBeVisible();
  await search.fill("zz");
  await expect(nothing).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await search.fill("");
  await expect(page.getByText("Search needs the hub.")).toBeVisible();
  await expect(page.locator(".history-page .empty")).toHaveCount(0);
  // Offline nothing is asked, so nothing is waited for.
  for (const words of ["o", "ot", "oth"]) await search.fill(words);
  expect(
    await page.evaluate(
      () =>
        (
          document.querySelector("hub-app") as unknown as {
            hub: { historyAsked: Map<string, string> };
          }
        ).hub.historyAsked.size,
    ),
  ).toBe(0);
});

test("no dot stands alone before the line under a name", async ({ page }) => {
  await page.goto("/a/box:host/gone?mock=1&scenario=box-host-mixed");
  await expect(page.locator(".where")).toBeVisible();
  await expect(page.locator(".where")).toHaveText(/^\s*History/);
});

test("the start page says who waits, and how to get about the list", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1150, height: 800 });
  await page.goto("/?mock=1&scenario=box-agent-ended");
  await expect(
    page.getByRole("heading", { name: "Pick an agent" }),
  ).toBeVisible();
  await expect(page.getByTestId("needs-you")).toBeVisible();
  for (const term of ["approval", "question", "permission"])
    await page.evaluate(
      (term) => window.__mockHub!.removeAgent("devbox", term),
      term,
    );
  await expect(
    page.getByText(
      "No agent needs you now. Alt+↑ and Alt+↓ move through the list.",
    ),
  ).toBeVisible();
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(
    page.getByText(
      /^\s*\d+ agents? needs? you\.\s+Alt\+↑ and Alt\+↓ move through the list\.\s*$/,
    ),
  ).toBeVisible();
});
