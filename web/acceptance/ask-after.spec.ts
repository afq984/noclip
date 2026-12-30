import { test, expect, type Page } from "../shared/browser-test.ts";
const prompts = {
  typed: "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  questions:
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question-long",
};
/** Opens a prompt's card, for the first time or again. */
async function openCard(page: Page, url?: string) {
  if (url) await page.goto(url);
  else await page.reload();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  return card;
}
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends.length);

test("a typed answer and its choice come back after a reload, unsent", async ({
  page,
}) => {
  let card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Use the second one");
  card = await openCard(page);
  await expect(card.getByTestId("ask-text")).toHaveValue("Use the second one");
  await expect(card.locator("input:checked")).toHaveCount(1);
  await expect(page.getByTestId("ask-send")).toBeEnabled();
  expect(await sends(page)).toBe(0);
});

test("an answer stays through later updates of the agent", async ({ page }) => {
  let card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Still typing");
  // Agents change all the time while someone writes; the link drops and comes back too.
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { name: "renamed" }),
  );
  await page.evaluate(() => window.__mockHub!.online(false));
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(card.getByTestId("ask-text")).toHaveValue("Still typing");
  card = await openCard(page);
  await expect(card.getByTestId("ask-text")).toHaveValue("Still typing");
});

test("answers to several questions come back after a reload", async ({
  page,
}) => {
  let card = await openCard(page, prompts.questions);
  await card.getByRole("radio", { name: /Docusaurus/ }).check();
  await card.getByRole("checkbox", { name: /Light/ }).check();
  await card.getByTestId("ask-text").last().fill("Feeds");
  card = await openCard(page);
  await expect(card.getByRole("radio", { name: /Docusaurus/ })).toBeChecked();
  await expect(card.getByRole("checkbox", { name: /Light/ })).toBeChecked();
  await expect(card.getByTestId("ask-text").last()).toHaveValue("Feeds");
  expect(await sends(page)).toBe(0);
});

test("another prompt never shows what was written for this one", async ({
  page,
}) => {
  const card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("For the first prompt");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      questions: [
        {
          kind: "ask",
          id: "another",
          since: 0,
          parts: [{ question: "Another?", options: [{ label: "Another" }] }],
        },
      ],
    }),
  );
  await expect(card.getByTestId("ask-text")).toHaveValue("");
  await expect(card.locator("input:checked")).toHaveCount(0);
});

test("an answer is dropped when its prompt goes", async ({ page }) => {
  let card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Too late");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { questions: [] }),
  );
  await expect(card).toHaveCount(0);
  // The fresh mock hub shows the same prompt again: nothing is left for it.
  card = await openCard(page);
  await expect(card.getByTestId("ask-text")).toHaveValue("");
});

test("an answer is dropped when its prompt went while the app was closed", async ({
  page,
}) => {
  const card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Still open");
  const journal = () =>
    page.evaluate(() =>
      Object.keys(
        JSON.parse(localStorage.getItem("hub-lit-draft-recovery") ?? "{}"),
      ),
    );
  await expect.poll(journal).toHaveLength(1);
  // What a phone would still hold for a prompt answered elsewhere since.
  await page.evaluate(() => {
    const key = "hub-lit-draft-recovery";
    const drafts = JSON.parse(localStorage.getItem(key)!);
    drafts["ask:box:b-scenario/a-scenario/dlg_gone/"] = "{}";
    localStorage.setItem(key, JSON.stringify(drafts));
  });
  await openCard(page);
  await expect
    .poll(journal)
    .toEqual([expect.stringContaining("/q-scenario-0/")]);
});

test("a typed answer outlives a hub restart whose first list is empty", async ({
  page,
}) => {
  const card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Half written");
  await page.evaluate(() => {
    window.__mockHub!.restartEmpty();
    window.__mockHub!.online(true);
  });
  await expect(card).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.listAgain());
  await expect(card.getByTestId("ask-text")).toHaveValue("Half written");
  await expect(card.locator("input:checked")).toHaveCount(1);
  expect(await sends(page)).toBe(0);
});
