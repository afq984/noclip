import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { setImmediate } from "node:timers/promises";
import type { FilePosition } from "../shared/files.ts";
import { parseFileTarget, scanFileMarkdown } from "./file-links.ts";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { BoxAsks } from "./box-asks.ts";
import { fileDelay, PictureRetries } from "./host-file.ts";

test("a box picture retries a busy request three times", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const retries = new PictureRetries();
  for (const url of ["/v1/file?v=first", "/v1/file?v=second"]) {
    for (let i = 0; i < 3; i++) {
      let ready = false;
      const retry = retries.retry("box:work", url).then((again) => {
        ready = again;
      });
      t.mock.timers.tick(1_999);
      await setImmediate();
      assert.equal(ready, false);
      t.mock.timers.tick(1);
      await retry;
      assert.equal(ready, true);
    }
    assert.equal(await retries.retry("box:work", url), false);
  }
  assert.equal(await retries.retry("box:host", "/host"), true);
  assert.equal(await retries.retry("box:host", "/host"), false);
});

test("shared file link grammar", () => {
  const cases = JSON.parse(
    readFileSync(
      new URL("./testdata/file-links.json", import.meta.url),
      "utf8",
    ),
  ) as {
    body: string;
    links: {
      label: string;
      target: string;
      path?: string;
      position?: FilePosition;
      error?: string;
    }[];
  }[];
  for (const { body, links } of cases) {
    const results = scanFileMarkdown(body).links;
    assert.deepEqual(
      results.map(({ label, target }) => ({ label, target })),
      links.map(({ label, target }) => ({ label, target })),
      body,
    );
    results.forEach(({ target }, i) => {
      const expected = links[i]!;
      assert.deepEqual(
        parseFileTarget(target),
        expected.error
          ? undefined
          : { path: expected.path, position: expected.position ?? {} },
        target,
      );
    });
  }
});

test("hostile Markdown lines stay bounded", () => {
  const start = performance.now();
  const hostile = "[![](".repeat(100_000) + "[ignored](file:/ignored)";
  const bounded = "[![](".repeat(390);
  const result = scanFileMarkdown(
    hostile + "\n" + bounded + "\n[shown](a.txt)",
  );
  assert.deepEqual(
    result.links.map(({ target }) => target),
    ["a.txt"],
  );
  assert.ok(performance.now() - start < 1000);
});

test("only a definition that a link uses is taken out", () => {
  const source =
    "[docs][d] `[c]`\n[d]: a.md\n[d]: b.md\n[c]: c.md\n[FAIL]: TestFoo";
  assert.deepEqual(
    scanFileMarkdown(source).definitions.map(({ start, end }) =>
      source.slice(start, end),
    ),
    ["[d]: a.md"],
  );
});

test("the file waits for its box, offering Start only where New agent would", () => {
  const box: Box = {
    box: "work",
    label: "work",
    phase: "stopped",
    harnesses: [],
  };
  const support = { off: "" };
  const model = {
    boxes: [box],
    boxSupport: support,
    boxAsks: new BoxAsks(),
  } as unknown as HubStore;
  const delay = () => fileDelay(model, "box:work");
  assert.equal(fileDelay(model, "box:host"), undefined);
  assert.equal(fileDelay(model, "local"), undefined);
  assert.equal(delay()?.words, "Box work is stopped.");
  for (const [why, words] of [
    ["pending_install", "isn't installed yet."],
    ["exited", "stopped by itself."],
    ["start_failed", "didn't start."],
  ] as const) {
    box.reason = why;
    assert.equal(delay()?.words, "Box work " + words);
    assert.equal(delay()?.start, box);
  }
  delete box.reason;
  box.phase = "stopping";
  assert.equal(delay()?.heading, "Box work.");
  assert.equal(delay()?.start, undefined);
  box.phase = "starting";
  assert.equal(
    delay()?.words,
    "Box work isn't ready yet. The file opens when it is.",
  );
  box.reason = "start_unconfirmed";
  assert.equal(delay()?.heading, "Box work.");
  assert.equal(delay()?.words, "Not confirmed");
  assert.equal(delay()?.start, undefined);
  delete box.reason;
  box.phase = "running";
  box.router = "recovering";
  assert.equal(delay()?.frame, "Box work isn't ready yet");
  assert.equal(
    delay()?.words,
    "Box work isn't ready yet. The file opens when it is.",
  );
  for (const reason of ["stalled", "recovery_failed"] as const) {
    box.reason = reason;
    assert.equal(delay()?.heading, "Box work.");
    assert.equal(delay()?.words, "Needs a restart");
    assert.equal(delay()?.frame, "Box work. Needs a restart");
    assert.equal(delay()?.start, undefined);
  }
  delete box.reason;
  delete box.router;
  assert.equal(delay(), undefined);
  support.off = "setup failed";
  assert.equal(delay()?.words, "Boxes are off: setup failed");
});

test("the file view keeps a refused start's reason with its box", async () => {
  const box: Box = {
    box: "work",
    label: "work",
    phase: "stopped",
    harnesses: [],
  };
  const model = {
    online: true,
    boxes: [box],
    boxAsks: new BoxAsks(),
    id: () => "1",
    askRequest: async () => ({
      t: "err",
      code: "box_failed",
      msg: "the hub is shutting down",
      detail: { reason: "setup" },
    }),
  } as unknown as HubStore;
  const delay = () => fileDelay(model, "box:work");
  assert.equal(delay()?.failure, "");
  await model.boxAsks.send(model, box, "start");
  assert.equal(delay()?.failure, "Couldn't start: the hub is shutting down");
  assert.equal(delay()?.start, box);
  model.boxes[0] = { ...box };
  assert.equal(delay()?.failure, "");
});

test("the running box can be tried again after an offline reply", () => {
  const box: Box = {
    box: "work",
    label: "work",
    phase: "running",
    harnesses: [],
  };
  const support = { off: "" };
  const model = { boxes: [box], boxSupport: support } as unknown as HubStore;
  const offline = { error: "box_offline" } as const;
  const delay = () => fileDelay(model, "box:work", offline);
  assert.equal(delay()?.words, "Box work isn't ready yet.");
  assert.equal(delay()?.retry, true);
  assert.equal(fileDelay(model, "box:work"), undefined);
  const off = fileDelay(model, "box:work", { ...offline, reason: "setup" });
  assert.equal(off?.words, "Boxes are off: setup");
  assert.equal(off?.retry, true);
  support.off = "setup";
  assert.equal(delay()?.retry, undefined);
  support.off = "";
  box.reason = "stalled";
  assert.equal(delay()?.retry, undefined);
  assert.equal(delay()?.words, "Needs a restart");
});
