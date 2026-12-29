import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

// Text of the conversation, quoted into the message field.

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

const transcript = (page: Page) => page.getByTestId("transcript");
const field = (page: Page) => page.getByTestId("composer-input");
const quote = (page: Page) =>
  page.getByRole("button", { name: "Quote", exact: true });
const hint = (page: Page) => page.locator("#composer-hint");

const say = (page: Page, ...events: object[]) =>
  page.evaluate(
    (events) =>
      window.__mockHub!.appendEvents(
        "box:host",
        "claude/a-2-idle",
        events as TranscriptEvent[],
      ),
    events,
  );
const answer = (text: string, id = "900:0") => ({ id, kind: "text", text });
async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
}
/** Selects from the first `from` under `part` to the end of the next `to`, without a mouse, as
 * a phone's handles and a keyboard do. */
const select = (part: Locator, from: string, to = from) =>
  part.evaluate(
    (el, [from, to]) => {
      // As a press on the page does, which the field loses the focus to: selected by script
      // under a focused field, the field's cursor would go to its start.
      (document.activeElement as HTMLElement | null)?.blur();
      const texts: Text[] = [];
      const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      while (walk.nextNode()) texts.push(walk.currentNode as Text);
      const first = texts.findIndex((t) => t.data.includes(from!));
      const last = texts.findIndex(
        (t, i) => i >= first && t.data.includes(to!),
      );
      const range = document.createRange();
      range.setStart(texts[first]!, texts[first]!.data.indexOf(from!));
      range.setEnd(texts[last]!, texts[last]!.data.indexOf(to!) + to!.length);
      getSelection()!.removeAllRanges();
      getSelection()!.addRange(range);
    },
    [from, to],
  );
const selected = (page: Page) =>
  page.evaluate(() => getSelection()!.toString());
/** The field's words with `|` where the cursor is. */
const written = (page: Page) =>
  field(page).evaluate((el) => {
    const { value, selectionStart, selectionEnd } = el as HTMLTextAreaElement;
    return selectionStart === selectionEnd
      ? `${value.slice(0, selectionStart)}|${value.slice(selectionStart)}`
      : value;
  });
