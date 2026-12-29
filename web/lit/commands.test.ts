import assert from "node:assert/strict";
import { test } from "node:test";
import type { AgentCommand } from "../shared/protocol.ts";
import {
  cannotRun,
  commandHint,
  commandOf,
  commandRefused,
  goesAlone,
  isCommand,
  menuRows,
  reported,
  slashWord,
  usable,
} from "./commands.ts";

const list: AgentCommand[] = [
  { name: "ship", hint: "[where]", own: true },
  { name: "compact" },
  { name: "clear", hint: "[name]", aliases: ["reset", "new"] },
  { name: "color" },
  { name: "context" },
  { name: "tidy", own: true },
];
const names = (draft: string, from = list) =>
  menuRows(from, draft).map(
    (r) => r.command.name + (r.also ? `<${r.also}` : ""),
  );

test("the menu has the user's own first, and leaves out what does nothing here", () => {
  assert.deepEqual(names("/"), ["ship", "tidy", "compact", "clear", "context"]);
  // One of the user's own is shown, whatever it's called.
  assert.deepEqual(names("/", [{ name: "color", own: true }]), ["color"]);
});

test("names that begin with what's typed come before those that contain it", () => {
  assert.deepEqual(names("/co"), ["compact", "context"]);
  assert.deepEqual(names("/t"), ["tidy", "compact", "clear<reset", "context"]);
  assert.deepEqual(names("/new"), ["clear<new"]);
  assert.deepEqual(names("/SHI"), ["ship"]);
});

test("the menu is closed without a match, after a space and in other text", () => {
  for (const draft of ["/zzz", "/ship ", "/ship\n", "a /ship", " /ship", ""])
    assert.deepEqual(names(draft), [], draft);
});

test("only the harness's own commands go without the draft's files and comments", () => {
  for (const text of ["/compact", "/reset now", "/new"])
    assert.equal(goesAlone(text, list), true, text);
  for (const text of ["/ship it", "/unknown", "compact", "/compacted"])
    assert.equal(goesAlone(text, list), false, text);
  // Each is a command, so none answers a question.
  assert.equal(isCommand("/ship it", list), true);
  assert.equal(isCommand("/unknown", list), false);
  // Names alone, as the hub reports a harness's while an agent has listed none. With none
  // reported, nothing is a command.
  assert.equal(
    goesAlone("/effort high", reported({ commands: ["effort"] })),
    true,
  );
  assert.equal(
    goesAlone("/ship it", reported({ commands: ["effort"] })),
    false,
  );
  assert.equal(goesAlone("/effort high", reported({})), false);
  // The user's own "clear" stands in the place of the harness's.
  assert.equal(commandOf("/clear", [{ name: "clear", own: true }])?.own, true);
});

test("a word after a slash reads as a command, and a path doesn't", () => {
  for (const text of ["/compact", "/srv:greet me", "/pr-review\nthis"])
    assert.equal(slashWord(text), true, text);
  for (const text of ["/home/jo", "/", "/ now", "a /compact", "/tmp/x", "/2"])
    assert.equal(slashWord(text), false, text);
});

test("what may follow is said while only the name is there", () => {
  assert.equal(commandHint("/ship ", list), "[where]");
  for (const draft of ["/ship", "/ship it", "/compact ", "/zzz "])
    assert.equal(commandHint(draft, list), undefined, draft);
});

test("control characters are taken out, and a name no message could begin with isn't listed", () => {
  assert.deepEqual(
    usable([
      { name: "one\ntwo" },
      { name: "one\ttwo" },
      { name: " one" },
      { name: "one " },
      { name: "\u0007" },
      {
        name: "sh\u0007ip",
        hint: "[where]\n[when]",
        description: "Ship\u001b[1m it",
        aliases: ["s p", "s\u0000p", "s\tp"],
        own: true,
      },
    ]),
    [
      {
        name: "ship",
        hint: "[where] [when]",
        description: "Ship [1m it",
        aliases: ["s p", "sp"],
        own: true,
      },
    ],
  );
});

