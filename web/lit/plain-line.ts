import type { Agent } from "../shared/protocol.ts";

/** A line of an agent's Markdown as words, for a list's row: the signs go, and of a link only its
 * text stays. What isn't clearly Markdown stays: snake_case, 2 * 3, ~/work/__init__.py. The hub
 * cuts a long line, so that a sign may have lost its partner: that one goes too. */
export function plainLine(text: string) {
  const code: string[] = [];
  return (
    text
      // What's between backticks is set aside: it is as it is.
      .replace(
        /(`+)\s?(.*?[^`])\s?\1(?!`)/g,
        (_, _ticks, inner: string) => `\uE000${code.push(inner) - 1}\uE000`,
      )
      .replaceAll("`", "")
      // A heading, a quote and a list item, also one within another.
      .replace(/^\s*(?:(?:#{1,6}|>|[-*+]|\d{1,2}[.)])\s+)+/, "")
      .replace(
        /!?\[((?:[^[\]]|\[[^\]]*\])*)\]\((?:[^()]|\([^()]*\))*(?:\)|$)/g,
        "$1",
      )
      // Not "src/**/*.go" or "2**8": two stars stand at a word's edge and not at a slash.
      .replace(
        /(?<![A-Za-z0-9*/])\*\*(?=[^\s/*])(.*?[^\s/*])\*\*(?![A-Za-z0-9*/])/g,
        "$1",
      )
      .replace(/(^|[\s(])\*\*(?=[\p{L}\p{N}"'“[\uE000])/gu, "$1")
      // Of underscores only a phrase: "__init__" is a name.
      .replace(
        /(?<![\p{L}\p{N}_/.])__(?=\S)([^_]*?\s[^_]*?[^\s_])__(?![\p{L}\p{N}_])/gu,
        "$1",
      )
      .replace(/\uE000(\d+)\uE000/g, (_, i: string) => code[Number(i)]!)
  );
}

/** An agent's `line2` as a row says it: of a reply its words. A step is a command or the like,
 * and stays as it is. */
export const line2Says = ({ line2 }: Agent) =>
  line2?.src === "reply" ? plainLine(line2.text) : line2?.text;

/** A plan in a row: the words of its first line, which is its heading. */
export const planSays = (plan: string) =>
  plainLine(plan.split("\n").find((line) => line.trim()) ?? "");
