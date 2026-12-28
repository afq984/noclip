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