test("a name with a space is matched whole, and the longer of two that fit is meant", () => {
  const list = usable([
    { name: "srv:greet", own: true },
    { name: "srv:greet (MCP)", hint: "[who]", own: true },
    { name: "go", aliases: ["go on"] },
  ]);
  for (const text of [
    "/srv:greet (MCP)",
    "/srv:greet (MCP) me",
    "/srv:greet (MCP)\nme",
  ])
    assert.equal(commandOf(text, list)?.name, "srv:greet (MCP)", text);
  assert.equal(commandOf("/srv:greet me", list)?.name, "srv:greet");
  assert.equal(commandOf("/srv:greet (MCP)x", list)?.name, "srv:greet");
  assert.equal(commandOf("/srv:greetings", list), undefined);
  assert.equal(commandOf("/go on then", list)?.name, "go");
  assert.equal(commandHint("/srv:greet (MCP) ", list), "[who]");
  assert.equal(commandHint("/srv:greet (MCP) me ", list), undefined);
  assert.equal(menuRows(list, "/srv").length, 2);
});

test("of two with one name, the first is listed", () => {
  assert.deepEqual(
    usable([{ name: "one", own: true }, { name: "two" }, { name: "one" }]),
    [{ name: "one", own: true }, { name: "two" }],
  );
});

test("a command that can't run is said, and held back where it can only be meant as one", () => {
  const has: AgentCommand[] = [
    { name: "compact", bare: true, alone: true },
    { name: "review", alone: true },
    { name: "tidy", files: true },
    { name: "sweep", files: true, gone: true },
  ];
  const said = (text: string, list = has) => {
    const why = cannotRun(text, list, ["clear", "diff", "tidy"], "Codex");
    return why && `${why.off ? "off" : "goes"}: ${why.hint}`;
  };
  assert.equal(said("/diff"), "off: Codex's /diff doesn't work in noclip.");
  assert.equal(said("/diff \n"), "off: Codex's /diff doesn't work in noclip.");
  assert.equal(
    said("/diff of main is long"),
    "goes: This goes as a message: Codex's /diff doesn't work in noclip.",
  );
  assert.equal(
    said("/clear"),
    "off: Codex's /clear doesn't work in noclip yet. Start a new agent instead.",
  );
  assert.equal(
    cannotRun("/clear", has, ["clear"], "Codex", true)?.hint,
    "Codex's /clear doesn't work in noclip.",
  );
  assert.equal(
    said("/compact keep the notes"),
    "off: Codex's /compact takes no words. Remove them to compact.",
  );
  assert.equal(
    said("/sweep the floor"),
    "off: Codex no longer has the skill /sweep.",
  );
  // What the agent takes goes before what only a terminal has, and any other word is the user's.
  for (const text of ["/compact", "/compact ", "/review it", "/tidy", "/other"])
    assert.equal(said(text), undefined, text);
  for (const text of ["/diff/x", "/", "diff", " /diff", "/differs"])
    assert.equal(said(text), undefined, text);
  assert.equal(cannotRun("/diff", has, undefined, "Codex"), undefined);

  assert.equal(
    commandRefused("skill_gone", "/sweep up", "Codex"),
    "Not sent: Codex no longer has the skill /sweep.",
  );
  assert.equal(
    commandRefused("takes_no_words", "/compact\nnow", "Codex"),
    "Not sent: Codex's /compact takes no words.",
  );
  assert.equal(commandRefused("agent_gone", "/sweep", "Codex"), undefined);
});

test("a skill of the harness's takes files, and one that has gone isn't in the menu", () => {
  const has = usable([
    { name: "imagegen", files: true },
    { name: "compact", bare: true, alone: true },
    { name: "sweep", files: true, gone: true },
  ]);
  assert.equal(goesAlone("/imagegen a cat", has), false);
  assert.equal(goesAlone("/compact", has), true);
  assert.deepEqual(names("/", has), ["imagegen", "compact"]);
  assert.deepEqual(names("/sw", has), []);
  assert.equal(commandOf("/sweep", has)?.gone, true);
  assert.equal(commandOf("/compact", has)?.alone, true);
});

test("before an agent has listed its commands, the hub's report has their rules", () => {
  const has = reported({
    commands: ["compact", "review"],
    bare: ["compact"],
    alone: ["compact", "review"],
  });
  assert.deepEqual(has, [
    { name: "compact", bare: true, alone: true },
    { name: "review", alone: true },
  ]);
  assert.equal(cannotRun("/compact now", has, ["diff"], "Codex")?.off, true);
  assert.equal(cannotRun("/review now", has, ["diff"], "Codex"), undefined);
  assert.deepEqual(reported({ commands: ["compact"] }), [{ name: "compact" }]);
  assert.deepEqual(reported(undefined), []);
});
