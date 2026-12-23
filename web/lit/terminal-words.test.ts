import assert from "node:assert/strict";
import { test } from "node:test";
import type { Agent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { TerminalWords, withWords } from "./terminal-words.ts";

const size = (s: string) => new TextEncoder().encode(s).length;
const words = [
  { by: "user", text: "first question" },
  { by: "agent", text: "first answer" },
  { by: "user", text: "second question" },
] as const;

test("the words go after what's in the field, in the order they were said", () => {
  assert.equal(
    withWords("draft \n", { words: [...words] }),
    "draft\n\nSaid in a terminal meanwhile:\n\nMe: first question\n\nAnswer: first answer\n\nMe: second question",
  );
});

test("what the hub left out is marked", () => {
  assert.ok(
    withWords("", { words: [...words], cut: true }).endsWith("question…"),
  );
});

test("too long for a message: the user's words first, the end left out", () => {
  const long = [
    { by: "user" as const, text: "ask" },
    { by: "agent" as const, text: "é".repeat(20000) },
    { by: "user" as const, text: "and this" },
  ];
  const text = withWords("x".repeat(100), { words: long });
  assert.ok(size(text) <= 16384, String(size(text)));
  assert.ok(size(text) > 16300);
  assert.match(text, /Me: ask\n\nMe: and this\n\nAnswer: é+…$/);
});

/** The store as TerminalWords sees it, noting what is dismissed. */
function store(said: () => string) {
  const dismissed: string[] = [];
  const drafts: Record<string, string> = {};
  const words = new TerminalWords();
  const agent = () => ({
    box: { box: "host", agent: "a1" },
    elsewhere: { state: "both", said: said() },
  });
  let n = 0;
  const model = {
    online: true,
    draftKey: "c",
    drafts,
    putDraft: (key: string, text: string) => (drafts[key] = text),
    storage: { set: async () => true },
    id: () => `r${n++}`,
    get agents() {
      return [agent()];
    },
    chat: {
      request: async (q: { t: string; said: string }) => {
        if (q.t === "elsewhere.dismiss") {
          dismissed.push(q.said);
          return { t: "ok" };
        }
        return {
          t: "elsewhere.words",
          said: q.said,
          words: [{ by: "user", text: q.said }],
        };
      },
    },
  } as unknown as HubStore;
  return {
    words,
    model,
    dismissed,
    put: () => words.put(model, agent() as unknown as Agent),
  };
}
const at = { box: "host", agent: "a1" };

test("what carries the words is bound to them as it's sent", async () => {
  let said = "s1";
  const s = store(() => said);
  await s.put();
  s.words.carry(s.model, "m1", at, s.model.drafts.c!);
  s.words.carry(s.model, "m2", at, "something else");
  said = "s2";
  await s.put();
  // Sent again, it stands for what it did before.
  s.words.carry(s.model, "m3", at, s.model.drafts.c!, "m1");
  for (const rid of ["m1", "m2", "m3"]) s.words.taken(s.model, rid);
  assert.deepEqual(s.dismissed, []);
  s.words.carry(s.model, "m4", at, s.model.drafts.c!);
  s.words.taken(s.model, "m4");
  assert.deepEqual(s.dismissed, ["s2"]);
});

test("taken back into an empty field, a message's words are its own again", async () => {
  let said = "s1";
  const s = store(() => said);
  await s.put();
  s.words.carry(s.model, "m1", at, s.model.drafts.c!);
  said = "s2";
  await s.put();
  s.words.back(s.model, "m1");
  s.words.carry(s.model, "m2", at, s.model.drafts.c!);
  s.words.taken(s.model, "m2");
  assert.deepEqual(s.dismissed, []);
});
