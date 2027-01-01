// The model and the effort of a new agent: the box says what can be picked, the start names one, and
// Stop and Resume keep it. One that isn't listed goes to the harness as it was picked. An agent that this one starts gets its model.
// It sends the starts itself (docs/design/api.md, "The model and effort of a new agent").
import { isDeepStrictEqual } from "node:util";

export default async ({ page, url, until, asked }) => {
  const replies = new Map(), agents = new Map(), boxes = new Map();
  let hub, n = 0;
  await page.routeWebSocket(/./, (near) => {
    const far = near.connectToServer();
    hub = far;
    near.onMessage((m) => far.send(m));
    far.onMessage((m) => {
      const said = JSON.parse(m);
      if (said.re?.startsWith("verify-")) return void replies.set(said.re, said);
      for (const a of said.agents ?? said.upsert ?? []) if (a.box) agents.set(a.box.agent, a);
      for (const b of Array.isArray(said.boxes) ? said.boxes : []) boxes.set(b.box, b);
      near.send(m);
    });
  });
  const request = async (q) => {
    const id = `verify-${++n}`;
    hub.send(JSON.stringify({ ...q, id }));
    await until(`no answer to ${q.t}`, () => replies.has(id), 30_000);
    const { re, ...said } = replies.get(id);
    return said;
  };
  const is = (what, got, want) => {
    if (!isDeepStrictEqual(got, want)) throw Error(`${what}: ${JSON.stringify(got)}, not ${JSON.stringify(want)}`);
  };
  const rid = () => "b" + [...crypto.getRandomValues(new Uint8Array(32))].map((b) => b.toString(16).padStart(2, "0")).join("");

  await page.goto(`${url}/new`);
  await page.locator(".places-list").getByText("work", { exact: true }).first().click();
  await page.getByLabel("Message").first().fill("Say lynx.");
  await page.getByRole("button", { name: /start/i }).last().click();
  await page.waitForURL(/\/a\//, { timeout: 30_000 });
  await until("the box doesn't say its models", () => [...boxes.values()].some((b) => b.models?.length), 30_000);
  const box = [...boxes.values()].find((b) => b.models?.length);
  // Its own request is in before the next agent's are counted.
  await until("the first agent didn't answer", () => page.getByTestId("transcript").getByText("Done: Say lynx.").count(), 30_000);
  console.log(`      ${box.box} offers ${box.models.map((m) => `${m.value} (${m.efforts?.length ?? 0})`).join(", ")}`);

  const start = (key, more) => request({ t: "agent.start", key, box: box.box, harness: "claude", folder: "work", ...more });
  const model = box.models.find((m) => m.value === "sonnet"), effort = model.efforts.at(-1);
  const before = asked.length;
  const made = await start("m1", { model: model.value, effort, message: { rid: rid(), text: "Say otter." } });
  is("the start", made.t, "ok");
  const record = () => agents.get(made.agent), chosen = (q) => q.model.includes(model.value) && q.effort === effort;
  await until("the record doesn't say it", () => record()?.model === model.name && record()?.effort === effort, 30_000);
  is("an unlisted effort", (await start("m3", { effort: "no-such" })).code, "not_supported");
  // Its own answer: the record is idle before its turn begins, too, and the stand-in notes a request
  // before it answers it.
  await page.goto(page.url().replace(/[^/]+$/, made.agent));
  await until("the new agent didn't answer", () => page.getByTestId("transcript").getByText("Done: Say otter.").count(), 30_000);
  await until("the first turn didn't end", () => record().status !== "working" && record().driver.state === "live", 30_000);
  if (asked.length === before) throw Error("it didn't ask for anything");
  if (!chosen(asked.at(-1))) throw Error(`it asked for ${JSON.stringify(asked.at(-1))}`);

  const run = record().driver.run, ref = record().box;
  is("the Stop", (await request({ t: "agent.stop", key: "s1", box: ref, run })).t, "ok");
  await until("it didn't stop", () => record().driver.resume, 30_000);
  is("the Resume", (await request({ t: "agent.resume", key: "s1r", box: ref, run })).t, "ok");
  await until("the next run has another model or effort", () => record().driver.run !== run && record().model === model.name && record().effort === effort, 30_000);

  // One that it starts gets the model, and not the effort.
  const known = new Set(agents.keys());
  await page.getByTestId("composer-input").fill(`@do [["Bash",{"command":"echo Say heron. | noclip-api start --name helper"}]]`);
  await page.getByTestId("composer-send").last().click();
  await until("no agent was started", () => [...agents.keys()].some((a) => !known.has(a)), 30_000);
  const helper = () => agents.get([...agents.keys()].find((a) => !known.has(a)));
  await until("it doesn't say its model", () => helper().model && helper().effort, 30_000);
  is("the started agent's model", helper().model, model.name);
  if (helper().effort === effort) throw Error("it got the effort, too");

  is("an unlisted model", (await start("m2", { model: "no-such-model", message: { rid: rid(), text: "Say stoat." } })).t, "ok");
  await until("it isn't asked for as it was picked", () => asked.some((q) => q.model === "no-such-model"), 30_000);
};