/** Once what a press leaves has been looked at. */
const settled = (page: Page) =>
  page.evaluate(() => new Promise((next) => setTimeout(next, 150)));

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("a line of code with very many marks isn't offered: a quote would have signs for them", async ({
    page,
  }) => {
    await open(page);
    await say(
      page,
      answer(
        `Look:\n\n\`\`\`\nfew a\u202edcb\nmany a\u202edcb${"\u200f".repeat(600)}\n\`\`\``,
      ),
    );
    const lines = transcript(page).locator(".code-line");
    await expect(lines).toHaveCount(2);
    await select(lines.first(), "few");
    await expect(quote(page)).toBeVisible();
    await select(lines.last(), "many");
    await settled(page);
    await expect(quote(page)).toHaveCount(0);
  });

  test("a quote of selected words goes into the field, and one Undo takes it out", async ({
    page,
  }) => {
    // At work, with words in the field: there is a line about how Send will go.
    await open(page, idle.replace("a-2-idle", "a-6-working"));
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-6-working", [
          event as TranscriptEvent,
        ]),
      answer("Keys are kept for 24 hours."),
    );
    const line = transcript(page).getByText("Keys are kept");
    await expect(line).toBeVisible();
    await field(page).fill("About that:");
    await expect(hint(page)).toBeVisible();
    await expect(quote(page)).toHaveCount(0);
    const form = page.locator("form.composer");
    const before = (await form.boundingBox())!;
    const send = (await page.getByTestId("composer-send").boundingBox())!;
    await line.click({ clickCount: 3 });
    await expect(quote(page)).toBeVisible();
    expect((await quote(page).boundingBox())!.height).toBeCloseTo(32, 0);
    // It covers the line about sending, and nothing moves.
    await expect(hint(page)).toBeHidden();
    expect(await form.boundingBox()).toEqual(before);
    expect(await page.getByTestId("composer-send").boundingBox()).toEqual(send);
    await quote(page).click();
    const quoted = "About that:\n\n> Keys are kept for 24 hours.\n";
    expect(await written(page)).toBe(`${quoted}|`);
    await expect(field(page)).toBeFocused();
    expect(await selected(page)).toBe("");
    await expect(quote(page)).toHaveCount(0);
    await expect(hint(page)).toBeVisible();
    await page.keyboard.press("Control+z");
    await expect(field(page)).toHaveValue("About that:");
    await page.keyboard.press("Control+Shift+z");
    await expect(field(page)).toHaveValue(quoted);
  });

  test("the button comes when the mouse is let go, and goes with the selection", async ({
    page,
  }) => {
    await open(page);
    await say(page, answer("Keys are kept for 24 hours."));
    const line = transcript(page).getByText("Keys are kept");
    const at = (await line.boundingBox())!;
    await page.mouse.move(at.x + 2, at.y + at.height / 2);
    await page.mouse.down();
    await page.mouse.move(at.x + 120, at.y + at.height / 2, { steps: 5 });
    await settled(page);
    expect(await selected(page)).not.toBe("");
    await expect(quote(page)).toHaveCount(0);
    await page.mouse.up();
    await expect(quote(page)).toBeVisible();
    // A right click, for the system's menu, leaves it.
    await page.mouse.click(at.x + 20, at.y + at.height / 2, {
      button: "right",
    });
    await settled(page);
    await expect(quote(page)).toBeVisible();
    await page.mouse.click(at.x + 300, at.y + 200);
    await expect(quote(page)).toHaveCount(0);
    // Shift and the arrows select too.
    await select(line, "Keys");
    await expect(quote(page)).toBeVisible();
    await page.keyboard.press("Shift+ArrowRight");
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await expect(quote(page)).toHaveCount(0);
  });

  test("it goes where the cursor last stood, with words around it", async ({
    page,
  }) => {
    await open(page);
    await say(
      page,
      answer("Keys are kept for 24 hours."),
      answer("The customer sees the bank's own message.", "901:0"),
    );
    await field(page).fill("Make that 7 days.\nAnd more.");
    // The cursor at the end of the first line, and away from the field.
    await field(page).evaluate((el) =>
      (el as HTMLTextAreaElement).setSelectionRange(17, 17),
    );
    await transcript(page)
      .getByText("The customer sees")
      .click({ clickCount: 3 });
    await quote(page).click();
    expect(await written(page)).toBe(
      "Make that 7 days.\n\n> The customer sees the bank's own message.\n|\n\nAnd more.",
    );
    // A second one from within the first stays clear of it.
    await field(page).evaluate((el) =>
      (el as HTMLTextAreaElement).setSelectionRange(25, 25),
    );
    await transcript(page).getByText("Keys are kept").click({ clickCount: 3 });
    await quote(page).click();
    expect(await written(page)).toBe(
      "Make that 7 days.\n\n> The customer sees the bank's own message.\n\n> Keys are kept for 24 hours.\n|\n\nAnd more.",
    );
    // What's in the field is kept as typed text is.
    await page.reload();
    await expect(field(page)).toHaveValue(/^Make that 7 days\.\n\n> The/);
  });

  test("it quotes what Copy gives: several messages, and code without its caption", async ({
    page,
  }) => {
    await open(page);
    await say(
      page,
      { id: "900:0", kind: "user", text: "Show me the `loop`." },
      answer(
        "Here:\n\n```go\nfunc a() {\n\tfor {\n\n\n\t}\n}\n```\n\nDone.",
        "901:0",
      ),
    );
    await expect(transcript(page).getByText("Done.")).toBeVisible();
    await select(transcript(page), "Show me", "Done.");
    await quote(page).click();
    await expect(field(page)).toHaveValue(
      "> Show me the `loop`.\n> Here:\n>\n> func a() {\n> \tfor {\n>\n> \t}\n> }\n> Done.\n",
    );
  });

  test("what the user writes, a waiting plan and what a step shows can be quoted", async ({
    page,
  }) => {
    await open(
      page,
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-plan",
    );
    await expect(field(page)).toHaveAttribute(
      "placeholder",
      "Ask for changes…",
    );
    await select(
      page.getByTestId("ask-card"),
      "Read the colours",
      "style.css.",
    );
    await quote(page).click();
    expect(await written(page)).toBe("> Read the colours from style.css.\n|");
    await expect(field(page)).toBeFocused();
  });

  test("text that isn't the conversation's has no Quote", async ({ page }) => {
    await open(page);
    await say(page, answer("Keys are kept for 24 hours."));
    await expect(transcript(page).getByText("Keys are kept")).toBeVisible();
    await select(page.locator(".conv-header"), "a-2-idle");
    await settled(page);
    expect(await selected(page)).toBe("a-2-idle");
    await expect(quote(page)).toHaveCount(0);
    await select(page.locator(".conv-pane"), "a-2-idle", "Keys are");
    await settled(page);
    await expect(quote(page)).toHaveCount(0);
    await field(page).fill("my own words");
    await field(page).selectText();
    await settled(page);
    await expect(quote(page)).toHaveCount(0);
    // A selection that ends where the next part begins is still the conversation's.
    await transcript(page).getByText("Keys are kept").click({ clickCount: 3 });
    await expect(quote(page)).toBeVisible();
  });

  test("a subagent's page, with no field, has none", async ({ page }) => {
    await open(page);
    await page.goto(
      "/c/local/claude/a-6-working/a1?mock=1&scenario=box-host-mixed",
    );
    await expect(page.getByTestId("conversation")).toContainText("Read only.");
    await expect(field(page)).toHaveCount(0);
    await expect(page.locator("hub-quote")).toHaveCount(0);
  });

  test("a long quote leaves the field showing the cursor", async ({ page }) => {
    await open(page);
    const lines = Array.from({ length: 20 }, (_, i) => `line ${i + 1}`);
    await say(page, answer("```\n" + lines.join("\n") + "\n```"));
    const code = transcript(page).locator("pre");
    await expect(code).toBeVisible();
    await field(page).fill("before");
    await select(code, "line 1", "line 20");
    await quote(page).click();
    const gap = () =>
      field(page).evaluate(
        (el) => el.scrollHeight - el.scrollTop - el.clientHeight,
      );
    // Its last line, under the quote, is where the cursor is.
    expect(await gap()).toBeLessThan(2);
    // In the middle of words, the cursor's line is shown with the quote above it.
    const rest = "\n\n" + "more\n".repeat(12);
    await field(page).fill("before" + rest);
    await field(page).evaluate((el) =>
      (el as HTMLTextAreaElement).setSelectionRange(6, 6),
    );
    await select(code, "line 1", "line 20");
    await quote(page).click();
    const view = await field(page).evaluate((el) => {
      const line = parseFloat(getComputedStyle(el).lineHeight);
      // "before", a blank line and the quote's twenty stand above the cursor's.
      const top = 22 * line;
      return {
        from: el.scrollTop,
        cursor: top,
        to: el.scrollTop + el.clientHeight,
        line,
      };
    });
    expect(view.cursor).toBeGreaterThanOrEqual(view.from);
    expect(view.cursor + view.line).toBeLessThanOrEqual(view.to);
  });
});

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 360, height: 780 },
    hasTouch: true,
    isMobile: true,
  });

  test("Quote takes the words that were selected when it was tapped", async ({
    page,
  }) => {
    await open(page);
    await say(page, answer("Keys are kept for 24 hours."));
    const line = transcript(page).getByText("Keys are kept");
    await select(line, "24 hours");
    await expect(quote(page)).toBeVisible();
    expect((await quote(page).boundingBox())!.height).toBeCloseTo(44, 0);
    // The tap may clear the selection before its click.
    await quote(page).dispatchEvent("pointerdown");
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await settled(page);
    await quote(page).dispatchEvent("click");
    expect(await written(page)).toBe("> 24 hours\n|");
    await expect(field(page)).toBeFocused();
  });

  test("a tap quotes what was selected when it began", async ({ page }) => {
    await open(page);
    await say(page, answer("Keys are kept for 24 hours."));
    const line = transcript(page).getByText("Keys are kept");
    /* Some phones change or clear the selection before the tap's click arrives: what's
     * done between the finger's landing and lifting stands for that. */
    const tapAfter = async (between: () => Promise<unknown>) => {
      await quote(page).dispatchEvent("pointerdown", { pointerType: "touch" });
      await between();
      await settled(page);
      await quote(page).evaluate((button: HTMLButtonElement) => {
        button.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        button.click();
      });
    };
    await select(line, "24 hours");
    await tapAfter(() =>
      page.evaluate(() => getSelection()!.removeAllRanges()),
    );
    expect(await written(page)).toBe("> 24 hours\n|");
    await field(page).fill("");
    await select(line, "Keys");
    await tapAfter(() => select(line, "kept"));
    expect(await written(page)).toBe("> Keys\n|");
  });

  test("a tap elsewhere takes it away", async ({ page }) => {
    await open(page);
    await say(page, answer("Keys are kept for 24 hours."));
    await select(transcript(page).getByText("Keys are kept"), "24 hours");
    await expect(quote(page)).toBeVisible();
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await expect(quote(page)).toHaveCount(0);
  });
});

