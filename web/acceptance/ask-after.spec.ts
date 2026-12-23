// What a card leaves behind: the line about an answer that may not have counted, and what is
// kept of an answer still being written.
import { test, expect, type Page } from "../shared/browser-test.ts";
import type { Ask } from "../shared/protocol.ts";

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

const prompts = {
  typed: "/a/devbox/question?mock=1",
  questions: "/a/devbox/question?mock=1&scenario=exact-question",
  approval: "/a/devbox/permission?mock=1&scenario=exact-bash",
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
  await expect(card.locator("[data-selected=true]")).toHaveCount(1);
  await expect(page.getByTestId("ask-send")).toBeEnabled();
  expect(await sends(page)).toBe(0);
});

test("an answer stays through later updates of the agent", async ({ page }) => {
  let card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Still typing");
  // Agents change all the time while someone writes; the link drops and comes back too.
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({ asOf: 1 }, "devbox", "question"),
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
  await card.getByRole("radio", { name: /Hugo/ }).check();
  await card.getByRole("checkbox", { name: /Search/ }).check();
  await card.getByTestId("ask-text").last().fill("Feeds");
  card = await openCard(page);
  await expect(card.getByRole("radio", { name: /Hugo/ })).toBeChecked();
  await expect(card.getByRole("checkbox", { name: /Search/ })).toBeChecked();
  await expect(card.getByTestId("ask-text").last()).toHaveValue("Feeds");
  expect(await sends(page)).toBe(0);
});

test("an approval's choice and reason come back after a reload", async ({
  page,
}) => {
  let card = await openCard(page, prompts.approval);
  await card.getByRole("radio", { name: "No", exact: true }).click();
  await card.getByTestId("ask-reason").fill("Not on this machine");
  card = await openCard(page);
  await expect(
    card.getByRole("radio", { name: "No", exact: true }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(card.getByTestId("ask-reason")).toHaveValue(
    "Not on this machine",
  );
  expect(await sends(page)).toBe(0);
});

test("another prompt never shows what was written for this one", async ({
  page,
}) => {
  const card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("For the first prompt");
  await page.evaluate(() =>
    window.__mockHub!.patchAsk(
      { id: "another", hash: "another" },
      "devbox",
      "question",
    ),
  );
  await expect(card.getByTestId("ask-text")).toHaveValue("");
  await expect(card.locator("[data-selected=true]")).toHaveCount(0);
});

test("an answer is dropped when its prompt goes", async ({ page }) => {
  let card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Too late");
  await page.evaluate(() =>
    window.__mockHub!.patchAsk(null, "devbox", "question"),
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
    drafts["ask:devbox/question/dlg_gone/"] = "{}";
    localStorage.setItem(key, JSON.stringify(drafts));
  });
  await openCard(page);
  await expect
    .poll(journal)
    .toEqual([expect.stringContaining("/dlg_question/")]);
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
  await expect(card.locator("[data-selected=true]")).toHaveCount(1);
  expect(await sends(page)).toBe(0);
});

/** Leaves for the list, lets the prompt change there, and comes back. */
async function changeWhileAway(page: Page, ask: Partial<Ask>, term: string) {
  await page.evaluate(() => {
    history.pushState(null, "", "/?mock=1");
    dispatchEvent(new PopStateEvent("popstate"));
  });
  await expect(page.getByTestId("ask-card")).toHaveCount(0);
  await page.evaluate(
    ([ask, term]) => window.__mockHub!.patchAsk(ask, "devbox", term),
    [ask, term] as const,
  );
  await page.goBack();
  await expect(page.getByTestId("ask-card")).toBeVisible();
}

test("a prompt that reads otherwise on return keeps the text, not the choice", async ({
  page,
}) => {
  const card = await openCard(page, prompts.typed);
  await card.getByTestId("ask-text").fill("Still my words");
  await changeWhileAway(page, { hash: "changed" }, "question");
  await expect(card.getByTestId("ask-text")).toHaveValue("Still my words");
  await expect(card.locator("[data-selected=true]")).toHaveCount(0);
});

test("an approval with other contents starts empty", async ({ page }) => {
  const card = await openCard(page, prompts.approval);
  await card.getByRole("radio", { name: "No", exact: true }).click();
  await card.getByTestId("ask-reason").fill("Not that command");
  await changeWhileAway(page, { inputSha: "other contents" }, "permission");
  await expect(
    card.getByRole("radio", { name: "No", exact: true }),
  ).toHaveAttribute("aria-checked", "false");
  await expect(card.getByRole("radio", { checked: true })).toHaveCount(0);
  // The reason written for the old contents is not waiting behind the choice either. The card
  // takes no press for a moment after it appears.
  await expect(async () => {
    await card.getByRole("radio", { name: "No", exact: true }).click();
    await expect(card.getByTestId("ask-reason")).toBeVisible({ timeout: 100 });
  }).toPass();
  await expect(card.getByTestId("ask-reason")).toHaveValue("");
});
