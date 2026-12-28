// /clear with a real Claude Code, sent while a turn runs and with a subagent and a command in the
// background: the page is empty in both tabs, what was sent behind it is answered there, what's
// typed stays, the background work goes on, and the conversation before it can be read.
export default async ({ page, url, out, until, send }) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  const log = page.getByTestId("transcript"), field = page.getByTestId("composer-input"), list = page.getByTestId("tasks");
  const line = log.getByTestId("cleared"), pending = page.getByTestId("pending-message");
  const has = (words, el = log) => async () => (await el.innerText()).includes(words);
  const lacks = async (words) => { const text = await log.innerText(); for (const w of words) if (text.includes(w)) throw Error(`"${w}" is here too: ${text}`); };
  const key = () => page.evaluate(() => document.querySelector("hub-transcript").model.key);
  const shot = (name) => page.screenshot({ path: `${out}/clear-${name}.png` });
  let other;
  try {
    await page.goto(`${url}/new`);
    await page.locator(".places-list").getByText("work", { exact: true }).first().click();
    await page.getByLabel("Message").first().fill("Say lynx.");
    await page.getByRole("button", { name: /start/i }).last().click();
    await page.waitForURL(/\/a\//, { timeout: 30000 });
    await until("no first answer", has("Done: Say lynx."), 30000);
    const agent = page.url(), first = await key();
    [other] = await Promise.all([page.waitForEvent("popup"), page.evaluate((u) => void window.open(u), agent)]);
    await until("the other tab doesn't show it", has("Done: Say lynx.", other.getByTestId("transcript")));
    // It writes its first step before the /clear and its last after it.
    const look = `Look at every link. @do ${JSON.stringify([["Bash", { command: "sleep 28", description: "look" }]])}`;
    await field.fill(`Run them @do ${JSON.stringify([
      ["Agent", { description: "Check the links", prompt: look, subagent_type: "general-purpose", run_in_background: true }],
      ["Bash", { command: "sleep 22; echo over", description: "Watch the logs", run_in_background: true }]])}`);
    await page.getByTestId("composer-send").last().click();
    await until("the background work isn't listed", async () => /1 subagent.*1 command|2 /s.test(await list.innerText().catch(() => "")), 30000);
    await field.fill('Wait @do [["Bash",{"command":"sleep 6","description":"wait"}]]');
    await page.getByTestId("composer-send").last().click();
    await until("the turn that waits isn't there", () => log.locator(".tool-toggle", { hasText: "sleep 6" }).count(), 20000);
    await field.fill("/clear");
    await until("the line under the field doesn't say it", async () => /clears after this turn/i.test(await page.locator("#composer-hint").innerText()), 3000);
    await page.getByTestId("composer-send").last().click();
    await until("the message doesn't say that it waits", has("Waiting · clears after this turn"), 5000);
    await field.fill("Say after."); await page.getByTestId("composer-send").last().click();
    await until("the one behind it doesn't wait", async () => (await pending.count()) === 2, 5000);
    await field.fill("half a thou");
    await shot("waits");
    // A subagent's page that is open then goes along.
    await list.locator(".tasks-toggle").click();
    const row = list.getByRole("button", { name: /Check the links/ });
    await row.click();
    await until("the subagent's page doesn't open", has("Look at every link."), 5000);
    if (!(await key()).startsWith(`${first}/`)) throw Error(`the turn is over too soon: ${await key()}`);
    await until("the subagent's page doesn't go along", async () => !(await key()).startsWith(`${first}/`), 20000);
    await until("it has lost its part before", has("Look at every link."), 3000);
    await page.keyboard.press("Escape");
    await until("it doesn't lead back to the agent", async () => page.url() === agent, 5000);
    await until("the page isn't cleared", () => line.count(), 30000);
    await shot("empty");
    if (await field.inputValue() !== "half a thou") throw Error(`the field has: ${await field.inputValue()}`);
    await until("what was sent behind it isn't answered", has("Done: Say after."), 20000);
    await until("a message still stands as waiting", async () => !(await pending.count()), 10000);
    await lacks(["lynx", "Wait @do", "/clear", "Load earlier"]);
    if (!/^\s*Cleared at \d\d:\d\d ·\s+Show earlier conversation\s*$/.test(await line.innerText())) throw Error(`the line says: ${await line.innerText()}`);
    const second = await key();
    if (second === first) throw Error("the conversation is still the same");
    const there = other.getByTestId("transcript");
    await until("the other tab didn't move", has("Done: Say after.", there));
    if ((await there.innerText()).includes("lynx") || !(await there.getByTestId("cleared").count())) throw Error(`the other tab shows: ${await there.innerText()}`);
    await until("the agent has no new name", async () => /^\s*Say after/.test(await page.locator("header .conv-title .name").first().innerText()), 5000);
    await shot("answered");
    // The subagent: its part before the /clear, then the one after it.
    if (!(await row.count())) await list.locator(".tasks-toggle").click();
    await row.click();
    await until("the subagent's page hasn't its part before", has("Look at every link."), 10000);
    if (!(await key()).startsWith(`${second}/`) || await line.count()) throw Error(`its page: ${await key()}, ${await log.innerText()}`);
    await shot("subagent-before");
    await until("the subagent's page doesn't go on", has("Done: the step ran"), 40000);
    await until("no line on it", () => line.count(), 3000);
    await lacks(["Look at every link."]);
    await shot("subagent-after");
    await line.getByRole("button").click();
    await until("its part before isn't there", has("Look at every link."), 10000);
    if (!(await key()).startsWith(`${first}/`)) throw Error(`its part before is ${await key()}`);
    await page.keyboard.press("Escape");
    await until("it doesn't lead back to the part after", async () => (await key()).startsWith(`${second}/`), 5000);
    await page.keyboard.press("Escape");
    await until("it doesn't lead back to the agent", async () => page.url() === agent, 5000);
    await until("the background work doesn't end", async () => !(await list.count()), 30000);
    await until("the ends of the background work aren't told", async () => { const t = await log.innerText(); return /Background command "Watch the logs" completed/.test(t) && /Subagent reported\s+Check the links/.test(t); }, 10000);
    await shot("background-ended");
    // The conversation before it, read-only and whole.
    await line.getByRole("button").click();
    await until("the earlier conversation isn't there", has("Done: Say lynx."), 10000);
    await until("its last turn isn't there", has("Wait @do"), 5000);
    if (await key() !== first) throw Error(`the earlier page is ${await key()}`);
    await until("it can't be continued", () => page.getByRole("button", { name: "Continue here" }).count(), 5000);
    await lacks(["Say after."]);
    await shot("earlier");
    await page.goBack();
    await until("Back doesn't lead to the agent", async () => page.url() === agent, 5000);
    if (await field.inputValue() !== "half a thou") throw Error("the draft is gone");
    // Again, while it's idle, and a third time with nothing said in between.
    for (const n of [3, 4]) {
      const was = await key();
      await field.fill("/clear"); await page.getByTestId("composer-send").last().click();
      await until(`/clear ${n - 1}: it doesn't move`, async () => (await key()) !== was, 15000);
      await until(`/clear ${n - 1}: no line`, () => line.count(), 10000);
      await until(`/clear ${n - 1}: it still stands as sent`, async () => !(await pending.count()), 10000);
      await lacks(["Say after."]);
    }
    await send(page, "Say heron.");
    await page.reload();
    await until("after a reload: no answer", has("Done: Say heron."), 15000);
    if (await line.count() !== 1) throw Error("after a reload: no line");
    // Back through all of them.
    for (const what of ["an empty one", "the second", "the first"]) {
      const was = await key();
      await line.getByRole("button").click();
      await until(`${what} doesn't open`, async () => (await key()) !== was, 10000);
      await until(`${what} has no page`, () => (what === "the first" ? log.getByText("Done: Say lynx.") : line).count(), 10000);
    }
    if (await key() !== first) throw Error(`the way back ends at ${await key()}, not ${first}`);
  } finally { await shot("last").catch(() => {}); await other?.close(); }
};
