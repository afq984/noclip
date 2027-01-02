// The built-in steps, in order: each a thing the user does, and what has to be true after it.
// A step of your own has the same shape: the default export of a file given with --step.
// It gets what these get, `send`, `until` and `continueHere` among it.

import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const composer = (page) => page.getByTestId("composer-input");
const transcript = (page) => page.locator('[data-testid="transcript"]');

export async function until(what, check, timeout = 15_000) {
  const end = Date.now() + timeout;
  for (;;) {
    const value = await check();
    if (value) return value;
    if (Date.now() > end) throw Error(what);
    await new Promise((done) => setTimeout(done, 100));
  }
}

/** The numbers of the made-up questions on screen, in the order shown. */
const shown = (page) => transcript(page).locator(".msg-user").allInnerTexts()
  .then((texts) => texts.map((t) => /^Q(\d{5}):/.exec(t)?.[1]).filter(Boolean).map(Number));

/** Every question from the oldest shown to the newest, once and in order. */
function whole(numbers) {
  const gap = numbers.findIndex((n, i) => i && n !== numbers[i - 1] + 1);
  if (gap > 0) throw Error(`question ${numbers[gap]} stands after ${numbers[gap - 1]}: lost, doubled or out of order`);
  return numbers;
}

export async function send(page, text) {
  await composer(page).fill(text);
  await page.getByTestId("composer-send").last().click();
  await until(`no answer to "${text}"`, () => transcript(page).getByText(`Done: ${text}`, { exact: false }).count(), 30_000);
}

