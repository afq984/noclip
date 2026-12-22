import { test, expect } from "../shared/browser-test.ts";
import agents from "../shared/fixtures/agents.json" with { type: "json" };
import type { Page } from "@playwright/test";
const open = async (page: Page, term = "permission") => {
  await page.goto(`/a/devbox/${term}?mock=1`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
};
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends);

test("Enter on Show screen performs its own action without sending", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("ask-option").nth(1).click();
  await page
    .getByTestId("ask-card")
    .getByRole("button", { name: "Show screen" })
    .focus();
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("screen")).toBeVisible();
  expect(await sends(page)).toHaveLength(0);
});
for (const modifier of ["Control", "Alt", "Meta"]) {
  test(`${modifier} digit does not select an answer`, async ({ page }) => {
    await open(page);
    await page.getByTestId("ask-option").first().focus();
    await page.keyboard.press(`${modifier}+2`);
    await expect(page.getByTestId("ask-option").nth(1)).toHaveAttribute(
      "aria-checked",
      "false",
    );
    expect(await sends(page)).toHaveLength(0);
  });
}
test("digits typed into the answer field remain text", async ({ page }) => {
  await open(page, "question");
  const option = page
    .getByTestId("ask-option")
    .filter({ hasText: "Type an answer" });
  await option.click();
  await page.getByTestId("ask-text").pressSequentially("Plan 21");
  await expect(page.getByTestId("ask-text")).toHaveValue("Plan 21");
  await expect(option).toHaveAttribute("aria-checked", "true");
  expect(await sends(page)).toHaveLength(0);
});
test("phone whitespace is trimmed before Send", async ({ page }) => {
  await open(page, "question");
  await page
    .getByTestId("ask-option")
    .filter({ hasText: "Type an answer" })
    .click();
  await page.getByTestId("ask-text").fill("  Kiwi ");
  await page.getByTestId("ask-send").click();
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({
    option: "3",
    text: "Kiwi",
  });
});

test("Enter on an option only selects it; Send confirms", async ({ page }) => {
  await open(page);
  await page.getByTestId("ask-option").nth(1).click();
  await page.getByTestId("ask-option").first().focus();
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("ask-option").first()).toHaveAttribute(
    "aria-checked",
    "true",
  );
  expect(await sends(page)).toHaveLength(0);
  // A second Enter on the chosen option sends nothing either (council session 029).
  await page.keyboard.press("Enter");
  await page.waitForTimeout(200);
  expect(await sends(page)).toHaveLength(0);
  await page.getByTestId("ask-send").click();
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({ option: "1" });
});

for (const hold of [false, true])
  test(`own wizard advance clears typed text without a changed-prompt flash, delayed=${hold}`, async ({
    page,
  }) => {
    const snapshot = structuredClone(agents);
    const agent = snapshot.agents.find((a) => a.term === "question")!;
    Object.assign(agent.ask!, { multi: [1, 2] });
    await page.route("**/fixtures/agents.json", (route) =>
      route.fulfill({ json: snapshot }),
    );
    await open(page, "question");
    if (hold) await page.evaluate(() => window.__mockHub!.holdAskResults(true));
    const first = await page
      .getByTestId("ask-card")
      .getAttribute("data-dialog");
    await page
      .getByTestId("ask-option")
      .filter({ hasText: "Type an answer" })
      .click();
    await page.getByTestId("ask-text").fill("private wizard answer");
    await page.getByTestId("ask-send").click();
    await expect(page.getByTestId("ask-card")).not.toHaveAttribute(
      "data-dialog",
      first!,
    );
    await expect(page.getByTestId("ask-receipt")).toContainText(
      "You typed an answer",
    );
    await expect(
      page.getByText("The prompt changed. Nothing was pressed.", {
        exact: true,
      }),
    ).toHaveCount(0);
    if (hold)
      await page.evaluate(() => window.__mockHub!.holdAskResults(false));
    await expect(page.getByTestId("ask-option").first()).toBeEnabled();
    await page
      .getByTestId("ask-option")
      .filter({ hasText: "Type an answer" })
      .click();
    await expect(page.getByTestId("ask-text")).toHaveValue("");
    const answered = await page.evaluate(
      () =>
        window.__mockHub!.inspect().agents.find((a) => a.term === "question")!
          .answered,
    );
    expect(answered?.typed).toBe(true);
    expect(answered?.label).toBe("");
  });

test("clipped desk field explains why it cannot be cleared", async ({
  page,
}) => {
  const snapshot = structuredClone(agents);
  const ask = snapshot.agents.find((a) => a.term === "question")!.ask!;
  Object.assign(
    ask.options.find((o) => "needsText" in o)!,
    { clipped: true, hint: "Partial desk text" },
  );
  await page.route("**/fixtures/agents.json", (route) =>
    route.fulfill({ json: snapshot }),
  );
  await open(page, "question");
  await expect(page.getByTestId("ask-text")).toBeDisabled();
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  await expect(page.locator("hub-ask .why")).toContainText(
    "The full terminal value could not be shown. Use Screen.",
  );
});

test("a clipped question keeps its ellipsis visible", async ({ page }) => {
  const snapshot = structuredClone(agents);
  const question =
    "Where should the inspection mark appear after the conversation…";
  Object.assign(snapshot.agents.find((a) => a.term === "question")!.ask!, {
    question,
  });
  await page.route("**/fixtures/agents.json", (route) =>
    route.fulfill({ json: snapshot }),
  );
  await open(page, "question");
  await expect(page.locator("hub-ask .ask-q")).toBeVisible();
  await expect(page.locator("hub-ask .ask-q")).toHaveText(question);
});
