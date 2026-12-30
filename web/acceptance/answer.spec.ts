import { expect, test } from "../shared/browser-test.ts";
import type { Locator, Page } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

const sizes = [
  { name: "at a desk", width: 1106, height: 723, touch: false },
  { name: "on a phone", width: 390, height: 844, touch: true },
];

/** One answer of the agent's, written here, in a conversation of its own. */
async function answer(
  newPage: (options: object) => Promise<Page>,
  size: (typeof sizes)[number],
  text: string,
) {
  const page = await newPage({
    viewport: { width: size.width, height: size.height },
    hasTouch: size.touch,
    isMobile: size.touch,
  });
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events: [{ kind: "text", id: "0:0", text }] },
    }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const prose = page.locator("hub-transcript .prose");
  await expect(prose).toBeVisible();
  return { page, prose };
}
const box = async (part: Locator) => (await part.boundingBox())!;
const lines = (part: Locator) =>
  part.evaluate((el) =>
    Math.round(
      el.getBoundingClientRect().height /
        parseFloat(getComputedStyle(el).lineHeight),
    ),
  );

for (const size of sizes) {
  test(`A list keeps its levels and what belongs to a point, ${size.name}`, async ({
    newPage,
  }) => {
    const { prose } = await answer(
      newPage,
      size,
      "1. First\n   - Under it\n     - Deeper\n\n   ```\n   code\n     more\n   ```\n2. Second\n\n- [x] Done\n- [ ] Open",
    );
    // Where the words themselves start: a point's element holds what's under it, too.
    const left = (text: string) =>
      prose.evaluate((el, text) => {
        const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        while (walk.nextNode())
          if (walk.currentNode.textContent!.trim() === text) {
            const words = document.createRange();
            words.selectNode(walk.currentNode);
            return words.getBoundingClientRect().x;
          }
        throw Error(text);
      }, text);
    expect(await left("Under it")).toBeGreaterThan((await left("First")) + 10);
    expect(await left("Deeper")).toBeGreaterThan((await left("Under it")) + 10);
    const code = prose.locator("li .code-wrap");
    expect(await code.locator("code").textContent()).toBe("code\n  more");
    expect((await box(code)).x).toBeCloseTo(await left("First"), 0);
    await expect(prose.locator("ol")).toHaveCount(1);
    await expect(prose.getByRole("checkbox", { name: "Done" })).toBeChecked();
    await expect(
      prose.getByRole("checkbox", { name: "Open" }),
    ).not.toBeChecked();
    // Drawn by the app: the browser's own, switched off, is grey all over. A done one is filled
    // with the grey of quiet words, not the blue of what can be pressed, and has its tick; an
    // open one has only an edge.
    const [done, open] = await Promise.all(
      ["Done", "Open"].map((name) =>
        prose.getByRole("checkbox", { name }).evaluate((element) => {
          const style = getComputedStyle(element);
          const probe = element.ownerDocument.createElement("i");
          probe.style.color = "var(--text-muted)";
          element.after(probe);
          const muted = getComputedStyle(probe).color;
          probe.remove();
          return {
            appearance: style.appearance,
            filled: style.backgroundColor === muted,
            tick: style.maskImage.startsWith("url("),
            edge: parseFloat(style.borderTopWidth),
          };
        }),
      ),
    );
    expect(done).toEqual({
      appearance: "none",
      filled: true,
      tick: true,
      edge: 0,
    });
    expect(open).toEqual({
      appearance: "none",
      filled: false,
      tick: false,
      edge: 1,
    });
    await expect(prose).not.toContainText("[");
  });

  test(`A wide table breaks between words and scrolls by itself, ${size.name}`, async ({
    newPage,
  }) => {
    const names = Array.from({ length: 14 }, (_, i) => `Retries${i}`);
    const long = "src/import/" + "averylongname".repeat(12) + ".ts";
    const { page, prose } = await answer(
      newPage,
      size,
      [
        `|${names.join("|")}|`,
        `|${names.map(() => "---").join("|")}|`,
        `|${names.map(() => "2,410,876").join("|")}|`,
        "",
        "| File | Note |",
        "|---|---|",
        "| a.ts | Renews its lease every five minutes while it works |",
        `| \`${long}\` | none |`,
        "",
        long,
      ].join("\n"),
    );
    for (const cell of await prose.locator("table").first().locator("th").all())
      expect(
        await cell.evaluate((el) => {
          const words = document.createRange();
          words.selectNodeContents(el);
          return words.getClientRects().length;
        }),
      ).toBe(1);
    const wrap = prose.locator(".table-wrap").first();
    expect(
      await wrap.evaluate((el) => el.scrollWidth - el.clientWidth),
    ).toBeGreaterThan(100);
    // A long path breaks instead of pressing the text beside it into a word's width.
    const notes = prose.locator("table").nth(1).locator("tr td:last-child");
    expect(await lines(notes.first())).toBeLessThanOrEqual(6);
    expect(
      await prose
        .locator(".table-wrap")
        .nth(1)
        .evaluate((el) => el.scrollWidth - el.clientWidth),
    ).toBeLessThanOrEqual(0);
    // Neither the conversation nor the page goes sideways, and nothing sticks out of the text.
    for (const part of [page.getByTestId("transcript"), page.locator("html")])
      expect(
        await part.evaluate((el) => el.scrollWidth - el.clientWidth),
      ).toBeLessThanOrEqual(0);
    const column = await box(prose);
    for (const part of await prose.locator(":scope > *").all()) {
      const at = await box(part);
      expect(at.x + at.width).toBeLessThanOrEqual(column.x + column.width + 1);
    }
  });

  test(`Code and links leave a text's lines as high as the others, ${size.name}`, async ({
    newPage,
  }) => {
    const words = "word ".repeat(30);
    const { prose } = await answer(
      newPage,
      size,
      `${words}\n\n${words} \`code\` ${words} [a link here](https://a.test) ${words}\n\n- plain\n- \`code\``,
    );
    for (const part of await prose.locator("p, li").all()) {
      const { height } = await box(part);
      expect(height).toBeCloseTo((await lines(part)) * 23, 0);
    }
    if (size.touch)
      expect(
        (await box(prose.getByRole("link"))).height,
      ).toBeGreaterThanOrEqual(44);
  });

  test(`Headings are told apart by size, ${size.name}`, async ({ newPage }) => {
    const { prose } = await answer(
      newPage,
      size,
      "Text\n\n## Two\n\nText\n\n### Three\n\n#### Four",
    );
    expect(
      await prose
        .getByRole("heading")
        .evaluateAll((all) =>
          all.map((el) => parseFloat(getComputedStyle(el).fontSize)),
        ),
    ).toEqual([18, 16, 14]);
  });
}

