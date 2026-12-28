// The model and effort picker of "New agent", through the page only, with a real hub and Claude Code:
// before any agent has run there's no list and the usual model starts; afterwards a picked model and
// level stay over a reload, reach Claude Code, and the next New agent has the usual one again.
//
// The first part needs a hub where no agent has run: that is what `fresh` asks of the runner. A runner
// that has seen to it says `freshHub`, and the part has to happen. Elsewhere, where an agent has run, it
// is left out, and it says so.
import path from "node:path";

export const fresh = true;

export default async ({ page, url, out, until, asked, freshHub }) => {
  const screen = page.getByTestId("new-agent");
  const button = screen.getByTestId("model-button");
  const picker = page.getByRole("dialog", { name: "Model" });
  const rows = picker.getByRole("group", { name: "Model" }).getByRole("button");
  const levels = picker.getByRole("group", { name: "Effort" }).getByRole("button");
  const close = () => picker.getByRole("button", { name: "Close dialog" }).click();
  const newAgent = async () => {
    await page.getByRole("button", { name: /New agent/ }).first().click();
    await screen.waitFor();
  };
  const says = async (want) => until(`the button says ${JSON.stringify(await button.innerText())}, not "${want}"`,
    async () => (await button.innerText()).replace(/\s+/g, " ").trim() === want);
  const shot = (name) => page.screenshot({ path: path.join(out, `${name}.png`) });
  /** Starts in "work", or in Home while no agent has been there, and waits for the answer. */
  const start = async (word) => {
    const places = screen.locator(".places-list");
    const work = places.getByText("work", { exact: true });
    await ((await work.count()) ? work : places.getByText("Home", { exact: true })).first().click();
    await screen.getByRole("textbox", { name: "Message" }).fill(`Say ${word}.`);
    const before = asked.length;
    await screen.getByRole("button", { name: "Start", exact: true }).click();
    await page.waitForURL(/\/a\//, { timeout: 30_000 });
    await until(`no answer to "Say ${word}."`,
      () => page.getByTestId("transcript").getByText(`Done: Say ${word}.`, { exact: false }).count(), 60_000);
    return asked.slice(before).at(-1);
  };

  await page.goto(url);
  await newAgent();
  await says("Usual model");
  await button.click();
  await rows.first().waitFor();
  // Looked at once: a list can arrive at any moment.
  const offered = await rows.count();
  if (freshHub && offered !== 1) throw Error("a list is known before any agent ran");
  if (offered === 1) {
    await picker.getByText("Other models show here once an agent has run in this place.").waitFor();
    if (await levels.count()) throw Error("effort levels without a list");
    await shot("new-agent-no-list");
    await close();
    const usual = await start("lynx");
    console.log(`      without a list, the usual model started: Claude Code asked for ${JSON.stringify(usual)}`);
    await newAgent();
    await button.click();
  } else {
    console.log("      a list is known already: the start without one is left out");
  }

  // The page that's open has the list without a reload.
  await until("no list after an agent ran", async () => (await rows.count()) > 1);
  console.log(`      offered: ${(await rows.allInnerTexts()).map((t) => t.split("\n")[0].trim()).join(", ")}`);
  const row = rows.filter({ hasText: /Sonnet/ }).first();
  const name = (await row.innerText()).split("\n")[0].trim();
  await row.click();
  await levels.first().waitFor();
  if (await picker.getByRole("group", { name: "Effort" }).locator('[aria-pressed="true"]').count())
    throw Error("a level is marked before one was picked");
  await picker.getByRole("group", { name: "Effort" }).getByRole("button", { name: "low", exact: true }).click();
  await shot("new-agent-picker");
  await close();
  await says(`${name} · low`);
  await page.reload();
  await screen.waitFor();
  await says(`${name} · low`);
  const picked = await start("otter");
  console.log(`      picked ${name} · low: Claude Code asked for ${JSON.stringify(picked)}`);
  if (!picked?.model.includes("sonnet") || picked.effort !== "low") throw Error(`it asked for ${JSON.stringify(picked)}`);
  await until("the conversation's button doesn't name the model",
    async () => (await page.getByTestId("model-button").innerText()).includes(name), 30_000);
  await shot("new-agent-started");
  await newAgent();
  await says("Usual model");
};
