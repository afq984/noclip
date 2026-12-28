import assert from "node:assert/strict";
import { test } from "node:test";
import type { Agent, ClientMessage, LeftCommand } from "../shared/protocol.ts";
import { beforeResume, leftSays, LeftEnds, rowWords } from "./left.ts";
import type { HubStore } from "./model.ts";

const command = (pid: number): LeftCommand => ({
  run: "j",
  pid,
  start: pid,
  since: 0,
  command: `sleep ${pid}`,
});
const agent = (state: string, commands?: LeftCommand[], run = "j") =>
  ({
    m: "box:host",
    term: "a",
    box: { box: "host", agent: "a" },
    driver: { state, run },
    ...(commands ? { left: { commands } } : {}),
  }) as unknown as Agent;

test("an ended agent's row says what it left, and a resumed one's doesn't", () => {
  assert.equal(
    leftSays(agent("stopped", [command(1), command(2)])),
    "2 commands left running",
  );
  assert.equal(
    leftSays(agent("failed", [command(1)])),
    "1 command left running",
  );
  assert.equal(leftSays(agent("live", [command(1)], "k")), undefined);
  assert.equal(
    beforeResume(agent("live", [command(1)], "k"), [command(1)]),
    " before Resume",
  );
  assert.equal(beforeResume(agent("stopped", [command(1)]), [command(1)]), "");
  assert.equal(leftSays(agent("stopped", [])), undefined);
});

test("a row is ending, then ended or not, and End is back after no answer", async () => {
  const ends = new LeftEnds();
  let now = 1000;
  ends.now = () => now;
  const sent: ClientMessage[] = [];
  let answer: object | undefined = { t: "ok" };
  const model = {
    online: true,
    id: () => "1",
    askRequest: async (m: ClientMessage) => (sent.push(m), answer),
  } as unknown as HubStore;
  const both = agent("stopped", [command(1), command(2)]);
  await ends.end(model, both, [command(1)]);
  assert.deepEqual(sent[0], {
    t: "agent.endLeft",
    id: "1",
    box: { box: "host", agent: "a" },
    commands: [{ run: "j", pid: 1, start: 1 }],
  });
  assert.equal(ends.state(both, command(1)), "ending");
  assert.equal(ends.state(both, command(2)), "");
  now += 20_000;
  assert.equal(ends.state(both, command(1)), "stuck");
  const one = agent("stopped", [command(2)]);
  assert.equal(ends.state(one, command(1)), "ended");
  assert.deepEqual(
    ends.rows(one).map((c) => c.pid),
    [1, 2],
  );
  ends.toggle(one);
  ends.toggle(one);
  assert.deepEqual(
    ends.rows(one).map((c) => c.pid),
    [2],
  );
  answer = undefined;
  await ends.end(model, one, [command(2)]);
  assert.equal(ends.state(one, command(2)), "");
});

test("the open list's rows stay: what ends keeps its place, and what is new is counted", () => {
  const ends = new LeftEnds();
  const pids = (a: Agent) => ends.rows(a).map((c) => c.pid);
  const three = agent("stopped", [command(2), command(3), command(4)]);
  ends.toggle(three);
  const two = agent("stopped", [command(1), command(3), command(4)]);
  assert.deepEqual(pids(two), [2, 3, 4]);
  assert.equal(ends.unseen(two), 1);
  assert.equal(ends.state(two, command(2)), "ended");
  assert.equal(ends.state(two, command(3)), "");
  assert.deepEqual(pids(agent("stopped", [])), [2, 3, 4]);
  // The hub can't tell: nothing is said to have ended, and the rows stay.
  assert.deepEqual(pids(agent("stopped")), [2, 3, 4]);
  assert.equal(ends.state(agent("stopped"), command(3)), "");
  assert.deepEqual(pids(two), [2, 3, 4]);
  ends.toggle(two);
  assert.deepEqual(pids(two), [1, 3, 4]);
});

test("a closed list is empty while the hub can't tell", () => {
  assert.deepEqual(new LeftEnds().rows(agent("stopped")), []);
});

const reads = (command: string, all: string[]) => rowWords(all).get(command);
const alone = (command: string) => reads(command, [command]);

test("a row leaves out where a program or script is", () => {
  for (const [command, said] of [
    [
      "/usr/bin/bazel test //web:acceptance_test",
      "bazel test //web:acceptance_test",
    ],
    [
      "node /srv/app/node_modules/.bin/vite --port 5173",
      "node vite --port 5173",
    ],
    [
      "/usr/bin/python3.13 ~/tools/serve.py /srv/www",
      "python3.13 serve.py /srv/www",
    ],
    ["./run.sh /tmp/x", "run.sh /tmp/x"],
    ["2 together: /a/b/tsc -w, node /c/d.js", "2 together: tsc -w, node d.js"],
  ])
    assert.equal(alone(command!), said);
});

test("a row never changes an argument, and keeps what it isn't certain of", () => {
  for (const command of [
    "node -r dotenv/config /srv/app.js",
    "bash -c OUT=/tmp/build make",
    "python3 -u ./tools/serve.py",
    "node --require /srv/hook.js /srv/app.js",
    "deno run /srv/app.ts",
    "tail -f /var/log/syslog",
    "echo node /srv/app.js",
    "git -C /srv/repo log",
    // A comma in an argument: the parts can't be told.
    "2 together: echo a, /tmp/x, sleep 9",
    // Cut at 200 bytes: nor then.
    `2 together: echo ${"a".repeat(170)}, /tmp/b/c`,
  ])
    assert.equal(alone(command), command);
});

test("two rows that would read the same show what differs", () => {
  const all = [
    "node /home/u/repo1/node_modules/.bin/vite",
    "node /home/u/repo2/node_modules/.bin/vite",
    "sleep 9",
  ];
  assert.deepEqual(
    all.map((c) => reads(c, all)),
    ["node …/repo1/…/vite", "node …/repo2/…/vite", "sleep 9"],
  );
  const bin = ["/usr/bin/sleep 9", "/bin/sleep 9"];
  assert.deepEqual(
    bin.map((c) => reads(c, bin)),
    ["…/bin/sleep 9", "/bin/sleep 9"],
  );
});

test("the middle of a folder is left out too, for the program's name to fit", () => {
  const said = (all: string[]) => all.map((c) => reads(c, all));
  assert.deepEqual(
    said([
      "node /home/u/shop/packages/storefront/node_modules/.bin/next dev",
      "node /home/u/blog/packages/storefront/node_modules/.bin/next dev",
    ]),
    ["node …/shop/…/next dev", "node …/blog/…/next dev"],
  );
  assert.deepEqual(said(["/srv/app/bin/next", "/opt/app/bin/next"]), [
    "/srv/…/next",
    "/opt/…/next",
  ]);
  // The name that tells stands at another depth in another row: without what is between, the
  // two would read the same.
  assert.deepEqual(
    said([
      "/x/shop/a/b/next",
      "/y/shop/bin/next",
      "/x/blog/a/b/next",
      "/y/blog/bin/next",
    ]),
    [
      "…/shop/a/b/next",
      "…/shop/bin/next",
      "…/blog/a/b/next",
      "…/blog/bin/next",
    ],
  );
});

test("what has ended stays ended while the hub can't tell", () => {
  const ends = new LeftEnds();
  ends.toggle(agent("stopped", [command(1), command(2)]));
  assert.equal(ends.state(agent("stopped", [command(2)]), command(1)), "ended");
  assert.equal(ends.state(agent("stopped"), command(1)), "ended");
  assert.equal(ends.state(agent("stopped"), command(2)), "");
});
