// Comments on lines of a text and a Markdown file go to a real agent with the next message, are drawn
// on it, also after a reload, and stay behind when the message is a command. At a desk and on a phone.
export default async ({ page, url, out, until }) => {
  const log = page.getByTestId("transcript"), field = page.getByTestId("composer-input"), view = page.locator("hub-file-view");
  const send = async (text) => {
    await field.fill(text);
    await page.getByTestId("composer-send").last().click();
    await until(`"${text.slice(0, 50)}" stays in the field`, async () => (await field.inputValue()) === "", 10_000);
  };
  const said = async (words) => (await log.innerText()).includes(words);
  let touch;
  try {
  for (const [size, viewport] of [["desk", { width: 1106, height: 723 }], ["phone", { width: 390, height: 844 }]]) {
    await page.setViewportSize(viewport);
    if (size === "phone") {
      // A finger, not a mouse in a narrow window: the app then has taps and the bar below.
      touch = await page.context().newCDPSession(page);
      await touch.send("Emulation.setDeviceMetricsOverride", { ...viewport, deviceScaleFactor: 2, mobile: true });
      await touch.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 1 });
      if (!(await page.evaluate(() => matchMedia("(pointer: coarse)").matches))) throw Error("the pointer isn't a finger");
    }
    await page.goto(`${url}/new`);
    await page.locator(".places-list").getByText("work", { exact: true }).first().click();
    await page.getByLabel("Message").first().fill(`Go @do [["Bash",{"command":"mkdir -p notes && seq 300 | sed 's/^/line /' > notes/list.txt && printf '# Plan\\n\\nFirst part.\\n\\n- one\\n- two\\n' > notes/plan.md"}]]`);
    await page.getByRole("button", { name: /start/i }).last().click();
    await page.waitForURL(/\/a\//, { timeout: 30_000 });
    await until("no first answer", () => said("Done: the step ran"), 30_000);
    await send("[list](notes/list.txt:120) [plan](notes/plan.md)");
    const link = (name) => log.getByRole("link", { name, exact: true }).or(log.getByRole("button", { name, exact: true })).last();
    await until("the answer has no links", () => link("plan").count(), 30_000);

    const comment = async (at, plus, words) => {
      if (await view.getByRole("button", { name: "Comment", exact: true }).count() || !(await plus.count())) {
        await at.click({ position: { x: 90, y: 8 } });
        await view.getByRole("button", { name: "Comment", exact: true }).click();
      } else await plus.click();
      await view.getByPlaceholder("Comment…").fill(words);
      await view.getByRole("button", { name: "Add comment" }).click();
      await view.getByText(words).waitFor();
    };
    const phone = size === "phone";
    const none = view.locator("no-such");
    await link("list").click();
    await view.locator("#L122").waitFor();
    if (phone) {
      await view.locator("#L122").click({ position: { x: 90, y: 8 } });
      await view.getByRole("button", { name: "Comment", exact: true }).click();
      await view.getByPlaceholder("Comment…").fill("Why this one?");
      await view.getByRole("button", { name: "Add comment" }).click();
    } else await comment(view.locator("#L122"), view.getByRole("button", { name: "Comment on line 122", exact: true }), "Why this one?");
    await page.goBack();
    await link("plan").click();
    const part = view.getByText("First part.", { exact: true });
    await part.waitFor();
    if (!phone) await part.hover();
    if (phone) await comment(part, none, "Say when.");
    else {
      await view.getByRole("button", { name: /comment/i }).nth(1).click();
      await view.getByPlaceholder("Comment…").fill("Say when.");
      await view.getByRole("button", { name: "Add comment" }).click();
    }
    await page.screenshot({ path: `${out}/comments-${size}-file.png` });
    await page.goBack();
    await until("the chip doesn't say two", async () => (await page.locator("body").innerText()).includes("2 comments"));

    // Kept over a reload, and behind a command.
    await page.reload();
    await until("the comments are gone after a reload", async () => (await page.locator("body").innerText()).includes("2 comments"), 15_000);
    await field.fill("/compact");
    await until("nothing says that they stay", async () => /2 comments stay for your next message/.test(await page.locator("body").innerText()));
    await page.screenshot({ path: `${out}/comments-${size}-command.png` });
    await field.fill("");

    await send("Please look.");
    // The stand-in repeats the last lines of what it got.
    const got = ["Comment: Why this one?", "notes/plan.md, line 3", "First part.", "Comment: Say when."];
    await until("the agent didn't get the comments", async () => { const all = await log.innerText(); return got.every((w) => all.includes(w)); }, 30_000);
    const drawn = async () => {
      const mine = (await log.innerText()).split("Please look.").at(-1).split("Done:")[0];
      return ["list.txt:122", "Why this one?", "plan.md:3", "Say when."].every((w) => mine.includes(w)) && !mine.includes("The quoted lines are");
    };
    await until("the message doesn't show its comments", drawn);
    await page.reload();
    await until("after a reload the message doesn't show its comments", drawn, 15_000);
    if ((await page.locator("body").innerText()).includes("2 comments\n")) throw Error("the comments still wait");
    await page.screenshot({ path: `${out}/comments-${size}-sent.png` });
  }
  } finally {
    // The next step has its mouse again.
    await touch?.send("Emulation.setTouchEmulationEnabled", { enabled: false });
    await touch?.send("Emulation.clearDeviceMetricsOverride");
    await touch?.detach();
  }
};
