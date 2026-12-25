// The built-in steps, in order: each a thing the user does, and what has to be true after it.
// A step of your own has the same shape: the default export of a file given with --step.
// It gets what these get, `send`, `until` and `continueHere` among it.

import fs from "node:fs";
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
async function startAgent(page, url, words) {
  await page.goto(`${url}/new`);
  await page.locator(".places-list").getByText("work", { exact: true }).first().click();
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

const count = async (page) => Number(await transcript(page).getAttribute("data-event-count"));
const loading = (page) => transcript(page).getByText("Loading earlier messages…").count();
const settle = () => new Promise((done) => setTimeout(done, 300));

/** The first question in sight, how far below the top of the transcript it stands, and how many
 * events the transcript holds. */
const inSight = (page) => transcript(page).evaluate((log) => {
  const edge = log.getBoundingClientRect();
  const had = Number(log.getAttribute("data-event-count"));
  for (const row of log.querySelectorAll(".msg-user")) {
    const at = row.getBoundingClientRect().top - edge.top;
    const number = /(Q\d{5}):/.exec(row.innerText)?.[1];
    if (number && at >= 0 && at < edge.height) return { had, number, at };
  }
});

/** Scrolls to the top, and says what's in sight there. It looks two frames later: rows out of
 * sight aren't built. */
async function top(page) {
  await transcript(page).evaluate(async (log) => {
    log.scrollTop = 0;
    for (let i = 0; i < 2; i++) await new Promise((done) => requestAnimationFrame(done));
  });
  return inSight(page);
}

/** Goes to the top, as one who wants what's before, and presses "Load earlier messages" if that
 * alone brings nothing: older messages must come, the reader's place staying, or the button go.
 * False once there is nothing left to press; "placed" if the reader's place was checked. */
async function earlier(page) {
  const button = page.getByRole("button", { name: /^(Load earlier messages|Try again)$/ });
  if (!(await button.count()) && !(await loading(page))) return false;
  const had = await count(page);
  const place = await top(page);
  await settle();
  if ((await count(page)) === had && !(await loading(page)) && (await button.count())) {
    // Pressed without scrolling to it: it's in sight.
    await button.evaluate((el) => el.click());
  }
  const oldest = (await shown(page))[0];
  await until(`"Load earlier messages" did nothing: still from question ${oldest}`,
    async () => !(await loading(page)) && ((await count(page)) > had || !(await button.count())), 10_000);
  if (place) {
    await settle();
    const moved = await transcript(page).evaluate((log, { number, at }) => {
      const row = [...log.querySelectorAll(".msg-user")].find((r) => r.innerText.startsWith(`${number}:`));
      return row ? row.getBoundingClientRect().top - log.getBoundingClientRect().top - at : NaN;
    }, place);
    if (!(Math.abs(moved) <= 4)) throw Error(`the reader's place was lost: ${place.number} moved by ${moved}px as earlier messages came`);
  }
  whole(await shown(page));
  return place?.had === had ? "placed" : true;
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
    let placed = 0;
    for (let i = 0; i < 5; i++) {
      const got = await earlier(page);
      if (!got) throw Error(`no "Load earlier messages" button, at question ${(await shown(page))[0]}`);
      if (got === "placed") placed++;
    }
    if (!placed) throw Error("the reader's place was never checked: no page was caught before it came");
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
  ["a subagent and a command in the background are listed until they end", async ({ page, url, out }) => {
    const calls = [
      ["Agent", { description: "Check the links", prompt: "Count. @slow 8", subagent_type: "general-purpose", run_in_background: true }],
      ["Bash", { command: "sleep 15", description: "Run the dev server", run_in_background: true }],
    ];
    await startAgent(page, url, `Run them @do ${JSON.stringify(calls)}`);
    const list = page.getByTestId("tasks");
    await until("no line for what runs in the background", () => list.getByText("1 subagent, 1 command running").count());
    await list.locator(".tasks-toggle").click();
    await until("the subagent isn't listed", () => list.getByText("Check the links").count());
    await until("the command isn't listed", () => list.getByText("Run the dev server").count());
    await page.screenshot({ path: path.join(out, "background-open.png") });
    await until("the subagent that ended isn't marked", () => list.locator(".task-row--ended", { hasText: "Check the links" }).count(), 30_000);
    await until("the line stays after everything ended", async () => !(await list.count()), 30_000);
  }],
  ["Reload, in the app: draft and page back, without the hub, and into a newer build", async ({ page, url, sessions, questions, stage, reach }) => {
    await continueHere(page, url, sessions.big);
    const address = page.url(), words = "a draft: heron";
    await until("no service worker is in charge", () => page.evaluate(() => !!navigator.serviceWorker.controller));
    const newer = page.locator('meta[name="build"]');
    const pressReload = async (after) => {
      await page.getByRole("button", { name: "More", exact: true }).click();
      const loaded = page.waitForEvent("load", { timeout: 40_000 });
      await page.getByRole("dialog").getByRole("button", { name: "Reload noclip" }).click();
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
