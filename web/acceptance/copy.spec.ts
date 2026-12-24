import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

async function open(page: Page, event: object) {
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events: [{ id: "0:0", ...event }] },
    }),
  );
  await page.goto("/a/local/claude?mock=1");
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
  const button = page.getByRole("button", { name: "Copy" });
  const said = page.locator("hub-copy [role=status]");
  const shown = page.locator("hub-copy [data-shown]");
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
  const button = page.getByRole("button", { name: "Copy" });
  const { width } = (await button.boundingBox())!;
  await button.click();
  await expect(page.locator("hub-copy [data-shown]")).toHaveText(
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
