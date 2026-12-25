// A made-up Claude Code session of any length, in the shape Claude Code writes: turns of a
// question, tool steps with output, and an answer, with a compaction now and then. Question and
// answer n begin "Q00001:" and "A00001:", so that a page can be checked for gaps and repeats.
// Never build this from anybody's real conversation.
// Usage: node conversation.mjs OUT.jsonl MIB SESSION_ID CWD, which says the number of the last one.
import fs from "node:fs";
import { randomUUID } from "node:crypto";

const [out, mib, sessionId, cwd] = process.argv.slice(2);
let seed = 1;
const random = (n) => (seed = (seed * 48271) % 2147483647) % n;
const words = "the import retries a row when the lease ends before the write and keeps its order".split(" ");
const prose = (n) => Array.from({ length: n }, () => words[random(words.length)]).join(" ");
const output = (bytes) => {
  let text = "";
  for (let line = 1; text.length < bytes; line++) text += `${String(line).padStart(6)}  ${prose(10)}\n`;
  return text.slice(0, bytes);
};

const file = fs.openSync(out, "w");
let written = 0, parent = null, clock = Date.parse("2026-01-05T09:00:00Z"), ids = 0;
const record = (fields) => {
  const uuid = randomUUID();
  const line = JSON.stringify({ parentUuid: parent, isSidechain: false, userType: "external", entrypoint: "cli", cwd, sessionId,
    version: "2.1.355", gitBranch: "", uuid, timestamp: new Date((clock += 1000)).toISOString(), ...fields }) + "\n";
  fs.writeSync(file, line);
  written += Buffer.byteLength(line);
  parent = uuid;
};
const user = (content, more = {}) => record({ type: "user", message: { role: "user", content }, ...more });
const assistant = (content, stop) => record({ type: "assistant", requestId: `req_${++ids}`, message: { id: `msg_${ids}`, type: "message", role: "assistant",
  model: "claude-sonnet-5-6", content: [content], stop_reason: stop, usage: { input_tokens: 2000, output_tokens: 100 } } });

const size = Number(mib) * 2 ** 20;
// One stretch of 2 MiB without a message, near the end, as a long run of steps makes.
let giant = false, compacted = 0, turn = 0;
while (written < size) {
  const n = String(++turn).padStart(5, "0");
  user(`Q${n}: ${prose(8 + random(30))}`);
  const long = !giant && size > 20 * 2 ** 20 && written > size - 5 * 2 ** 20;
  giant ||= long;
  for (let step = 0, steps = long ? 100 : 1 + random(6); step < steps; step++) {
    const id = `toolu_${++ids}`, bytes = long ? 20_000 : 500 + random(9000);
    assistant({ type: "tool_use", id, name: "Bash", input: { command: `tail -n 200 import-${step}.log`, description: "Read the log" } }, "tool_use");
    const text = output(bytes);
    user([{ type: "tool_result", tool_use_id: id, content: text }], { toolUseResult: { stdout: text, stderr: "", interrupted: false, isImage: false } });
  }
  assistant({ type: "text", text: `A${n}: ${prose(20 + random(120))}` }, "end_turn");
  if (written - compacted > 4 * 2 ** 20 && written < size) {
    compacted = written;
    const before = parent;
    parent = null;
    record({ type: "system", subtype: "compact_boundary", content: "Conversation compacted", level: "info", logicalParentUuid: before,
      compactMetadata: { trigger: "auto", preTokens: 150000 } });
    user("This session is being continued from a previous conversation. Summary: the import was being fixed.", { isCompactSummary: true, isVisibleInTranscriptOnly: true });
  }
}
fs.closeSync(file);
console.error(`${turn} turns, ${(written / 2 ** 20).toFixed(0)} MiB`);
console.log(turn);
