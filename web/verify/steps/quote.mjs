// Words of the conversation, quoted twice into the field, reach a real agent as "> " lines, at a desk and on a phone.
export default async ({ page, url, out, until }) => {
  const log = page.getByTestId("transcript"), field = page.getByTestId("composer-input");
  const quote = page.getByRole("button", { name: "Quote", exact: true });
  let touch;
  try {
  for (const [size, viewport] of [["desk", { width: 1106, height: 723 }], ["phone", { width: 390, height: 844 }]]) {
    await page.setViewportSize(viewport);
    if (size === "phone") {
      touch = await page.context().newCDPSession(page);
      await touch.send("Emulation.setDeviceMetricsOverride", { ...viewport, deviceScaleFactor: 2, mobile: true });
      await touch.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 1 });
    }
    await page.goto(`${url}/new`);
    await page.locator(".places-list").getByText("work", { exact: true }).first().click();
    await page.getByLabel("Message").first().fill("The first otter. The second otter.");
    await page.getByRole("button", { name: /start/i }).last().click();
    await page.waitForURL(/\/a\//, { timeout: 30_000 });
    await until("no first answer", async () => /Done:/.test(await log.innerText()), 30_000);
    await until("the agent isn't idle", async () => (await page.locator("body").innerText()).includes("Idle"), 30_000);

    const take = async (words) => {
      const found = await log.evaluate((el, words) => {
        document.activeElement?.blur?.();
        const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT); let n;
        while ((n = walk.nextNode())) {
          const at = n.data.indexOf(words); if (at < 0) continue;
          const r = document.createRange(); r.setStart(n, at); r.setEnd(n, at + words.length);
          getSelection().removeAllRanges(); getSelection().addRange(r); return true;
        }
        return false;
      }, words);
      if (!found) throw Error(`"${words}" isn't in the conversation`);
      await quote.waitFor();
      if (size === "phone") {
        // A finger's tap, as the system sends it.
        const b = await quote.boundingBox(), at = { x: b.x + b.width / 2, y: b.y + b.height / 2 };
        await touch.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [at] });
        await touch.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      } else await quote.click();
      await until(`"${words}" isn't quoted`, async () => (await field.inputValue()).includes(`> ${words}\n`), 5_000);
    };
    await take("first otter");
    await field.press("End"); await page.keyboard.type("Why this one?");
    await take("second otter");
    await page.keyboard.type("And this?");
    const want = "> first otter\nWhy this one?\n\n> second otter\nAnd this?";
    if ((await field.inputValue()) !== want) throw Error(`the field has ${JSON.stringify(await field.inputValue())}`);
    await page.screenshot({ path: `${out}/quote-${size}-field.png` });
    await page.getByTestId("composer-send").last().click();
    await until("the message stays in the field", async () => (await field.inputValue()) === "", 10_000);
    const drawn = async () => {
      const said = await log.innerText();
      return said.includes("Why this one?") && said.split("Done:").length > 2 && (await log.locator(".own-quote").count()) === 2;
    };
    await until("the sent message or its answer isn't there", drawn, 30_000).catch(async (e) => { console.log((await log.innerText()).slice(-1200)); throw e; });
    await page.reload();
    await until("after a reload it isn't there", drawn, 15_000);
    await page.screenshot({ path: `${out}/quote-${size}-sent.png` });
  }
  } finally {
    await touch?.send("Emulation.clearDeviceMetricsOverride").catch(() => {});
    await touch?.send("Emulation.setTouchEmulationEnabled", { enabled: false }).catch(() => {});
  }
};
