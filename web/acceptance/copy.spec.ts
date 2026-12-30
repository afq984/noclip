import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

async function open(page: Page, event: object) {
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events: [{ id: "0:0", ...event }] },
    }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
}
// Written flush left under an indented fence, as agents do: it keeps its own levels.
const lines = "def f():\n    return 'a' # b";
const code = {
  kind: "text",
  text: `1. Add:\n   \`\`\`py\n${lines}\n   \`\`\``,
};

test("Copy says so once the browser has confirmed it, and keeps its width", async ({
  page,
}) => {
  await page.addInitScript(() =>
    Object.defineProperty(navigator, "clipboard", {
      value: {
        writeText: (text: string) =>
          new Promise<void>((done) =>
            Object.assign(window, { copied: text, confirm: done }),
          ),
      },
    }),
  );
  await open(page, code);
  const button = page.getByRole("button", { name: "Copy", exact: true });
  const said = page.locator(".code-wrap hub-copy [role=status]");
  const shown = page.locator(".code-wrap hub-copy [data-shown]");
  const { width } = (await button.boundingBox())!;
  const at = (await shown.boundingBox())!;
  const lang = (await page
    .locator(".code-caption")
    .getByText("py", { exact: true })
    .boundingBox())!;
  expect(at.y + at.height / 2).toBeCloseTo(lang.y + lang.height / 2, 0);
  await button.click();
  await expect(shown).toHaveText("Copy");
  await expect(said).toHaveText("");
  expect(
    await page.evaluate(() => (window as unknown as { copied: string }).copied),
  ).toBe(lines);
  await page.evaluate(() =>
    (window as unknown as { confirm: () => void }).confirm(),
  );
  await expect(shown).toHaveText("Copied");
  await expect(said).toHaveText("Copied");
  expect((await button.boundingBox())!.width).toBe(width);
  await expect(shown).toHaveText("Copy");
  await expect(said).toHaveText("");
});

test("Where the browser refuses, Copy says so and selects the code", async ({
  page,
}) => {
  await page.addInitScript(() =>
    Object.defineProperty(navigator, "clipboard", { value: undefined }),
  );
  await open(page, code);
  const button = page.getByRole("button", { name: "Copy", exact: true });
  const { width } = (await button.boundingBox())!;
  await button.click();
  await expect(page.locator(".code-wrap hub-copy [data-shown]")).toHaveText(
    "Couldn’t copy",
  );
  expect((await button.boundingBox())!.width).toBe(width);
  expect(await page.evaluate(() => getSelection()!.toString())).toBe(lines);
});

test("Code in one's own message reads as code and copies as typed", async ({
  page,
}) => {
  const typed = "Look in `logs/` and `a b`,\nnot in *.ts or **here**.\n\n- `x";
  await open(page, { kind: "user", text: typed });
  const own = page.locator(".message-text");
  await expect(own.locator("code")).toHaveCount(2);
  for (const tick of await own.locator(".tick").all())
    expect((await tick.boundingBox())?.width ?? 0).toBe(0);
  await expect(own.locator("strong, li")).toHaveCount(0);
  await own.evaluate((el) => getSelection()!.selectAllChildren(el));
  expect(await page.evaluate(() => getSelection()!.toString())).toBe(typed);
});

test("Quoted lines of one's own message are drawn as quotes and copy as typed", async ({
  page,
}) => {
  const typed = [
    "> Keys are kept for `24 hours`.",
    "",
    "Make that `7 days`.",
    "",
    "",
    "> When the bank refuses,",
    ">",
    "> nothing is tried again.",
    "No, try once more.",
    "",
    "> one",
    "",
    "> two",
    "",
    "",
    "> three",
    "```",
    "> not this",
    "```",
    ">file",
  ].join("\n");
  await open(page, { kind: "user", text: typed });
  const own = page.locator(".message-text");
  const quotes = own.locator(".own-quote");
  await expect(quotes).toHaveCount(5);
  for (const tick of await own.locator(".tick").all())
    expect((await tick.boundingBox())?.width ?? 0).toBe(0);
  await expect(quotes.first()).toHaveCSS("border-left-width", "2px");
  await expect(quotes.first().locator("code")).toHaveCSS(
    "background-color",
    "rgba(0, 0, 0, 0)",
  );
  await expect(own.locator(".own-said code")).not.toHaveCSS(
    "background-color",
    "rgba(0, 0, 0, 0)",
  );
  // Each line is as high as the message's others.
  const line = await own.evaluate((el) =>
    parseFloat(getComputedStyle(el).lineHeight),
  );
  const boxes = await own.locator(".own-quote, .own-said").evaluateAll((all) =>
    all.map((el) => {
      const { top, bottom, height } = el.getBoundingClientRect();
      return { top, bottom, height };
    }),
  );
  const lines = boxes.map((b) => Math.round(b.height / line));
  // The second words are "No, try once more.", the third one blank line.
  expect(lines).toEqual([1, 2, 3, 1, 1, 1, 1, 1, 4]);
  const between = boxes.slice(1).map((b, i) => b.top - boxes[i]!.bottom);
  // To the words below a quote 4 px, and to the next quote 12 px.
  expect(between.map(Math.round)).toEqual([4, 12, 4, 12, 12, 4, 12, 4]);
  await own.evaluate((el) => getSelection()!.selectAllChildren(el));
  expect(await page.evaluate(() => getSelection()!.toString())).toBe(typed);
});
