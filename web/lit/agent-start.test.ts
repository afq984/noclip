import test from "node:test";
import assert from "node:assert/strict";
import {
  firstPlace,
  firstWords,
  notThere,
  recentPlaces,
  homeRelative,
  shownFolder,
  takesAgents,
  deadPlace,
  mountedFrom,
  notMounted,
} from "./agent-start.ts";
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
  const given = { ...work, addedHarnesses: ["codex"] };
  assert.equal(
    say([host, given], given, "codex", boxed),
    "Box work has Codex from its next start.",
  );
  // A stopped one is offered that start.
  const stopped = { ...given, phase: "stopped" as const };
  assert.equal(say([host, stopped], stopped, "codex", boxed), "");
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

const placed = (boxes: Partial<Box>[], agents: object[] = [], more = {}) =>
  ({
    ready: true,
    boxSupport: {
      harnesses: [
        { kind: "claude", name: "Claude Code", places: ["host", "box"] },
      ],
    },
    boxes: boxes.map((b) => ({
      phase: "running",
      harnesses: ["claude"],
      ...b,
    })),
    agents,
    ...more,
  }) as unknown as HubStore;
const hosted: Partial<Box> = { box: "host", kind: "host" };
const ran = (term: string, box: string, cwd: string, more = {}) => ({
  term,
  cwd,
  box: { box },
  ...more,
});

test("a box where the user has started nothing offers ~/work, and the host its home", () => {
  const offered = (...given: Parameters<typeof placed>) =>
    recentPlaces(placed(...given)).map((p) => `${p.box}:${p.folder}`);
  const boxes = [hosted, { box: "api" }, { box: "web" }];
  assert.deepEqual(offered(boxes), ["host:", "api:work", "web:work"]);
  // What another agent started is nobody's choice of folder.
  assert.deepEqual(
    offered(boxes, [
      ran("1", "api", "~/src"),
      ran("2", "web", "~/a", { startedBy: "a-1" }),
    ]),
    ["api:src", "host:", "web:work"],
  );
  // An agent that ran in the home keeps it.
  assert.deepEqual(offered([{ box: "api" }], [ran("1", "api", "~")]), ["api:"]);
  // Five newer places leave out the box's own folders: it still offers its last.
  assert.deepEqual(
    offered(boxes, [
      ran("1", "api", "~/old"),
      ran("2", "api", "~/last"),
      ...[3, 4, 5, 6, 7].map((n) => ran(`${n}`, "host", `~/h${n}`)),
    ]),
    [
      "host:h7",
      "host:h6",
      "host:h5",
      "host:h4",
      "host:h3",
      "api:last",
      "web:work",
    ],
  );
});

test("a box's mounted folders precede an unused work folder, three at most", () => {
  const mount = (name: string, more = {}) => ({
    path: `~/${name}`,
    at: `/host/home/me/${name}`,
    ...more,
  });
  const api = {
    box: "api",
    bindMounts: [
      mount("a"),
      mount("later", { state: "next" }),
      mount("out", { state: "out", why: "gone" }),
      mount("b"),
      mount("c"),
      mount("d"),
    ],
  };
  const offered = (agents: object[] = []) =>
    recentPlaces(placed([hosted, api, { box: "web" }], agents)).map(
      (p) => `${p.box}:${p.folder}`,
    );
  assert.deepEqual(offered(), [
    "host:",
    "api:/host/home/me/a",
    "api:/host/home/me/b",
    "api:/host/home/me/c",
    "api:work",
    "web:work",
  ]);
  assert.deepEqual(offered([ran("1", "api", "~/work")]), [
    "api:work",
    "api:/host/home/me/a",
    "api:/host/home/me/b",
    "api:/host/home/me/c",
    "host:",
    "web:work",
  ]);
  // One that's there already for having been used isn't listed twice.
  assert.deepEqual(offered([ran("1", "api", "/host/home/me/b")]), [
    "api:/host/home/me/b",
    "api:/host/home/me/a",
    "api:/host/home/me/c",
    "host:",
    "web:work",
  ]);
  const box = api as unknown as Box;
  assert.equal(mountedFrom(box, "/host/home/me/a"), "~/a");
  assert.equal(mountedFrom(box, "/host/home/me/a/src"), "~/a/src");
  assert.equal(mountedFrom(box, "/host/home/me/ab"), undefined);
  assert.equal(mountedFrom(box, "work"), undefined);
});

