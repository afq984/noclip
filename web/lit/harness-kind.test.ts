import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";

const harnessName = /\b(claude|codex|agy|antigravity)\b/i;
const allowedReferences: Record<string, string[]> = {
  // The folders where these keep conversations beside their login, by the names the hub gives.
  "bind-mounts.ts": [
    "const talks = keys.some((k) => /(^|\\/)\\.(claude|gemini)$/.test(k));",
  ],
  "chat-controls.ts": [
    "<code>noclip integrations install</code> on ${machine}. Codex",
    "? html`Not available for Codex in daemon mode: start it with",
    "<code>codex --no-daemon</code>.`",
    '? "Not available for Antigravity agents yet."',
  ],
  "markdown.ts": [
    "//    appear constantly in agent output, and Claude writes emphasis with asterisks anyway.",
    "* agree on what an address is. A host with no dot (`http://devbox:8788`) counts. Claude Code prints",
  ],
};

test("the harness guard catches names in prose and regular expressions", () => {
  assert.match('"Tell Claude what to do instead"', harnessName);
  assert.match("/codex/.test(a.kind)", harnessName);
});

test("the Lit client uses capabilities for known harnesses", () => {
  const sources = readdirSync(new URL(".", import.meta.url), {
    recursive: true,
    withFileTypes: true,
  });
  for (const source of sources) {
    if (
      !source.isFile() ||
      !source.name.endsWith(".ts") ||
      source.name.endsWith(".test.ts")
    )
      continue;
    const path = join(source.parentPath, source.name);
    const lines = readFileSync(path, "utf8").split("\n");
    for (const [index, line] of lines.entries()) {
      if (allowedReferences[source.name]?.includes(line.trim())) continue;
      assert.doesNotMatch(
        line,
        harnessName,
        `${source.name}:${index + 1} should use a hub-supplied capability or label`,
      );
    }
  }
});
