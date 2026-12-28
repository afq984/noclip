// A link in a host agent's answer opens the file at its line; Back returns to the draft; a missing file says so; Download gives the bytes.
import fs from "node:fs";
export default async ({ page, url, out, until, send }) => {
  for (const size of [{ width: 1106, height: 723 }, { width: 390, height: 844 }]) {
    await page.setViewportSize(size);
    await page.goto(`${url}/new`);
    await page.locator(".places-list").getByText("work", { exact: true }).first().click();
    await page.getByLabel("Message").first().fill(`@do [["Bash",{"command":"mkdir -p site/src && seq 30000 | sed 's/^/line /' > site/src/main.go"}]]`);
    await page.getByRole("button", { name: /start/i }).last().click();
    await page.waitForURL(/\/a\//, { timeout: 30000 });
    const log = page.locator('[data-testid="transcript"]');
    await until("no first answer", () => log.getByText("Done: the step ran").count(), 30000);
    const field = page.getByTestId("composer-input");
    await field.fill("[server](site/src/main.go:25120) [gone](site/no.go)");
    await page.getByTestId("composer-send").last().click();
    await until("the answer has no links", () => log.getByRole("link", { name: "server" }).or(log.getByRole("button", { name: "server", exact: true })).count(), 30000);
    await field.fill("a draft: heron");
    const link = (name) => log.getByRole("link", { name }).or(log.getByRole("button", { name, exact: true })).last();
    await link("server").click();
    const line = page.getByText("line 25120", { exact: true });
    await line.waitFor();
    await until("the line isn't in sight", () => line.evaluate((e) => { const r = e.getBoundingClientRect(); return r.top > 60 && r.bottom < innerHeight; }));
    await page.screenshot({ path: `${out}/link-${size.width}.png` });
    const [got] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: /download/i }).or(page.getByRole("link", { name: /download/i })).first().click()]);
    const text = fs.readFileSync(await got.path(), "utf8");
    if (text.split("\n").length !== 30001) throw Error(`the download has ${text.split("\n").length} lines`);
    await page.goBack();
    await until("the draft is gone", async () => (await field.inputValue()) === "a draft: heron");
    await link("gone").click();
    await until("a missing file isn't said", async () => /There.s no file here now/.test(await page.locator("body").innerText()));
    await page.screenshot({ path: `${out}/link-gone-${size.width}.png` });
    await page.goBack();
    await field.fill("");
  }
};
