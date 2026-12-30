// An Antigravity conversation that noclip didn't start, in History: found by its words and its folder,
// opened, and followed while its program goes on. The one of its subagent isn't listed.
import { readdir } from "node:fs/promises";
import path from "node:path";
import readline from "node:readline";
import { spawn } from "node:child_process";

export default async ({ page, url, out, until }) => {
  const home = process.env.HOME, cwd = path.join(home, "work");
  const program = spawn(path.join(home, ".local/bin/agy"), ["acp", "--stdio"], { cwd, stdio: ["pipe", "pipe", "ignore"] });
  const answers = new Map();
  readline.createInterface({ input: program.stdout }).on("line", (line) => {
    const said = JSON.parse(line);
    if (said.id !== undefined && !said.method) answers.get(said.id)?.(said);
  });
  const kept = async () => (await readdir(path.join(home, ".gemini/antigravity-cli/conversations")).catch(() => []))
    .filter((name) => name.endsWith(".db")).length;
  const before = await kept();
  let last = 0;
  const ask = (method, params) => new Promise((done, fail) => {
    const id = ++last;
    answers.set(id, (said) => (said.error ? fail(Error(`${method}: ${JSON.stringify(said.error)}`)) : done(said.result)));
    program.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
  });
  const transcript = page.getByTestId("transcript");
  const shows = (words) => until(`"${words}" isn't shown`, () => transcript.getByText(words, { exact: true }).count(), 20_000);
  try {
    await ask("initialize", { protocolVersion: 1, clientCapabilities: {} });
    const { sessionId } = await ask("session/new", { cwd, mcpServers: [] });
    const say = (text) => ask("session/prompt", { sessionId, prompt: [{ type: "text", text }] });
    await say("Say heron.");
    await say(`@do ${JSON.stringify([["invoke_subagent", { TypeName: "research", Role: "Watcher", Prompt: "Say egret." }]])}`);
    await until("the subagent has no conversation", async () => (await kept()) === before + 2);
    await page.goto(`${url}/history`);
    const rows = page.locator(".history-row");
    const row = rows.filter({ hasText: "Say heron." });
    await row.waitFor();
    if (await rows.filter({ hasText: "egret" }).count()) throw Error("the subagent's conversation is listed");
    if (!(await row.innerText()).includes("~/work")) throw Error(`the row is ${JSON.stringify(await row.innerText())}`);
    await page.getByRole("searchbox").fill("say HERON");
    await until("the search doesn't find just it", async () => (await rows.count()) === 1 && (await row.count()) === 1);
    await page.screenshot({ path: path.join(out, "history-agy-found.png") });
    await row.click();
    await shows("Done: Say heron.");
    if (!page.url().endsWith(`/c/local/agy/${sessionId}`)) throw Error(`opens ${page.url()}`);
    await say("Say ibis.");
    await shows("Done: Say ibis.");
    program.stdin.end();
    await until("the program doesn't end", () => program.exitCode !== null, 20_000);
    await page.reload();
    await shows("Done: Say ibis.");
  } finally {
    program.kill();
  }
};
