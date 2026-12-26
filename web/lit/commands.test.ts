import assert from "node:assert/strict";
import { test } from "node:test";
import type { AgentCommand } from "../shared/protocol.ts";
import {
  commandHint,
  commandOf,
  goesAlone,
  isCommand,
  menuRows,
  named,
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
  assert.equal(goesAlone("/effort high", named(["effort"])), true);
  assert.equal(goesAlone("/ship it", named(["effort"])), false);
  assert.equal(goesAlone("/effort high", named(undefined)), false);
  // The user's own "clear" stands in the place of the harness's.
  assert.equal(commandOf("/clear", [{ name: "clear", own: true }])?.own, true);
});

test("a word after a slash reads as a command, and a path doesn't", () => {
  for (const text of ["/compact", "/srv:greet me", "/pr-review\nthis"])
    assert.equal(slashWord(text), true, text);
  for (const text of ["/home/wh", "/", "/ now", "a /compact", "/tmp/x", "/2"])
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