test("a long model name is cut for Quote, never Quote itself", async ({
  page,
}) => {
  await page.setViewportSize({ width: 360, height: 780 });
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-models",
  );
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      model: "An extraordinarily long name of a model, extended",
    }),
  );
  await page.evaluate(() =>
    window.__mockHub!.appendEvents("box:b-scenario", "claude/a-scenario", [
      { id: "900:0", kind: "text", text: "Some words." } as TranscriptEvent,
    ]),
  );
  await select(transcript(page).getByText("Some words."), "words");
  await expect(quote(page)).toBeVisible();
  const at = (await quote(page).boundingBox())!;
  const send = (await page.getByTestId("composer-send").boundingBox())!;
  expect(at.width).toBeGreaterThan(60);
  expect(at.x + at.width).toBeLessThanOrEqual(send.x);
  const model = (await page.locator(".model-button").boundingBox())!;
  expect(model.x + model.width).toBeLessThanOrEqual(at.x);
});

test("a quote across answers takes none of Copy's words", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await open(page);
  const asked = (text: string, id: string) => ({
    id,
    kind: "user",
    source: "prompt",
    text,
    ts: "2026-01-02T03:00:00Z",
  });
  await say(
    page,
    asked("Keep the keys?", "900:0"),
    answer("Keys are kept for 24 hours.", "901:0"),
    asked("And the logs?", "902:0"),
  );
  const copy = transcript(page).getByRole("button", { name: "Copy answer" });
  const across = async () => {
    await select(transcript(page), "Keep the keys?", "And the logs?");
    await quote(page).click();
    await expect(field(page)).toHaveValue(
      /Keys are kept for 24 hours\.[^]*And the logs\?/,
    );
    await expect(field(page)).not.toHaveValue(/Cop|Couldn|2 Jan|\d\d:\d\d/);
    await field(page).fill("");
  };
  await across();
  // With what the button says after a press, too.
  await copy.click();
  await expect(transcript(page).getByRole("status").first()).toBeAttached();
  await expect(copy).toContainText("Copied");
  await across();
});