/** Starts a new agent in the run's "work" folder with `words` as its first message. */
async function startAgent(page, url, words, harness = "Claude Code") {
  await page.goto(`${url}/new`);
  await page.locator(".places-list").getByText("work", { exact: true }).first().click();
  await page.getByTestId("new-agent").getByRole("combobox", { name: "Harness" }).selectOption(harness);
  await page.getByLabel("Message").first().fill(words);
  await page.getByRole("button", { name: /start/i }).last().click();
  await page.waitForURL(/\/a\//, { timeout: 30_000 });
}

/** The agents that went on with a conversation, by its session. */
const agents = new Map();

/** Goes on with a conversation begun in a terminal, as its page in History offers, or goes back
 * to the agent that did: History offers it only once. With `newest`, the number of its last
 * question, that one has to show. */
export async function continueHere(page, url, session, newest) {
  const had = agents.get(session);
  if (had) await page.goto(had);
  else {
    await page.goto(`${url}/c/local/claude/${session}`);
    await page.getByTestId("continue").click();
    await page.waitForURL(/\/a\//, { timeout: 60_000 });
    agents.set(session, page.url());
  }
  await composer(page).waitFor();
  await until(`the conversation doesn't show ${newest ? `its last question, ${newest}` : "any of its questions"}`,
    async () => { const numbers = await shown(page); return newest ? numbers.at(-1) === newest : numbers.length; });
}

/** How many events the transcript holds, and whether its top has the line that says earlier ones
 * are on their way, or the button for them. All at one moment: one goes as another comes. */
const edge = (page) => transcript(page).evaluate((log) => ({
  count: Number(log.getAttribute("data-event-count")),
  loading: [...log.querySelectorAll(".transcript-edge")].some((line) => /Loading earlier\s+messages/.test(line.textContent)),
  button: !!log.querySelector(".load-earlier"),
}));
const settle = () => new Promise((done) => setTimeout(done, 300));

/** The first question in sight, how far below the top of the transcript it stands, and how many
 * events the transcript holds. With `toTop`, once it has scrolled to the top: in the same go, so
 * that no answer of the hub's can come between, however fast it is. */
const look = (page, toTop) => transcript(page).evaluate((log, toTop) => {
  if (toTop) log.scrollTop = 0;
  const edge = log.getBoundingClientRect();
  const had = Number(log.getAttribute("data-event-count"));
  for (const row of log.querySelectorAll(".msg-user")) {
    const at = row.getBoundingClientRect().top - edge.top;
    const number = /(Q\d{5}):/.exec(row.innerText)?.[1];
    if (number && at >= 0 && at < edge.height) return { had, number, at };
  }
  return { had };
}, toTop);
const inSight = async (page) => {
  const place = await look(page, false);
  return place.number ? place : undefined;
};

/** Scrolls to the top, and says what's in sight there. Rows out of sight aren't built, so it stops
 * three quarters of a screen before the top first: within half a screen of it, the app already
 * reads on by itself (onScroll in web/lit/transcript.ts). Rows that turn out lower than reckoned can
 * still bring it there, and what comes then moves the top away. So it goes on only once it has
 * stood there for five frames with nothing on its way, and otherwise stops there again. */
async function top(page) {
  await transcript(page).evaluate(async (log) => {
    const frame = () => new Promise((done) => requestAnimationFrame(done));
    const now = () => [log.scrollTop, log.getAttribute("data-event-count"), !!log.querySelector(".transcript-edge .spinner")].join();
    const end = performance.now() + 10_000;
    for (let still = 0; still < 5;) {
      if (performance.now() > end) throw Error("the transcript doesn't come to rest near its top");
      const stop = Math.min(log.clientHeight * 0.75, log.scrollHeight - log.clientHeight);
      if (!still) log.scrollTop = stop;
      const was = now();
      await frame();
      const there = log.scrollTop >= Math.min(stop, log.clientHeight / 2) - 1 && log.scrollTop <= stop + 1;
      still = there && now() === was && !log.querySelector(".transcript-edge .spinner") ? still + 1 : 0;
    }
  });
  return look(page, true);
}

/** Goes to the top, as one who wants what's before, and presses "Load earlier messages" if that
 * alone brings nothing: older messages must come, the reader's place staying, or the button go.
 * False once there is nothing left to press; otherwise whether the scroll alone brought them
 * (`alone`), and whether the reader's place was checked (`placed`). */
async function earlier(page) {
  const button = page.getByRole("button", { name: /^(Load earlier messages|Try again)$/ });
  const before = await edge(page);
  if (!before.button && !before.loading) return false;
  const place = await top(page);
  const { had } = place;
  await settle();
  const now = await edge(page);
  const alone = now.count > had || now.loading;
  if (!alone && now.button) {
    // Pressed without scrolling to it: it's in sight.
    await button.evaluate((el) => el.click());
  }
  const oldest = (await shown(page))[0];
  const { count } = await until(`"Load earlier messages" did nothing: still from question ${oldest}`, async () => {
    const now = await edge(page);
    return !now.loading && (now.count > had || !now.button) && now;
  }, 10_000);
  const came = count > had;
  if (came && place.number) {
    await settle();
    const moved = await transcript(page).evaluate((log, { number, at }) => {
      const row = [...log.querySelectorAll(".msg-user")].find((r) => r.innerText.startsWith(`${number}:`));
      return row ? row.getBoundingClientRect().top - log.getBoundingClientRect().top - at : NaN;
    }, place);
    if (!(Math.abs(moved) <= 4)) throw Error(`the reader's place was lost: ${place.number} moved by ${moved}px as earlier messages came`);
  }
  whole(await shown(page));
  return { alone, placed: came && !!place.number };
}

/** Reads the loaded conversation from top to bottom, and gives the question numbers it shows:
 * from the first to the last, none lost, doubled or out of order. */
async function readThrough(page) {
  const seen = new Set();
  await top(page);
  for (;;) {
    await new Promise((done) => setTimeout(done, 50));
    for (const n of whole(await shown(page))) seen.add(n);
    const end = await transcript(page).evaluate((log) => {
      if (log.scrollHeight - log.clientHeight - log.scrollTop <= 1) return true;
      log.scrollTop += log.clientHeight * 0.8;
    });
    if (end) break;
  }
  for (const n of whole(await shown(page))) seen.add(n);
  return whole([...seen].sort((a, b) => a - b));
}

async function toFirst(page) {
  for (let i = 0; i < 100 && (await earlier(page)); i++);
  const numbers = await readThrough(page);
  if (numbers[0] !== 1) throw Error(`the button is gone and the conversation starts at question ${numbers[0]}`);
  return numbers;
}

/** The Codex that the run installs for the hub: the one it's given, or the user's own. */
const codexFrom = process.env.NOCLIP_CODEX ?? path.join(os.homedir(), ".local/bin/codex");
const codexHere = fs.existsSync(codexFrom);
if (!codexHere) console.log(`skip  the Codex step: there's no ${codexFrom}`);

export const steps = [
  ["pair", async ({ page, url, code }) => {
    await page.goto(url);
    await page.getByLabel("Code").fill(code);
    await page.getByLabel("Device name").fill("verify");
    await page.getByRole("button", { name: "Pair" }).click();
    await page.getByRole("button", { name: "Continue" }).click();
    await page.getByRole("button", { name: /New agent/ }).first().waitFor();
  }],
  ["continue the long conversation", ({ page, url, sessions, questions }) => continueHere(page, url, sessions.big, questions.big)],
  ["send in it", ({ page }) => send(page, "Say heron.")],
  ["load earlier, five pages", async ({ page }) => {
    for (let i = 1; i <= 5; i++) {
      const got = await earlier(page);
      if (!got) throw Error(`no "Load earlier messages" button, at question ${(await shown(page))[0]}`);
      if (!got.alone) throw Error(`page ${i}: scrolling to the top didn't load it`);
      if (!got.placed) throw Error(`page ${i}: the reader's place wasn't checked: no question was in sight at the top`);
    }
  }],
  ["reload", async ({ page, questions }) => {
    const place = await inSight(page);
    if (!place) throw Error("no question in sight to come back to");
    await page.reload();
    await composer(page).waitFor();
    await until(`the reader's place didn't come back: ${place.number} isn't where it was`, async () => {
      const now = await inSight(page);
      return now?.number === place.number && Math.abs(now.at - place.at) <= 8;
    });
    await until("the conversation isn't all there after a reload", async () => {
      await transcript(page).evaluate((log) => { log.scrollTop = log.scrollHeight; });
      return (await shown(page)).at(-1) === questions.big && (await transcript(page).getByText("Done: Say heron.", { exact: false }).count());
    });
    await send(page, "Say otter.");
  }],
  ["back to the first message, while the agent writes", async ({ page, url, sessions, questions }) => {
    await continueHere(page, url, sessions.small, questions.small);
    await composer(page).fill("Count slowly. @slow 12");
    await page.getByTestId("composer-send").last().click();
    await until("the agent didn't begin to write", () => transcript(page).getByText("word1", { exact: false }).count(), 30_000);
    if (await transcript(page).getByText("word11", { exact: false }).count()) throw Error("the answer came all at once: nothing was loaded while it was written");
    const numbers = await toFirst(page);
    if (numbers.at(-1) !== questions.small) throw Error(`the newest questions are gone: it ends at ${numbers.at(-1)}, not ${questions.small}`);
    // At the end again, the answer is there whole, and once.
    await transcript(page).evaluate((log) => { log.scrollTop = log.scrollHeight; });
    await until("the answer didn't finish", () => transcript(page).getByText("word11", { exact: false }).count(), 30_000);
    const answers = await transcript(page).getByText("word0 word1", { exact: false }).count();
    if (answers !== 1) throw Error(`the answer stands ${answers} times`);
  }],
  ["a new agent runs a command", async ({ page, url }) => {
    await startAgent(page, url, 'Run it @do [["Bash",{"command":"echo lynx > lynx.txt","description":"write"}]]');
    await until("the agent didn't finish its command", () => transcript(page).getByText("Done: the step ran").count(), 30_000);
  }],
  ...(codexHere ? [["a Codex agent and a Claude Code agent start each other, and hear the last message", async ({ page, url, codex }) => {
    const words = () => transcript(page).innerText();
    const inOrder = (...parts) => async () => { const all = await words(); let at = 0; return parts.every((part) => (at = all.indexOf(part, at) + 1)); };
    const start = (name, harness) => `echo 'Say ${name}.' | noclip-api start --name ${name} --harness ${harness}`;
    await startAgent(page, url, `Ask it @do ${JSON.stringify([["exec_command", { cmd: start("mole", "claude"), yield_time_ms: 20_000 }]])}`, "Codex");
    await until("the Codex agent doesn't hear its Claude Code agent's last message", inOrder("Ask it", "Command", "Done: the step ran", "mole\nfinished", "Say mole."), 60_000);
    await page.reload();
    await until("after a reload the Codex agent's conversation isn't as it was", inOrder("Ask it", "Command", "Done: the step ran", "mole\nfinished", "Say mole."));
    await send(page, "Say otter.");
    await startAgent(page, url, `Ask it @do ${JSON.stringify([["Bash", { command: start("wolf", "codex"), description: "ask" }]])}`);
    await until("the Claude Code agent doesn't hear its Codex agent's last message", inOrder("Ask it", "Bash", "Done: the step ran", "wolf\nfinished", "Say wolf."), 60_000);
    const asked = codex.filter(({ said }) => said.endsWith("> Say wolf.")).length;
    if (asked !== 1) throw Error(`the Codex agent was asked ${asked} times`);
    // What Codex tells the model under the user's name isn't on the page.
    // As a model would, it answers only when the page is there. A page that comes later shows such an answer once it's whole.
    await startAgent(page, url, "Interrupt me. @slow 60\n@wait 2", "Codex");
    await until("no answer to interrupt", inOrder("Interrupt me.", "word0"), 30_000);
    // Just after Send, a press in the same place doesn't count as Stop.
    await new Promise((done) => setTimeout(done, 1500));
    await page.getByTestId("composer-stop").last().click();
    await until("the turn isn't interrupted", inOrder("Interrupt me.", "Interrupted"), 20_000);
    await send(page, "Say shrew.");
    await page.reload();
    await until("no turn after the Interrupt", inOrder("Interrupt me.", "Interrupted", "Say shrew.", "Done: Say shrew."));
    if (/turn_aborted|AGENTS\.md|for every project/.test(await words())) throw Error(`what Codex tells the model is on the page: ${await words()}`);
    // What a turn leaves running is said until it ends.
    await composer(page).fill(`Leave it @do ${JSON.stringify([["exec_command", { cmd: "sleep 8", yield_time_ms: 250 }]])}`);
    await page.getByTestId("composer-send").last().click();
    const runs = page.locator(".conv-header .counts").getByText("1 command running");
    await until("the header doesn't have the command that runs on", () => runs.count());
    await until("the header still has it once it has ended", async () => !(await runs.count()));
  }]] : []),
  ...(process.env.NOCLIP_AGY ? [["an Antigravity agent starts another, asks, is answered and interrupted, and goes on", async ({ page, url, out }) => {
    const words = () => transcript(page).innerText();
    const inOrder = (...parts) => async () => { const all = await words(); let at = 0; return parts.every((part) => (at = all.indexOf(part, at) + 1)); };
    const say = async (text) => { await composer(page).fill(text); await page.getByTestId("composer-send").last().click(); };
    const call = (name, input) => `@do ${JSON.stringify([[name, input]])}`;
    const start = "echo 'Say fox.' | noclip-api start --name fox --harness claude";
    await startAgent(page, url, `Ask it ${call("run_command", { CommandLine: start, WaitMsBeforeAsync: 20_000, toolSummary: "Ask it" })}`, "Antigravity");
    await until("the Antigravity agent doesn't hear its Claude Code agent's last message", inOrder("Ask it", "Command", "Done: ", "fox\nfinished", "Say fox."), 60_000);
    await say(`Ask me ${call("ask_question", { questions: [{ question: "Which color?", options: ["Blue", "Green"] }] })}`);
    // Its words are in the message above too, so only its own row counts, and only the agent's in the list.
    const asks = () => until("the question can't be read before the answer", async () => {
      const row = await page.getByTestId("question-row").last().innerText({ timeout: 1000 }).catch(() => "");
      return ["Which color?", "Blue", "Green", "Your next message answers this."].every((part) => row.includes(part)) && page.getByText("Has a question").count();
    }, 30_000);
    await asks();
    await page.screenshot({ path: path.join(out, "next-message-answers.png") });
    await page.reload();
    await asks();
    const agent = page.url();
    await page.goto(`${url}/`);
    await until("the list doesn't have the question", () => page.getByTestId("agent-row").filter({ hasText: "Has a question" }).filter({ hasText: "Which color?" }).count());
    await page.goto(agent);
    await asks();
    // What was sent before the agent waits for the answer isn't one.
    await say("Green, please.");
    await until("the answer didn't reach it", inOrder("Which color?", "Green, please.", "Done: ", "A1: Green, please."), 30_000);
    await say("Interrupt me. @slow 60");
    await until("no answer to interrupt", inOrder("Interrupt me.", "word0"), 30_000);
    // Just after Send, a press in the same place doesn't count as Stop.
    await new Promise((done) => setTimeout(done, 1500));
    await page.getByTestId("composer-stop").last().click();
    await until("the turn isn't interrupted", inOrder("Interrupt me.", "word0", "Interrupted"), 20_000);
    // Nothing but the error comes back, and the message still has its sender.
    await say("Break off. @fail");
    await until("the page doesn't say that an error ended the turn", inOrder("Break off.", "Stopped by an error"), 30_000);
    await send(page, "Say shrew.");
    await page.reload();
    await until("after a reload the conversation isn't as it was", inOrder("Ask it", "Command", "fox\nfinished", "Say fox.", "Ask me", "Which color?",
      "Done: ", "A1: Green, please.", "Interrupt me.", "Interrupted", "Break off.", "Stopped by an error", "Say shrew.", "Done: Say shrew."));
    const shown = (await words()).split("\n").filter(Boolean);
    const odd = shown.findIndex((line) => /unknown|USER_REQUEST|Started by/.test(line));
    if (odd >= 0) throw Error(`something of its file isn't understood: ${JSON.stringify(shown.slice(Math.max(0, odd - 1), odd + 2))}`);
  }]] : []),
  ["subagents and a command are listed until they end, and a subagent's conversation opens", async ({ page, url, out }) => {
    // One subagent in the background and one the agent waits for. The times are one after the
    // other: the first ends, then the second, then the command.
    const agentCall = (description, prompt, background) =>
      ["Agent", { description, prompt, subagent_type: "general-purpose", run_in_background: background }];
    const calls = [
      agentCall("Check the links", "Look at every link. @slow 7", true),
      ["Bash", { command: "sleep 20", description: "Run the dev server", run_in_background: true }],
      agentCall("Read the logs", "Read them all. @slow 11", false),
    ];
    await startAgent(page, url, `Run them @do ${JSON.stringify(calls)}`);
    let agent;
    const list = page.getByTestId("tasks"), pane = page.getByTestId("conversation");
    const head = async () => (await pane.locator("header .conv-title").innerText()).replace(/\s+/g, " ");
    const says = async (words) => (await transcript(page).innerText()).includes(words);
    const step = (name) => transcript(page).locator(".tool-toggle", { hasText: name }).first();
    const openButton = (name) => step(name).locator("xpath=ancestor::hub-event").getByTestId("open-subagent");
    const openFrom = async (name) => {
      // Once the turn is over its steps are folded into one line.
      if (!(await step(name).isVisible())) await transcript(page).locator("summary.step--summary").first().click();
      await step(name).click();
      await openButton(name).click();
    };
    const back = () => until("it doesn't lead back to the agent", () => page.url() === agent, 5000)
      .catch((error) => { throw Error(`${error.message}: ${page.url()}, not ${agent}`); });
    // The list may still be open from before.
    const unfold = async () => {
      const toggle = list.locator(".tasks-toggle");
      await until("the line for what runs is gone", () => toggle.count());
      if ((await toggle.getAttribute("aria-expanded")) === "false") await toggle.click();
    };

    await until("no line for what runs", () => list.getByText("2 subagents, 1 command running").count());
    agent = page.url();
    await unfold();
    await until("the command isn't listed", () => list.getByText("Run the dev server").count());
    await page.screenshot({ path: path.join(out, "background-open.png") });

    // From the list, while it runs.
    await list.getByRole("button", { name: /Check the links/ }).click();
    await until("the running subagent's page has no task", () => says("Look at every link."));
    if (!/^Check the links .*Working.*Subagent of /.test(await head())) throw Error(`the subagent's header says: ${await head()}`);
    if (!(await pane.innerText()).includes("Read only. To change something, write to")) throw Error("nothing says that the subagent can't be written to");
    await page.screenshot({ path: path.join(out, "subagent-running.png") });
    await page.keyboard.press("Escape");
    await back();

    // From its step, which has no result yet: only the hub's list tells which subagent it is.
    await openFrom("Read the logs");
    await until("the waited-for subagent's page has no task", () => says("Read them all."));
    if (!/^Read the logs .*Working/.test(await head())) throw Error(`the header of the waited-for subagent says: ${await head()}`);
    await until("the subagent's page never says that it ended", async () => / Ended · Subagent of /.test(await head()), 30_000);
    await until("the ended subagent's answer isn't there", () => says("word10"));
    await pane.getByRole("button", { name: "Close subagent" }).last().click();
    await back();

    await unfold();
    await until("the subagent that ended isn't marked", () => list.locator(".task-row--ended", { hasText: "Check the links" }).count());
    await openFrom("Check the links");
    await until("the background subagent's answer isn't there", () => says("word6"));
    if (!/^Check the links Ended · /.test(await head())) throw Error(`the header of the ended subagent says: ${await head()}`);
    await page.reload();
    await until("after a reload the subagent isn't ended with its answer",
      async () => / Ended · /.test(await head()) && says("word6"));
    await page.goBack();
    await back();
    await until("the line stays after everything ended", async () => !(await list.count()), 30_000);

    // One that an Interrupt ends: Claude Code's result of its step doesn't name it, the hub does.
    await composer(page).fill(`Again @do ${JSON.stringify([agentCall("Count the pages", "Count them. @slow 30", false)])}`);
    await page.getByTestId("composer-send").last().click();
    await until("the third subagent isn't listed", () => list.getByText("Count the pages").count(), 30_000);
    // Just after Send, a press in the same place doesn't count as Stop.
    await new Promise((done) => setTimeout(done, 1500));
    await page.getByTestId("composer-stop").last().click();
    await until("the interrupted subagent stays listed", async () => !(await list.count()));
    await step("Count the pages").click();
    const open = openButton("Count the pages");
    await until("the interrupted subagent can't be opened from its step", () => open.count());
    await open.click();
    await until("the interrupted subagent's page has no task", () => says("Count them."));
    if (!/^Count the pages Ended · /.test(await head())) throw Error(`the header of the interrupted subagent says: ${await head()}`);
    await page.goBack();
    await back();

    // A subagent that isn't there is said to be gone, and none is a conversation in History.
    const session = await page.evaluate(() => document.querySelector("hub-transcript").model.key);
    await page.goto(`${url}/c/local/${session}/a00000000000000`);
    await until("a missing subagent isn't said to be gone", () => says("conversation isn’t there anymore"));
    await page.goto(`${url}/history`);
    // The agent is in the list, so History has its row only as the answer to a search.
    const search = page.getByRole("searchbox");
    await search.fill("Run them");
    await until("History's search doesn't find the agent that asked", () => page.locator(".history-row", { hasText: "Run them" }).count());
    // The subagent would be found by its task, which is no part of a name or a folder.
    await search.fill("Look at every link");
    await until("History lists the subagent, or its search has no answer", () => page.getByText("Nothing found for “Look at every link”").count());
  }],
  ["Reload, in the app: draft and page back, without the hub, and into a newer build", async ({ page, url, sessions, questions, stage, reach }) => {
    await continueHere(page, url, sessions.big);
    const address = page.url(), words = "a draft: heron";
    await until("no service worker is in charge", () => page.evaluate(() => !!navigator.serviceWorker.controller));
    const newer = page.locator('meta[name="build"]');
    const pressReload = async (after) => {
      const loaded = page.waitForEvent("load", { timeout: 40_000 });
      await page.getByRole("button", { name: "Reload noclip" }).click(); // beside "Agents"
      await loaded.catch(() => { throw Error(`${after}: Reload didn't reload`); });
      await composer(page).waitFor();
      await until(`${after}: the draft is gone`, async () => (await composer(page).inputValue()) === words);
      if (page.url() !== address) throw Error(`${after}: another page came back, ${page.url()}`);
      await until(`${after}: the conversation is gone`, async () => (await shown(page)).at(-1) === questions.big);
    };
    await composer(page).fill(words);
    await pressReload("with the same build");

    // The hub gets a newer build: the same one, marked, with a worker of another name.
    const change = (file, from, to) => {
      const whole = path.join(stage, "web", file);
      const old = fs.readFileSync(whole, "utf8"), text = old.replace(from, to);
      if (text === old) throw Error(`${file} has nothing like ${from} to change`);
      fs.writeFileSync(whole, text);
      for (const packed of [".br", ".gz"]) fs.rmSync(whole + packed, { force: true });
    };
    change("index.html", "</head>", '<meta name="build" content="newer"></head>');
    change("sw.js", /hub-shell-[0-9a-f]{16}/, "hub-shell-0000000000000002");
    // Out of reach first: the kept copy is still the older build, which also shows that it was.
    reach(false);
    await pressReload("out of the hub's reach");
    if (await newer.count()) throw Error("the newer build came while the hub was out of reach");
    reach(true);
    await pressReload("with a newer build");
    if (!(await newer.count())) throw Error("the newer build didn't come at one press");
    // The other one, in Settings, where the phone has it too.
    await page.getByRole("button", { name: "Settings", exact: true }).click();
    const again = page.waitForEvent("load", { timeout: 40_000 });
    await page.locator("hub-settings").getByRole("button", { name: "Reload noclip" }).click();
    await again.catch(() => { throw Error("Reload in Settings didn't reload"); });
    await page.goto(address);
    await composer(page).waitFor();
    await composer(page).fill("");
  }],
  ["phone width, in the long conversation", async ({ page, url, sessions }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await continueHere(page, url, sessions.big);
    // The app's frame hides what sticks out, so the page itself never scrolls sideways: each
    // part is measured.
    const wrong = await page.evaluate(() => [".conv-header", '[data-testid="transcript"]', ".composer"].flatMap((part) => {
      const el = [...document.querySelectorAll(part)].find((e) => e.getBoundingClientRect().width);
      if (!el) return [`${part} isn't there`];
      const box = el.getBoundingClientRect();
      const over = Math.max(el.scrollWidth - el.clientWidth, box.right - innerWidth, -box.left);
      return over > 1 ? [`${part} is ${Math.round(over)}px too wide`] : [];
    }));
    if (wrong.length) throw Error(wrong.join(", "));
  }],
];