for (const size of sizes)
  test(`A long line of code goes on further in than it begins, and is copied as written, ${size.name}`, async ({
    newPage,
  }) => {
    const long = "word ".repeat(40).trim();
    const code = `send(${long})\n\n  two(${long})\n\ttab(${long})\n${" ".repeat(24)}deep(${long})\n/* over\n   two lines */`;
    const { page, prose } = await answer(
      newPage,
      size,
      `\`\`\`go\n${code}\n\`\`\``,
    );
    const block = prose.locator(".code-wrap code");
    expect(await block.textContent()).toBe(code);
    await expect(block.locator(".code-comment")).toHaveText([
      "/* over",
      "two lines */",
    ]);
    // In characters from the block's left edge: where each line begins, and where its rest goes.
    const [begins, goesOn] = await block.evaluate((el) => {
      const probe = document.createElement("span");
      probe.textContent = "0".repeat(10);
      el.append(probe);
      const ch = probe.getBoundingClientRect().width / 10;
      probe.remove();
      const left = el.closest("pre")!.getBoundingClientRect().left;
      const pad = parseFloat(getComputedStyle(el.closest("pre")!).paddingLeft);
      const at = (text: Text, i: number) => {
        const one = document.createRange();
        one.setStart(text, i);
        one.setEnd(text, i + 1);
        return one.getBoundingClientRect();
      };
      const both: [number[], number[]] = [[], []];
      for (const line of el.children) {
        const text = line.firstChild as Text;
        if (!text.data?.includes("(")) continue;
        const from = text.data.search(/\S/),
          first = at(text, from);
        let i = from;
        while (at(text, i).top < first.bottom) i++;
        for (const [n, x] of [first.left, at(text, i).left].entries())
          both[n]!.push(Math.round((x - left - pad) / ch));
      }
      return both;
    });
    const tab = size.touch ? 2 : 4;
    expect(begins).toEqual([0, 2, tab, 24]);
    // After a tab, at a tab stop; and never so far in that no room is left for words.
    expect(goesOn).toEqual([2, 4, 2 * tab, 16]);
    expect(
      await page.evaluate(() => {
        getSelection()!.selectAllChildren(
          document.querySelector(".code-wrap code")!,
        );
        return getSelection()!.toString();
      }),
    ).toBe(code);
  });

