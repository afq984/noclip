// A background subagent's report with a real Claude Code, at a desk and on a phone: one that arrives
// during a turn and one that begins a turn of an idle agent, drawn as one folded row, with its
// characters as written and its original; the same after a reload; a command's row next to them.
// Needs a stand-in with `@wait` (a line of its own holds the answer back).
export default async ({ page, url, out, until, device }) => {
  const problems = [], errors = [];
  // At a desk and on a phone at once: most of it is waiting for the agent.
  const at = async (size, viewport, page) => {
    const log = page.getByTestId("transcript"), field = page.getByTestId("composer-input");
    // The step that started a subagent has the same test ID: a report's row is the one among steps.
    const rows = log.locator(".steps[data-testid=subagent]");
    const idle = async () => / Idle\b|Idle ·/.test((await page.getByTestId("conversation").locator("header .conv-title").innerText()).replace(/\s+/g, " "));
    // The stand-in answers "Done: <what it was asked>", so the report is this, whole (under 200 characters).
    const asked = (name, wait) => `${name}.\n\n## Findings\n\n- **two** links are \`dead\`\n\na < b && c\n\n[FAIL]: TestFoo${wait ? `\n\n@wait ${wait}` : ""}`;
    const agent = (description, prompt) => ["Agent", { description, prompt, subagent_type: "general-purpose", run_in_background: true }];
    // Where the `i`th row stands to the agent's answer to the message before it.
    const stands = (i, where) => rows.nth(i).evaluate((row, { i, where }) => {
      const answer = [...row.closest("[data-testid=transcript]").querySelectorAll('hub-event [data-kind="text"], hub-event .prose')]
        .filter((e) => !e.closest("[data-testid=subagent]") && e.textContent.includes("Done: the step ran"))[i];
      return !!answer && !!(row.compareDocumentPosition(answer) & (where === "before" ? Node.DOCUMENT_POSITION_FOLLOWING : Node.DOCUMENT_POSITION_PRECEDING));
    }, { i, where });
    let touch;

    /** Looks at the `i`th row, folded and open, and returns what it shows, to compare after a reload. */
    const look = async (size, i, kind, name, recorded) => {
      const row = rows.nth(i), head = row.locator("summary"), said = (what) => problems.push(`${size}, ${kind}: ${what}`);
      await row.scrollIntoViewIfNeeded();
      if (await row.getAttribute("open") !== null) await head.click();
      const folded = (await head.innerText()).replace(/\s+/g, " ").trim();
      if (!folded.startsWith("Subagent reported")) said(`the row says ${JSON.stringify(folded)}`);
      if (/\*\*|##|`|&lt;|&amp;|task-notification/.test(folded)) said(`marks or escapes in the folded row: ${folded}`);
      if (await row.locator(".report").isVisible()) said("the folded row shows the report");
      if ((await head.boundingBox()).height > 60) said("the folded row is more than one row high");
      await head.click();
      const report = row.locator(".report .prose");
      await report.waitFor();
      const drawn = await report.innerText();
      for (const words of [name, "Findings", "two links are dead", "a < b && c", "[FAIL]: TestFoo"])
        if (!drawn.includes(words)) said(`the formatted report lacks ${JSON.stringify(words)}`);
      if (/\*\*|##|&lt;|&amp;/.test(drawn)) said(`marks or escapes in the formatted report: ${JSON.stringify(drawn)}`);
      if (!(await report.locator("strong", { hasText: "two" }).count()) || !(await report.locator("li").count()) || !(await report.locator("code", { hasText: "dead" }).count()))
        said("the report isn't formatted");
      await row.screenshot({ path: `${out}/report-${size}-${kind}.png` });
      await row.getByRole("button", { name: "Show original" }).click();
      const original = (await row.locator(".report pre").first().innerText()).trim();
      if (original !== recorded) said(`the original is ${JSON.stringify(original)}, not ${JSON.stringify(recorded)}`);
      await row.screenshot({ path: `${out}/report-${size}-${kind}-original.png` });
      await row.getByRole("button", { name: "Hide original" }).click();
      await head.click();
      return { folded, drawn, original };
    };
    const command = async (size) => {
      const row = rows.nth(2), head = row.locator("summary");
      await row.scrollIntoViewIfNeeded();
      const words = (await head.innerText()).replace(/\s+/g, " ").trim();
      if (/subagent/i.test(words) || !words.includes("Run the dev server")) problems.push(`${size}, command: its row says ${JSON.stringify(words)}`);
      await row.screenshot({ path: `${out}/report-${size}-command.png` });
      return words;
    };
    const send = async (text) => {
      await until("the agent isn't idle", idle, 40_000);
      await field.fill(text);
      await page.getByTestId("composer-send").last().click();
    };

    try {
      await page.setViewportSize(viewport);
      if (size === "phone") {
        touch = await page.context().newCDPSession(page);
        await touch.send("Emulation.setDeviceMetricsOverride", { ...viewport, deviceScaleFactor: 2, mobile: true });
        await touch.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 1 });
      }
      await page.goto(`${url}/new`);
      await page.locator(".places-list").getByText("work", { exact: true }).first().click();

      // During a turn: the subagent answers at once, while the agent waits for a command of its own.
      const calls = [agent("Check the links", asked("During")), ["Bash", { command: "sleep 12", description: "Wait a little" }]];
      await page.getByLabel("Message").first().fill(`Run it @do ${JSON.stringify(calls)}`);
      await page.getByRole("button", { name: /start/i }).last().click();
      await page.waitForURL(/\/a\//, { timeout: 30_000 });
      await until(`${size}: no row for the report during the turn`, () => rows.count(), 30_000);
      await until(`${size}: the first turn didn't end`, idle, 40_000);
      // Or this wasn't the kind it's meant to be: a report within a turn stands before the answer.
      if (!(await stands(0, "before"))) throw Error(`${size}: the first report came after the turn, not during it`);
      const first = await look(size, 0, "during", "During", `Done: ${asked("During")}`);

      // Beginning a turn: the agent has long finished when the subagent answers.
      await send(`Again @do ${JSON.stringify([agent("Read the logs", asked("Later", 8))])}`);
      await until(`${size}: the second turn didn't end`, async () => (await log.getByText("Done: the step ran").count()) >= 2, 30_000);
      if ((await rows.count()) !== 1) throw Error(`${size}: the second report came before the turn ended`);
      await until(`${size}: no row for the report that begins a turn`, async () => (await rows.count()) === 2, 30_000);
      // The stand-in's own answer to the report quotes its end, `@wait` and all, so it waits too.
      await new Promise((done) => setTimeout(done, 1500));
      await until(`${size}: the turn the report began didn't end`, idle, 40_000);
      if (!(await stands(1, "after"))) throw Error(`${size}: the second report didn't begin a turn`);
      const second = await look(size, 1, "idle", "Later", `Done: ${asked("Later", 8)}`);

      await send(`And @do ${JSON.stringify([["Bash", { command: "sleep 3; echo heron", description: "Run the dev server", run_in_background: true }]])}`);
      await until(`${size}: no row for the command`, async () => (await rows.count()) === 3, 30_000);
      await until(`${size}: the command's turn didn't end`, idle, 40_000);
      const third = await command(size);
      if ((await rows.count()) !== 3) problems.push(`${size}: ${await rows.count()} rows for three reports`);
      if (await log.locator(".folded-steps .steps[data-testid=subagent]").count()) problems.push(`${size}: a report is folded among steps`);
      if ((await log.innerText()).includes("Agent · completed")) problems.push(`${size}: the old card is still drawn`);

      await page.reload();
      await until(`${size}: after a reload the rows aren't there`, async () => (await rows.count()) === 3, 20_000);
      const after = [await look(size, 0, "during", "During", `Done: ${asked("During")}`), await look(size, 1, "idle", "Later", `Done: ${asked("Later", 8)}`)];
      for (const [i, was] of [first, second].entries())
        for (const part of ["folded", "drawn", "original"])
          if (after[i][part] !== was[part]) problems.push(`${size}: report ${i + 1} after a reload: ${part} is ${JSON.stringify(after[i][part])}, live it was ${JSON.stringify(was[part])}`);
      const words = await command(size);
      if (words !== third) problems.push(`${size}: after a reload the command's row says ${words}, not ${third}`);
    } finally {
      await page.screenshot({ path: `${out}/reports-last-${size}.png` }).catch(() => {});
      await touch?.send("Emulation.clearDeviceMetricsOverride").catch(() => {});
      await touch?.send("Emulation.setTouchEmulationEnabled", { enabled: false }).catch(() => {});
    }
  };
  // Another device's page where the runner can pair one: a tab behind another is slow to draw.
  const phone = device ? await device() : await page.context().newPage();
  try {
    phone.setDefaultTimeout(15_000);
    phone.on("pageerror", (error) => errors.push(String(error)));
    const ended = await Promise.allSettled([at("desk", { width: 1106, height: 723 }, page), at("phone", { width: 390, height: 844 }, phone)]);
    const failed = ended.find((one) => one.status === "rejected");
    if (failed) throw failed.reason;
  } finally {
    await (device ? phone.context() : phone).close();
  }
  if (errors.length) throw Error(`page error on the phone: ${errors[0]}`);
  if (problems.length) throw Error([...new Set(problems)].join("\n      "));
};
