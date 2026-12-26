import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import type { FilePosition } from "../shared/chat.ts";
import { parseFileTarget, scanFileMarkdown } from "./file-links.ts";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { fileDelay } from "./host-file.ts";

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
  const model = { boxes: [box], boxSupport: support } as unknown as HubStore;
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
  box.phase = "running";
  box.router = "recovering";
  assert.equal(delay()?.frame, "Box work isn't ready yet");
  delete box.router;
  assert.equal(delay(), undefined);
  support.off = "setup failed";
  assert.equal(delay()?.words, "Boxes are off: setup failed");
});