for (const size of sizes)
  for (const reading of ["the end", "the code's beginning"])
    test(`Code that comes while the answer is written moves nothing under one who reads ${reading}, ${size.name}`, async ({
      newPage,
    }) => {
      const page = await newPage({
        viewport: { width: size.width, height: size.height },
        hasTouch: size.touch,
        isMobile: size.touch,
      });
      await page.goto("/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
      await expect(page.getByTestId("app-ready")).toBeAttached();
      const step = `next(${"argument, ".repeat(12)}last)`;
      const text = `Here it is.\n\n\`\`\`go\n// ${"Why it is so. ".repeat(8)}\nfunc all() {\n${`\t\t${step} /* why\n    not */\n\n`.repeat(8)}}\n\`\`\`\n\nThat's all.`;
      // A frame for each piece: two in one could hide what the first one moved.
      const write = (to: number) =>
        page.evaluate(
          async ([before, text]) => {
            window.__mockHub!.appendEvents("box:host", "claude/a-6-working", [
              { id: "899:0", kind: "text", text: before! },
              { id: "900:0", kind: "user", source: "prompt", text: "Go on." },
              { id: "901:0", kind: "text", text: text! },
            ]);
            await new Promise((next) => requestAnimationFrame(next));
          },
          ["One line of many.\n\n".repeat(30), text.slice(0, to)],
        );
      const first = page.locator(".code-wrap code").first();
      let to = text.indexOf("next(");
      await write(to);
      await expect(first).toBeVisible();
      const log = page.getByTestId("transcript");
      const end = reading === "the end";
      if (!end) {
        await log.evaluate((el) => (el.scrollTop -= 200));
        await expect(
          page.getByRole("button", { name: /Latest/ }),
        ).toBeVisible();
      }
      await log.evaluate((el, end) => {
        const code = el.querySelector(".code-wrap")!;
        const top = code.getBoundingClientRect().top;
        const seen = { from: code.clientHeight, height: 0, off: 0, shrank: 0 };
        Object.assign(window, { seen });
        const look = () => {
          const now = code.isConnected ? code.getBoundingClientRect() : null;
          const off = !now
            ? Infinity
            : end
              ? el.scrollHeight - el.clientHeight - el.scrollTop
              : Math.abs(now.top - top);
          seen.off = Math.max(seen.off, off);
          seen.shrank = Math.max(seen.shrank, seen.height - (now?.height ?? 0));
          seen.height = now?.height ?? 0;
          requestAnimationFrame(look);
        };
        look();
      }, end);
      while (to < text.length) await write((to += 23));
      await expect(log).toContainText("That's all.");
      const seen = await page.evaluate(async () => {
        await new Promise((next) =>
          requestAnimationFrame(() => requestAnimationFrame(next)),
        );
        return (
          window as unknown as {
            seen: Record<"from" | "height" | "off" | "shrank", number>;
          }
        ).seen;
      });
      expect(seen.height).toBeGreaterThan(seen.from + 300);
      expect(seen.off).toBeLessThanOrEqual(1);
      expect(seen.shrank).toBeLessThanOrEqual(1);
    });

test("Code shows its comments, strings and keywords", async ({ newPage }) => {
  const { prose } = await answer(
    newPage,
    sizes[0]!,
    '```ts\nconst a = "b"; // <img src=x>\n```\n\n```\nconst a\n```',
  );
  await expect(prose.locator(".code-keyword")).toHaveText(["const"]);
  await expect(prose.locator(".code-string")).toHaveText(['"b"']);
  await expect(prose.locator(".code-comment")).toHaveText(["// <img src=x>"]);
  await expect(prose.locator("img")).toHaveCount(0);
});

test("a wide phone table keeps short headers and times together", async ({
  newPage,
}) => {
  const { prose, page } = await answer(
    newPage,
    sizes[1]!,
    [
      "Test suite | Last run | Typical time | Previous run | Peak memory | Result | Test count | Longest test | Slowest run | First run",
      Array(10).fill("---").join(" | "),
      Array(10).fill("34.2 s").join(" | "),
    ].join("\n"),
  );
  for (const width of [320, 390]) {
    await page.setViewportSize({ width, height: 844 });
    const cells = prose.locator("th,td");
    await expect(cells).toHaveCount(20);
    expect(
      await cells.evaluateAll((cells) =>
        cells.every((cell) => {
          const range = document.createRange();
          range.selectNodeContents(cell);
          return range.getClientRects().length === 1;
        }),
      ),
    ).toBe(true);
  }
});