test("of a mount that's left out or still to come, nothing is said to be mounted", () => {
  const box = (state?: string, at = true) =>
    ({
      box: "api",
      bindMounts: [
        {
          path: "~/a",
          ...(at ? { at: "/host/home/me/a" } : {}),
          ...(state ? { state } : {}),
        },
      ],
    }) as unknown as Box;
  const folder = "/host/home/me/a/src";
  for (const [state, from, without] of [
    [undefined, "~/a/src", false],
    ["removed", "~/a/src", false],
    // Also said of one whose access alone waits for a restart, and that one is mounted.
    ["next", undefined, false],
    ["unknown", undefined, false],
    ["out", undefined, true],
  ] as const) {
    assert.equal(mountedFrom(box(state), folder), from, String(state));
    assert.equal(notMounted(box(state), folder), without, String(state));
  }
  // With no row for it nothing is said: a hub that can't read what's mounted lists nothing,
  // or only what's configured, while the box still has the folder.
  const listed = (bindMounts: object[]) =>
    ({ box: "api", bindMounts }) as unknown as Box;
  assert.equal(notMounted(listed([]), folder), false);
  assert.equal(
    notMounted(
      listed([{ path: "~/b", at: "/host/home/me/b", state: "unknown" }]),
      folder,
    ),
    false,
  );
  assert.equal(notMounted(box(), "work"), false);
  // A hub that doesn't say where its mounts are.
  assert.equal(notMounted(box(undefined, false), folder), false);
  assert.equal(notMounted({ box: "api" } as Box, folder), false);
});

test("a folder that no agent became ready in isn't offered", () => {
  const failed = { driver: { state: "failed" } };
  const resumable = { driver: { state: "failed", resume: true } };
  const offered = (agents: object[]) =>
    recentPlaces(placed([hosted], agents)).map((p) => p.folder);
  assert.deepEqual(offered([ran("1", "host", "~/typo", failed)]), [""]);
  // One that was ready once failed later: the folder works.
  assert.deepEqual(offered([ran("1", "host", "~/s", resumable)]), ["s"]);
  const agents = [
    ran("1", "host", "~/s"),
    ran("2", "host", "~/s", failed),
    ran("3", "host", "~/typo", failed),
  ];
  assert.deepEqual(offered(agents), ["s"]);
  const model = placed([hosted], agents);
  assert.equal(deadPlace(model, { box: "host", folder: "typo" }), true);
  assert.equal(deadPlace(model, { box: "host", folder: "s" }), false);
  // Nothing was tried there yet.
  assert.equal(deadPlace(model, { box: "host", folder: "new" }), false);
});

test('a folder named "~" isn\'t the home', () => {
  for (const [shown, sent] of [
    ["~", ""],
    ["~/d", "d"],
    ["~/~", "~/~"],
    ["~/~/inner", "~/~/inner"],
    ["~/~x", "~x"],
    ["/data/~", "/data/~"],
    ["~/name ", "name "],
  ] as const) {
    assert.equal(homeRelative(shown), sent, shown);
    assert.equal(shownFolder(sent), shown, sent);
  }
});

test("one-off places don't push out the everyday ones, and the last one is offered", () => {
  // IDs grow with time.
  const agents = (folders: string[]) =>
    folders.map((folder, n) => ran(`${100 + n}`, "host", folder));
  const offered = (folders: string[]) =>
    recentPlaces(placed([hosted], agents(folders))).map((p) => p.folder);
  const often = ["~/a", "~/a", "~/a", "~/b", "~/b", "~/s", "~/s"];
  // Most agents first, and of equals the newer.
  assert.deepEqual(offered([...often, "~/1", "~/2", "~/3", "~/4"]), [
    "a",
    "s",
    "b",
    "4",
    "3",
  ]);
  // The last one started isn't among the five by its count.
  const many = [
    "~/a",
    "~/a",
    "~/b",
    "~/b",
    "~/c",
    "~/c",
    "~/d",
    "~/d",
    "~/e",
    "~/e",
  ];
  assert.deepEqual(offered([...many, "~/once"]), ["e", "d", "c", "b", "once"]);
  // Only the last 30 are counted.
  assert.deepEqual(
    offered([
      ...Array<string>(9).fill("~/long-ago"),
      ...Array<string>(30).fill("~/now"),
    ]),
    ["now"],
  );
});

test("only a first agent's only box is ticked by itself", () => {
  const api = { box: "api" };
  assert.deepEqual(firstPlace(placed([hosted, api])), {
    box: "api",
    folder: "work",
  });
  const mounted = (...names: string[]) =>
    placed([
      hosted,
      {
        ...api,
        bindMounts: names.map((name) => ({
          path: "~/" + name,
          at: "/host/home/me/" + name,
        })),
      },
    ]);
  assert.deepEqual(firstPlace(mounted("a")), {
    box: "api",
    folder: "/host/home/me/a",
  });
  assert.equal(firstPlace(mounted("a", "b", "c")), undefined);
  for (const [why, model] of Object.entries({
    "only the host": placed([hosted]),
    "two boxes": placed([api, { box: "web" }]),
    "a stopped box": placed([{ ...api, phase: "stopped" }]),
    "an agent on the host": placed([hosted, api], [ran("1", "host", "~/s")]),
    "not read yet": placed([api], [], { ready: false }),
  }))
    assert.equal(firstPlace(model), undefined, why);
});
