// Goes back to the first message again and again while an agent writes, and says, where question 1 isn't seen, whether
// it's missing from what the app holds or only wasn't on screen at that moment. Three devices do it at once where the
// runner can pair more (`device`), as each round is mostly waiting; only the first keeps the agent writing. Each round
// begins once words are seen to come, however long that takes; one where none are doesn't count, and some have to.
export default async ({ page, url, out, sessions, questions, continueHere, until, device }) => {
  const rounds = 18, needed = 3, bad = [];
  let begun = 0, offline = 0, blinks = 0, writing = 0;
  await continueHere(page, url, sessions.small, questions.small);
  const agent = page.url();
  const tab = async (page, sends) => {
    const log = page.getByTestId("transcript"), field = page.getByTestId("composer-input");
    const held = () => page.evaluate(() => {
      const ev = document.querySelector("hub-transcript").model.page?.events ?? [];
      const q = ev.filter((e) => /^Q\d{5}:/.test(e.text ?? "")).map((e) => Number(e.text.slice(1, 6)));
      return { first: q[0], count: q.length, gaps: q.filter((n, i) => i && n !== q[i - 1] + 1) };
    });
    // Waits for words to be added to the newest answer: the prompt has none of them. The end of the
    // log is where it is drawn. False if none came: the turn is over, or the app doesn't show them.
    const comes = async () => {
      let before, running = false;
      for (const until = Date.now() + 10_000; Date.now() < until;) {
        // Which prompt is the last, and the words after it.
        const now = await log.evaluate(async (l) => {
          l.scrollTop = l.scrollHeight; for (let i = 0; i < 2; i++) await new Promise((d) => requestAnimationFrame(d));
          const asks = l.textContent.split("Count slowly.");
          return { id: asks.length, words: asks.length > 1 ? asks.at(-1).match(/\bword\d+\b/g)?.length ?? 0 : 0 };
        });
        if (before && now.id === before.id && now.words > before.words) return true;
        if (now.id !== before?.id) before = now;
        // Just after a reload the app doesn't know yet that a turn runs.
        if (await page.getByTestId("composer-stop").count()) running = true;
        else if (running) return false;
        await page.waitForTimeout(100);
      }
      return false;
    };
    const button = page.getByRole("button", { name: /^(Load earlier messages|Try again)$/ });
    while (begun < rounds) {
      const round = ++begun;
      await page.reload(); await field.waitFor();
      await until("no questions", async () => (await held()).count, 15_000);
      if (sends && await page.getByTestId("composer-stop").count() === 0) { await field.fill("Count slowly. @slow 12"); await page.getByTestId("composer-send").last().click(); }
      if (await comes()) writing++;
      await until("the button never goes", async () => {
        await log.evaluate((l) => { l.scrollTop = 0; });
        // Scrolling up loads too, so the button may go before the click: then it isn't waited for.
        if (await button.count()) await button.evaluate((b) => b.click(), null, { timeout: 300 }).catch(() => {});
        // Neither the button nor its other words, and still so a moment later: before the app is connected it says so instead.
        const more = async () => {
          if (await button.count() || await log.getByText("Loading earlier messages…").count()) return true;
          if (await log.getByText("Earlier messages load when").count()) { offline++; return true; }
          return false;
        };
        if (await more()) return false;
        await page.waitForTimeout(400);
        if (await more()) { blinks++; return false; }
        return true;
      }, 30_000);
      const seen = async () => log.evaluate(async (l) => {
        l.scrollTop = 0; for (let i = 0; i < 2; i++) await new Promise((d) => requestAnimationFrame(d));
        await new Promise((d) => setTimeout(d, 50));
        return { q: [...l.querySelectorAll(".msg-user")].map((r) => /^Q(\d{5}):/.exec(r.innerText)?.[1]).filter(Boolean).slice(0, 3), top: l.scrollTop };
      });
      const one = await seen(), has = await held();
      // `held` has only the pages the model keeps itself: the screen decides.
      if (Number(one.q[0]) !== 1) {
        await page.waitForTimeout(500); bad.push({ round, one, has, later: await seen(), laterHas: await held() });
        await page.screenshot({ path: `${out}/first-${round}.png` });
      }
    }
  };
  const others = device ? [await device(), await device()] : [];
  try {
    for (const other of others) await other.goto(agent);
    // All of them end before anything is closed.
    const ended = await Promise.allSettled([page, ...others].map((p, i) => tab(p, !i)));
    const failed = ended.find((one) => one.status === "rejected");
    if (failed) throw failed.reason;
  } finally {
    for (const other of others) await other.context().close();
  }
  console.log(`      ${begun} rounds, ${writing} with words coming, ${bad.length} without question 1, ${offline} looks before it was connected, ${blinks} where the button only blinked: ${JSON.stringify(bad)}`);
  if (bad.length) throw Error("question 1 wasn't there");
  if (writing < needed) throw Error(`words were seen to come in ${writing} of ${begun} rounds only`);
};
