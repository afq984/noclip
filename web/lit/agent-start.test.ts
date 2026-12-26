import test from "node:test";
import assert from "node:assert/strict";
import { firstWords, notThere, takesAgents } from "./agent-start.ts";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

test("a start's name is the message's first words, cleaned as the hub asks", () => {
  // The hub does it too, after a /clear, and has the same cases: internal/agentwire/name_test.go.
  const cases: [string, string][] = [
    ["Fix the login redirect", "Fix the login redirect"],
    ["\r\n\n  Fix it\nand the rest", "Fix it"],
    ["\u200b\n\ufeffPasted\ttext\r\nmore", "Pasted text"],
    ["a\u202eb c\u200bd\u0007e", "ab cde"],
    // An emoji keeps its joiners and selectors; one with nothing before it goes.
    ["❤\ufe0f\u200d🔥 👩\u200d💻 review", "❤\ufe0f\u200d🔥 👩\u200d💻 review"],
    ["\u200d\ufe0fgo", "go"],
    ["/home/me/src/web/index.ts", "/home/me/src/web/index.ts"],
    [
      "Fix the build before the release goes out tonight",
      "Fix the build before the release goes out tonight",
    ],
    // All the hub takes is kept: cut between words, or inside one that alone is too long.
    [
      "Fix the build before the release goes out tonight, then write the notes",
      "Fix the build before the release goes out tonight, then write…",
    ],
    [
      "/home/me/d/noclip/web/lit/components/agents/rows/very/long/agent-start.ts",
      "/home/me/d/noclip/web/lit/components/agents/rows/very/long/ag…",
    ],
    // Sixteen emoji are 64 B, too many with the "…"; none is cut in two.
    ["🔥".repeat(30), `${"🔥".repeat(15)}…`],
    ["👩\u200d💻".repeat(20), `${"👩\u200d💻".repeat(5)}…`],
    ["👍🏽".repeat(20), `${"👍🏽".repeat(7)}…`],
    ["e\u0301".repeat(40), `${"e\u0301".repeat(20)}…`],
    // Go writes "<" as six bytes.
    ["<".repeat(40), `${"<".repeat(10)}…`],
    // Nothing to see: no name at all.
    [" \u200b\u3164 \u2800 ", ""],
    ["\u0301", ""],
  ];
  for (const [text, name] of cases)
    assert.equal(firstWords(text), name, JSON.stringify(text));
});

test("a stopped host takes a start, since the hub starts it; a box doesn't", () => {
  const model = { boxSupport: { harnesses: [] } } as unknown as HubStore;
  const takes = (box: Partial<Box>) =>
    takesAgents(model, { phase: "stopped", ...box } as Box);
  const host = { kind: "host" } as const;
  assert.ok(takes(host));
  assert.ok(takes({ ...host, reason: "exited" }));
  assert.ok(takes({ ...host, reason: "start_failed" }));
  assert.ok(!takes({ ...host, reason: "closed" }));
  assert.ok(!takes({ ...host, reason: "unit_active" }));
  assert.ok(!takes({ ...host, phase: "running", router: "recovering" }));
  assert.ok(!takes({ ...host, phase: "stopping" }));
  assert.ok(!takes({ reason: "exited" }));
  // Closed, a box keeps the phase it was saved with.
  assert.ok(!takes({ ...host, phase: "running", reason: "closed" }));
  assert.ok(!takes({ phase: "running", reason: "closed" }));
  assert.ok(takes({ phase: "running" }));
});

test("why a start can't be made, and only what would work instead", () => {
  const claude = {
    kind: "claude",
    name: "Claude Code",
    agents: true,
    places: ["host", "box"],
  };
  const codex = {
    kind: "codex",
    name: "Codex",
    agents: false,
    places: ["host"],
  };
  const at = (box: string, ...harnesses: string[]) =>
    ({
      box,
      label: box === "host" ? "Host" : box,
      harnesses,
      ...(box === "host" ? { kind: "host" } : {}),
      phase: "running",
    }) as Box;
  const host = at("host", "claude", "codex");
  const web = at("web", "claude", "codex");
  const say = (
    boxes: Box[],
    box: Box | undefined,
    harness = "codex",
    harnesses: object[] = [claude, codex],
    off?: string,
  ) =>
    notThere(
      {
        ready: true,
        online: true,
        boxes,
        boxSupport: { harnesses, ...(off ? { off } : {}) },
      } as unknown as HubStore,
      box,
      harness,
    );
  const both = [host, web];
  const gone = { kind: "codex", name: "Codex", agents: false };

  assert.equal(say(both, host), "");
  assert.equal(say(both, web, "claude"), "");
  assert.equal(say(both, undefined), "");
  assert.equal(
    say(both, web),
    "noclip can't run Codex in boxes yet. Pick Host or Claude Code.",
  );
  // Nothing is named that wouldn't work.
  assert.equal(
    say([at("host", "claude"), web], web),
    "noclip can't run Codex in boxes yet. Pick Claude Code.",
  );
  // Where nothing at all can be started, that comes before which harness was picked.
  const onlyCodex = [at("host", "codex"), at("web", "codex")];
  assert.equal(
    say(onlyCodex, onlyCodex[1]),
    "No agent can be started here. Pick another place.",
  );
  assert.equal(
    say([at("host", "claude"), web], at("host", "claude")),
    "Host doesn't have Codex. Pick Claude Code.",
  );
  // Once boxes can start Codex too.
  const boxed = [claude, { ...codex, places: ["host", "box"] }];
  const work = at("work", "claude");
  assert.equal(
    say([host, work], work, "codex", boxed),
    "Box work doesn't have Codex. Pick another place or Claude Code.",
  );
  assert.equal(
    say([at("host", "claude"), work], work, "codex", boxed),
    "Box work doesn't have Codex. Pick Claude Code.",
  );
  const bare = at("work");
  assert.equal(
    say([host, bare], bare),
    "No agent can be started here. Pick another place.",
  );
  // The harness offered nowhere comes before what's wrong with the place.
  assert.equal(
    say([host, bare], web, "codex", [claude, gone]),
    "noclip can't run Codex now. Pick Claude Code.",
  );
  assert.equal(
    say([host, bare], bare, "codex", [claude, gone]),
    "noclip can't run Codex now.",
  );
  // Nothing anywhere comes first, picked place or not.
  const none = [{ kind: "claude", name: "Claude Code", agents: false }, gone];
  for (const box of [undefined, web])
    assert.equal(say(both, box, "codex", none), "No agent can be started now.");
  // With boxes off only the host counts.
  assert.equal(
    say([web], undefined, "claude", [claude, codex], "No user units."),
    "No agent can be started now. Boxes are off: No user units.",
  );
  assert.equal(
    say(
      [at("host", "claude"), web],
      at("host", "claude"),
      "codex",
      [claude, codex],
      "No user units.",
    ),
    "Host doesn't have Codex. Pick Claude Code.",
  );
});
