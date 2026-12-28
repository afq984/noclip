// Stop while two commands run: neither is said to be denied or to have failed, on the agent's page
// and on the conversation's read-only page.
export default async ({ page, url, out, until }) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  const agents = new Map();
  await page.routeWebSocket(/./, (near) => {
    const far = near.connectToServer();
    near.onMessage((m) => far.send(m));
    far.onMessage((m) => { const said = JSON.parse(m); for (const a of said.agents ?? said.upsert ?? []) if (a.box) agents.set(a.box.agent, a); near.send(m); });
  });
  const log = page.getByTestId("transcript");
  const row = (words) => log.locator(".tool-toggle", { hasText: words }).last();
  const looks = async (where) => {
    for (const words of ["sleep 41", "sleep 42"]) {
      await until(`${where}: no row for ${words}`, () => row(words).count(), 15000);
      await until(`${where}: ${words} isn't said to be stopped`, async () => (await row(words).locator(".chip").last().innerText()) === "stopped", 15000)
        .catch(async (error) => { throw Error(`${error.message}, but: ${await row(words).innerText()}`); });
      if (await row(words).locator(".chip--danger").count()) throw Error(`${where}: ${words} is in red`);
    }
    if (/denied|failed/.test(await log.innerText())) throw Error(`${where}: it says denied or failed`);
    await page.screenshot({ path: `${out}/interrupted-${where}.png` });
  };
  try {
    await page.goto(`${url}/new`);
    await page.locator(".places-list").getByText("work", { exact: true }).first().click();
    const both = ["sleep 41", "sleep 42"].map((command) => ["Bash", { command }]);
    await page.getByLabel("Message").first().fill(`Run them @do ${JSON.stringify(both)}`);
    await page.getByRole("button", { name: /start/i }).last().click();
    await page.waitForURL(/\/a\//, { timeout: 30000 });
    await until("the second command has no row", () => row("sleep 42").count(), 30000);
    await new Promise((done) => setTimeout(done, 2000)); // so that one has begun
    await page.getByTestId("composer-stop").last().click();
    await looks("agent");
    await page.reload();
    await looks("agent-reloaded");
    const { conv } = [...agents.values()].findLast((a) => decodeURIComponent(page.url()).includes(a.box.agent));
    await page.goto(`${url}/c/local/${conv.key}`);
    await looks("read-only");
  } finally { await page.screenshot({ path: `${out}/interrupted-last.png` }).catch(() => {}); }
};
