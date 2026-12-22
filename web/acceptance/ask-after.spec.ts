// What a card leaves behind: the line about an answer that may not have counted, and what is
// kept of an answer still being written.
import { test, expect, type Page } from "../shared/browser-test.ts";

const line = "Can't tell if your answer counted. Check the screen.";
const muted = "This prompt may already be answered.";

/** Answers the permission prompt and has the hub unable to tell whether it went. */
async function loseAnswer(page: Page) {
  await page.goto("/a/devbox/permission?mock=1");
  const card = page.getByTestId("ask-card");
  await card.getByTestId("ask-option").first().click();
  await page.evaluate(() => window.__mockHub!.loseNextAnswer());
  await card.getByTestId("ask-send").click();
  await expect(card.getByRole("alert")).toHaveText(line);
  return card;
}
/** The prompt closes, and the line moves above the message field. */
async function closeCard(page: Page) {
  await page.evaluate(() => window.__mockHub!.patchAsk(null));
  await expect(page.getByTestId("ask-card")).toHaveCount(0);
  await expect(page.locator("p.refusal")).toHaveText(line);
}

test("the card says once that the answer may not have counted", async ({
  page,
}) => {
  const card = await loseAnswer(page);
  await page.evaluate(() => window.__mockHub!.patchAsk({ state: "unknown" }));
  await expect(card).toHaveAttribute("data-state", "unknown");
  await expect(card.getByRole("alert")).toHaveText(line);
  await expect(card).not.toContainText(muted);
});

test("a later message takes the line away", async ({ page }) => {
  await loseAnswer(page);
  await closeCard(page);
  await page.getByTestId("composer-input").fill("Go on");
  await page.getByTestId("composer-send").click();
  await expect(page.locator("p.refusal")).toHaveCount(0);
});

/** Another device answers the prompt that is open, later than this one's answer. */
async function answeredElsewhere(page: Page) {
  await page.evaluate(() => {
    window.__mockHub!.tick(1000);
    window.__mockHub!.raceAsk();
  });
  await expect(page.getByTestId("ask-card")).toHaveCount(0);
  await expect(page.getByTestId("ask-receipt")).toContainText("Work laptop");
}

test("a later prompt's receipt takes the line away", async ({ page }) => {
  await loseAnswer(page);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({ id: "later", hash: "later" }),
  );
  await answeredElsewhere(page);
  await expect(page.locator("p.refusal")).toHaveCount(0);
});

test("a receipt for the same prompt leaves the line", async ({ page }) => {
  await loseAnswer(page);
  await answeredElsewhere(page);
  await expect(page.locator("p.refusal")).toHaveText(line);
});

/** Reloads, and closes the prompt the fresh mock hub shows again. */
async function reloadWithoutCard(page: Page) {
  await page.reload();
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.patchAsk(null));
  await expect(page.getByTestId("ask-card")).toHaveCount(0);
}

test("the line is kept over a reload until something newer goes", async ({
  page,
}) => {
  await loseAnswer(page);
  await reloadWithoutCard(page);
  await expect(page.locator("p.refusal")).toHaveText(line);
  await page.getByTestId("composer-input").fill("Go on");
  await page.getByTestId("composer-send").click();
  await expect(page.locator("p.refusal")).toHaveCount(0);
  await reloadWithoutCard(page);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(page.locator("p.refusal")).toHaveCount(0);
});

test("a later chat message takes the line away", async ({ page }) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  // The mock's builder has no prompt of its own: give it the permission agent's.
  await page.evaluate(() => {
    const { agents } = window.__mockHub!.inspect();
    const { ask } = agents.find((a) => a.term === "permission")!;
    window.__mockHub!.patchAsk(ask!, "local", "builder");
  });
  const card = page.getByTestId("ask-card");
  await card.getByTestId("ask-option").first().click();
  await page.evaluate(() => window.__mockHub!.loseNextAnswer());
  await card.getByTestId("ask-send").click();
  await expect(card.getByRole("alert")).toHaveText(line);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk(null, "local", "builder"),
  );
  await expect(page.locator("p.refusal")).toHaveText(line);
  await page.getByTestId("composer-input").fill("Go on");
  await page.getByTestId("composer-send").click();
  await expect(page.locator("p.refusal")).toHaveCount(0);
  expect(
    await page.evaluate(() =>
      window.__mockHub!.inspect().chatRequests.map((r) => r.t),
    ),
  ).toContain("chat.send");
});
