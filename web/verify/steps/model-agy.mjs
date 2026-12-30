// The model of an Antigravity agent, through the page: the list is there once one has run. A new agent
// has the model picked for it, a running one gets another from its next turn on, and a stop and a resume
// keep that. Antigravity's own settings stay as they are.
import fs from "node:fs";
import path from "node:path";

export default async ({ page, url, out, until, agy }) => {
  const settings = path.join(process.env.HOME, ".gemini/antigravity-cli/settings.json");
  const had = fs.readFileSync(settings, "utf8");
  const picker = page.getByRole("dialog", { name: "Model" });
  const group = (name) => picker.getByRole("group", { name }).getByRole("button");
  const button = () => page.getByTestId("model-button").last();
  const transcript = page.getByTestId("transcript");
  const is = (what, got, want) => {
    if (JSON.stringify(got) !== JSON.stringify(want)) throw Error(`${what}: ${JSON.stringify(got)}, not ${JSON.stringify(want)}`);
  };
  const says = (want) => until(`the button doesn't say "${want}"`, async () => (await button().innerText()).replace(/\s+/g, " ").trim() === want);
  const shot = (name) => page.screenshot({ path: path.join(out, `${name}.png`) });
  const answered = async (words) => {
    await until(`no answer to "${words}"`, () => transcript.getByText(`Done: ${words}`, { exact: false }).count(), 60_000);
    return agy.at(-1);
  };
  const say = async (words) => {
    await page.getByTestId("composer-input").fill(words);
    await page.getByTestId("composer-send").last().click();
  };
  const newAgent = async () => {
    await page.goto(`${url}/new`);
    await page.locator(".places-list").getByText("work", { exact: true }).first().click();
    await page.getByTestId("new-agent").getByRole("combobox", { name: "Harness" }).selectOption("Antigravity");
  };
  const start = async (words) => {
    await page.getByTestId("new-agent").getByRole("textbox", { name: "Message" }).fill(words);
    await page.getByRole("button", { name: "Start", exact: true }).click();
    await page.waitForURL(/\/a\//, { timeout: 30_000 });
    return answered(words);
  };
  const pick = async (model, effort) => {
    await button().click();
    await group("Model").filter({ hasText: model }).first().click();
    if (effort) await group("Effort").and(picker.getByRole("button", { name: effort, exact: true })).click();
  };

  await newAgent();
  const usual = await start("Say lynx.");
  await newAgent();
  await button().click();
  await until("no list after an agent ran", async () => (await group("Model").count()) > 2);
  const offered = (await group("Model").allInnerTexts()).map((t) => t.split("\n")[0].trim());
  console.log(`      without a pick it asked for ${JSON.stringify(usual)}; offered: ${offered.join(", ")}`);
  await shot("agy-models");
  await page.keyboard.press("Escape");
  const [first, second] = offered.slice(-3); // none of them the usual one
  const id = (name) => name.toLowerCase().replaceAll(" ", "-");
  await pick(first, "low");
  await shot("agy-model-picked");
  await page.keyboard.press("Escape");
  is("the new agent's model", await start("Say otter."), { model: id(first), effort: "low" });
  await says(`${first} · low`);

  await say("Go on. @slow 6");
  await until("no slow answer", () => transcript.getByText("word1", { exact: false }).count(), 30_000);
  await pick(second, "high");
  await shot("agy-model-next-turn");
  await page.keyboard.press("Escape");
  await says(`${second} · high · next turn`);
  is("the running turn's model", agy.at(-1), { model: id(first), effort: "low" });
  await say("Say wolf.");
  is("the next turn's model", await answered("Say wolf."), { model: id(second), effort: "high" });
  await says(`${second} · high`);

  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name: "Stop agent…" }).click();
  await page.getByRole("dialog", { name: "Stop agent" }).getByRole("button", { name: "Stop agent" }).click();
  // A message resumes a stopped agent.
  await page.getByText("Send resumes the agent").waitFor({ timeout: 30_000 });
  // Antigravity puts words of its own after the first message of a resumed conversation, and the stand-in
  // answers those.
  const before = agy.length;
  await say("Say shrew.");
  await until("no turn after the resume", () => agy.length > before, 60_000);
  is("the model after the resume", agy.at(-1), { model: id(second), effort: "high" });
  await says(`${second} · high`);
  if (fs.readFileSync(settings, "utf8") !== had) throw Error("Antigravity's settings changed");
};
