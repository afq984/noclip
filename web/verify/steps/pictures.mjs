// A picture in a host agent's answer shows in place; changed or gone files are said; a Read step shows what the agent saw and opens its file.
import zlib from "node:zlib";
function png(w, h, [r, g, b]) {
  const crcT = Array.from({ length: 256 }, (_, n) => { for (let k = 0; k < 8; k++) n = n & 1 ? 0xedb88320 ^ (n >>> 1) : n >>> 1; return n >>> 0; });
  const crc = (d) => { let c = ~0 >>> 0; for (const x of d) c = (crcT[(c ^ x) & 255] ^ (c >>> 8)) >>> 0; return ~c >>> 0; };
  const chunk = (t, d) => { const body = Buffer.concat([Buffer.from(t), d]), len = Buffer.alloc(4), sum = Buffer.alloc(4); len.writeUInt32BE(d.length); sum.writeUInt32BE(crc(body)); return Buffer.concat([len, body, sum]); };
  const head = Buffer.alloc(13); head.writeUInt32BE(w, 0); head.writeUInt32BE(h, 4); head.set([8, 2, 0, 0, 0], 8);
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(w * 3).map((_, i) => [r, g, b][i % 3])]);
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk("IHDR", head), chunk("IDAT", zlib.deflateSync(Buffer.concat(Array(h).fill(row)))), chunk("IEND", Buffer.alloc(0))]).toString("base64");
}
export default async ({ page, url, out, until }) => {
  const log = page.locator('[data-testid="transcript"]'), field = page.getByTestId("composer-input");
  const say = async (text, done) => { const n = await done().count(); await field.fill(text); await page.getByTestId("composer-send").last().click(); await until(`nothing came of ${text.slice(0, 50)}`, async () => (await done().count()) > n, 30000); };
  const ran = () => log.getByText("Done: the step ran");
  const loaded = () => log.locator("img").evaluateAll((all) => all.filter((i) => i.complete && i.naturalWidth > 1).map((i) => `${i.naturalWidth}x${i.naturalHeight}`));
  const make = (w, h, c) => `@do ${JSON.stringify([["Bash", { command: `mkdir -p site && echo ${png(w, h, c)} | base64 -d > site/shot.png` }]])}`;
  // Only what's in sight is drawn: scroll up until it's there, as a reader does.
  const find = (what, there) => until(what, async () => { if (await there().count()) return true; await log.evaluate((e) => { e.scrollTop -= e.clientHeight * 0.6; }); await new Promise((r) => setTimeout(r, 150)); return (await there().count()) > 0; }, 20000);
  await page.goto(`${url}/new`);
  await page.locator(".places-list").getByText("work", { exact: true }).first().click();
  await page.getByLabel("Message").first().fill(make(640, 400, [40, 90, 180]));
  await page.getByRole("button", { name: /start/i }).last().click();
  await page.waitForURL(/\/a\//, { timeout: 30000 });
  await until("no first answer", () => ran().count(), 30000);
  await say("It is this:\n\n![The shot](site/shot.png)", () => log.locator("img"));
  await until("the picture didn't load", async () => (await loaded()).includes("640x400"));
  await page.screenshot({ path: `${out}/picture-answer.png` });
  await say(`@do ${JSON.stringify([["Read", { file_path: "site/shot.png" }]])}`, ran);
  await new Promise((r) => setTimeout(r, 1100));
  await say(make(300, 500, [180, 60, 60]), ran);
  await page.reload(); await field.waitFor();
  await find("a changed file isn't said to have changed", () => log.getByText(/^Changed/));
  await page.screenshot({ path: `${out}/picture-changed.png` });
  const row = () => log.locator(".step, .tool-toggle").filter({ hasText: "shot.png" }).filter({ hasText: "Read" });
  await page.reload(); await field.waitFor(); await find("no Read step", row);
  const before = (await loaded()).length;
  await log.locator(".step, .tool-toggle").filter({ hasText: "shot.png" }).filter({ hasText: "Read" }).last().click();
  await until("the step's picture didn't load", async () => (await loaded()).filter((s) => s === "640x400").length > 0 && (await loaded()).length > before);
  await page.screenshot({ path: `${out}/picture-step.png` });
  // "Open file" needs a full path, which real agents give; open-file.spec.ts covers it.
  await say(`@do ${JSON.stringify([["Bash", { command: "rm site/shot.png" }]])}`, ran);
  await page.reload(); await field.waitFor();
  await find("a missing picture isn't said", () => log.getByText(/not there anymore/));
  await page.setViewportSize({ width: 390, height: 844 });
  await page.screenshot({ path: `${out}/picture-gone-phone.png` });
};
