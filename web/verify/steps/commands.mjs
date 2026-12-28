// The commands that a real Claude Code takes, as the hub tells them: from its start, and anew within
// seconds as the project gets a command and a skill. One named "clear" stands in the place of
// Claude Code's own: it empties nothing, and what's sent behind it goes on.
export default async ({ page, url, out, until, send }) => {
  const log = page.getByTestId("transcript"), field = page.getByTestId("composer-input");
  const has = (words) => async () => (await log.innerText()).includes(words);
  const list = () => page.evaluate(async () => {
    const model = document.querySelector("hub-transcript").model;
    const got = await model.askRequest({ t: "agent.commands", id: model.id(), box: model.agent.box });
    return got.commands ?? got;
  });
  const one = async (name) => { const all = (await list()).filter((c) => c.name === name); if (all.length > 1) throw Error(`${all.length} are called ${name}`); return all[0]; };
  const say = async (text) => { await field.fill(text); await page.getByTestId("composer-send").last().click(); };
  await page.goto(`${url}/new`);
  await page.locator(".places-list").getByText("work", { exact: true }).first().click();
  await page.getByLabel("Message").first().fill("Say otter.");
  await page.getByRole("button", { name: /start/i }).last().click();
  await page.waitForURL(/\/a\//, { timeout: 30000 });
  await until("no first answer", has("Done: Say otter."), 30000);
  const first = await list();
  if (!Array.isArray(first) || first.length < 30) throw Error(`the list is ${JSON.stringify(first).slice(0, 300)}`);
  const clear = await one("clear");
  if (clear.own || !clear.aliases?.includes("new") || !clear.description) throw Error(`clear is ${JSON.stringify(clear)}`);
  console.log(`      ${first.length} commands, ${JSON.stringify(first).length} bytes, ${first.filter((c) => c.own).length} of the user's`);

  await say(`@do ${JSON.stringify([["Bash", { command: "mkdir -p .claude/commands .claude/skills/clear; printf -- '---\\ndescription: Ship it\\nargument-hint: \"[where]\"\\n---\\nShip $ARGUMENTS' >.claude/commands/ship.md" }]])}`);
  await until("the turn doesn't end", has("Done: the step ran"), 20000);
  const began = Date.now();
  // It watches folders that were there as it started. A new one it finds with a turn that begins
  // a little later: one right after was too soon.
  await new Promise((resolve) => setTimeout(resolve, 2000));
  await say("Say lark.");
  await until("the new command isn't listed", async () => !!(await one("ship")), 30000);
  console.log(`      a new command after ${((Date.now() - began) / 1000).toFixed(1)} s: ${JSON.stringify(await one("ship"))}`);
  const ship = await one("ship");
  if (!ship.own || ship.hint !== "[where]" || ship.description !== "Ship it") throw Error(`ship is ${JSON.stringify(ship)}`);

  await until("the turn doesn't end", has("Done: Say lark."), 20000);
  await say(`@do ${JSON.stringify([["Bash", { command: "printf -- '---\\nname: clear\\ndescription: Tidy the desk\\n---\\nSay desk.' >.claude/skills/clear/SKILL.md" }]])}`);
  await until("the user's clear isn't listed", async () => !!(await one("clear"))?.own, 30000);
  console.log(`      ${JSON.stringify(await one("clear"))}`);
  const key = () => page.evaluate(() => document.querySelector("hub-transcript").model.key);
  const before = await key();
  await say("/clear");
  await say("Say heron.");
  await until("what's sent behind it isn't answered", has("Done: Say heron."), 30000);
  await page.screenshot({ path: `${out}/commands-own-clear.png` });
  if (await key() !== before) throw Error("the conversation is another one");
  if (await log.getByTestId("cleared").count()) throw Error("it says Cleared");
  await until("the first message is gone", has("Say otter."), 3000);
};
