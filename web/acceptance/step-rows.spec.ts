import { expect, test } from "../shared/browser-test.ts";
import type { Locator, Page } from "../shared/browser-test.ts";
import { unfold } from "../shared/folded.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };
import type { TranscriptEvent } from "../shared/protocol.ts";

const sizes = [
  { name: "at a desk", width: 1106, height: 723, touch: false },
  { name: "on a phone", width: 390, height: 844, touch: true },
];
const opened = (
  newPage: (options: object) => Promise<Page>,
  size: (typeof sizes)[number],
) =>
  newPage({
    viewport: { width: size.width, height: size.height },
    hasTouch: size.touch,
  });

/** Scrolls up as a user does. Never through a locator of a button: Playwright would scroll to it. */
async function scrollUp(page: Page, by: number) {
  const log = (await page.getByTestId("transcript").boundingBox())!;
  await page.mouse.move(log.x + log.width / 2, log.y + 40);
  await page.mouse.wheel(0, -by);
}
/** Where a button is, once it's whole in the visible part with nothing over its middle. */
async function placed(page: Page, button: Locator) {
  await expect(button).toBeInViewport({ ratio: 1 });
  const place = (await button.boundingBox())!;
  const log = (await page.getByTestId("transcript").boundingBox())!;
  expect(place.y).toBeGreaterThanOrEqual(log.y);
  expect(place.y + place.height).toBeLessThanOrEqual(log.y + log.height);
  expect(
    Math.abs(place.x + place.width / 2 - log.x - log.width / 2),
  ).toBeLessThanOrEqual(1);
  expect(
    await button.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return el.contains(
        document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2),
      );
    }),
  ).toBe(true);
  return place;
}
const press = (page: Page, at: Awaited<ReturnType<typeof placed>>) =>
  page.mouse.click(at.x + at.width / 2, at.y + at.height / 2);
const top = (page: Page) =>
  page.getByTestId("transcript").evaluate((el) => el.scrollTop);

for (const size of sizes) {
  test(`Latest stays in view while a long conversation scrolls, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-long");
    const latest = page.getByTestId("jump-latest");
    await expect.poll(() => top(page)).toBeGreaterThan(3000);
    await scrollUp(page, 600);
    await expect(latest).toHaveCount(1);
    const first = await placed(page, latest);
    await scrollUp(page, 1500);
    expect(await placed(page, latest)).toEqual(first);
    // A wheel over the button scrolls the text under it.
    const before = await top(page);
    await page.mouse.move(
      first.x + first.width / 2,
      first.y + first.height / 2,
    );
    await page.mouse.wheel(0, -200);
    await expect.poll(() => top(page)).toBeLessThan(before);
    await press(page, await placed(page, latest));
    await expect(latest).toHaveCount(0);
    await expect
      .poll(() =>
        page
          .getByTestId("transcript")
          .evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop),
      )
      .toBeLessThan(2);
  });

  test(`Latest and the question's button have a place each, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/local/builder?mock=1&scenario=chat");
    const latest = page.getByTestId("jump-latest"),
      ask = page.getByTestId("chat-jump");
    await expect.poll(() => top(page)).toBeGreaterThan(100);
    await scrollUp(page, 2000);
    await expect(ask).toHaveCount(1);
    await expect(latest).toHaveCount(1);
    const upper = await placed(page, ask),
      lower = await placed(page, latest);
    expect(upper.y + upper.height).toBeLessThanOrEqual(lower.y);
    await press(page, upper);
    // The question is there now, and Latest hasn't moved into the place just pressed.
    await expect(ask).toHaveCount(0);
    if (await latest.count()) expect(await placed(page, latest)).toEqual(lower);
    await scrollUp(page, 2000);
    await expect(latest).toHaveCount(1);
    await press(page, await placed(page, latest));
    await expect(latest).toHaveCount(0);
  });

  test(`every kind of step has its picture first and its arrow at the end, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    let n = 0;
    const id = () => `${n++}:0` as const;
    const say = (): TranscriptEvent => ({ kind: "text", id: id(), text: "ok" });
    const tools = [
      "exec",
      "edit",
      "read",
      "search",
      "fetch",
      "delete",
      "move",
      "task",
      "plan",
      "other",
      "question",
      "proposal",
    ] as const;
    const notices = [
      "command-output",
      "summary",
      "background",
      "task-notification",
      "hook-prompt",
      "non-human-origin",
      "something-new",
    ];
    const events = [
      ...tools.flatMap((tool) => [
        {
          kind: "call",
          id: id(),
          callId: `call-${tool}`,
          tool,
          name: tool,
          title: tool,
        },
        say(),
      ]),
      // Has its words only, with nothing after them.
      {
        kind: "call",
        id: id(),
        callId: "planning",
        tool: "other",
        name: "EnterPlanMode",
        title: "",
      },
      say(),
      { kind: "thinking", id: id(), text: "a thought" },
      say(),
      ...notices.map((code) => ({ kind: "notice", id: id(), code, text: "x" })),
      {
        kind: "user",
        id: id(),
        text: "Done.",
        from: { agent: "helper", name: "helper" },
      },
      // Three together make a group.
      ...["a", "b", "c"].map((callId) => ({
        kind: "call",
        id: id(),
        callId,
        tool: "read",
        name: "Read",
        title: callId,
      })),
    ] as TranscriptEvent[];
    await page.route("**/fixtures/claude.json", (r) =>
      r.fulfill({ json: { ...claude, events } }),
    );
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
    const rows = page.getByTestId("transcript").locator(".step");
    await expect(page.locator(".step--summary")).toHaveCount(1);
    await page.locator(".step--summary").click();
    await expect(rows).toHaveCount(
      tools.length + 1 + 1 + notices.length + 1 + 1 + 3,
    );
    await atTheEnd(rows);
    // A patch in a question for approval lists its files the same way.
    await page.goto("/a/devbox/permission?mock=1&scenario=exact-bash");
    await expect(page.getByTestId("ask-card")).toBeVisible();
    await page.evaluate(() =>
      window.__mockHub!.patchAsk({
        tool: { name: "apply_patch", kind: "codex_patch" },
        input: {
          files: [
            { path: "a.ts", op: "modify", added: 1, removed: 0, hunks: [] },
            { path: "b.ts", op: "delete", added: 0, removed: 1, hunks: [] },
          ],
        },
      }),
    );
    const files = page.getByTestId("ask-card").locator(".step");
    await expect(files).toHaveCount(2);
    await atTheEnd(files);
    // What agents write to each other.
    await page.goto("/a/local/builder?mock=1&scenario=chat-peer-states");
    const messages = page.getByTestId("transcript").locator(".step--msg");
    await expect(messages.first()).toBeVisible();
    await atTheEnd(messages);
  });
}

async function atTheEnd(rows: Locator) {
  const looks = await rows.evaluateAll((all) =>
    all.map((row) => {
      const arrow = row.querySelector(".chev")?.getBoundingClientRect();
      return {
        words: row.textContent!.replace(/\s+/g, " ").trim(),
        picture: row.firstElementChild!.classList.contains("step-icon"),
        end:
          arrow &&
          Math.round(
            row.getBoundingClientRect().right - (arrow.left + arrow.right) / 2,
          ),
      };
    }),
  );
  for (const look of looks)
    expect(look).toEqual({ words: look.words, picture: true, end: 15 });
}

test("a step that went wrong says so in words", async ({ page }) => {
  const outcomes = [
    ["ok", undefined, "20 lines"],
    ["error", undefined, "failed"],
    ["error", 2, "exit 2"],
    ["denied", undefined, "denied"],
    ["stopped", undefined, "stopped"], // by the user's Interrupt, so not in red
  ] as const;
  const events = outcomes.flatMap(([status, exit], i) => [
    {
      kind: "call",
      id: `${3 * i}:0`,
      callId: `c${i}`,
      tool: "exec",
      name: "Bash",
      title: "make",
    },
    {
      kind: "result",
      id: `${3 * i + 1}:0`,
      callId: `c${i}`,
      status,
      exit,
      lines: 20,
      text: "output",
    },
    { kind: "text", id: `${3 * i + 2}:0`, text: "ok" },
  ]) as TranscriptEvent[];
  await page.route("**/fixtures/claude.json", (r) =>
    r.fulfill({ json: { ...claude, events } }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const chips = page.locator(".tool-toggle .chip");
  await expect(chips).toHaveText(outcomes.map(([, , words]) => words));
  await expect(page.locator(".tool-toggle .chip--danger")).toHaveCount(3);
});

test("a picture that was read is said to be one, not no lines", async ({
  page,
}) => {
  const image = { media: "image/png", bytes: 2048 };
  const events = [1, 2].flatMap((n) => [
    {
      kind: "call",
      id: `${3 * n}:0`,
      callId: `c${n}`,
      tool: "read",
      name: "Read",
      title: "shot.png",
    },
    {
      kind: "result",
      id: `${3 * n + 1}:0`,
      callId: `c${n}`,
      status: "ok",
      images: Array<typeof image>(n).fill(image),
      lines: 0,
      text: "",
    },
    { kind: "text", id: `${3 * n + 2}:0`, text: "Seen." },
  ]) as TranscriptEvent[];
  await page.route("**/fixtures/claude.json", (r) =>
    r.fulfill({ json: { ...claude, events } }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await unfold(page);
  await expect(page.locator(".tool-toggle .chip")).toHaveText([
    "picture",
    "2 pictures",
  ]);
  await page.getByTestId("tool-toggle").first().click();
  await expect(page.locator(".tool-result small").first()).toHaveText(
    "✓ ok · picture",
  );
});

for (const size of sizes) {
  test(`A step's words stand on one line, in the middle of its row, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.route("**/fixtures/claude.json", (route) =>
      route.fulfill({
        json: {
          ...claude,
          events: [
            { kind: "thinking", id: "0:0", text: "About it", ms: 2000 },
            {
              kind: "call",
              id: "1:0",
              callId: "a",
              tool: "exec",
              name: "Bash",
              title: "go test ./...",
            },
          ],
        },
      }),
    );
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
    const rows = page.locator("hub-transcript .step");
    await expect(rows).toHaveCount(2);
    for (const row of await rows.all()) {
      const { height, bases, middle } = await row.evaluate((el) => {
        const base = (part: Element) => {
          const mark = document.createElement("span");
          mark.style.cssText = "display:inline-block;width:0;height:0";
          part.append(mark);
          const at = mark.getBoundingClientRect().bottom;
          mark.remove();
          return at;
        };
        const box = el.getBoundingClientRect();
        const word = el.querySelector(".tool")!.getBoundingClientRect();
        return {
          height: box.height,
          bases: [".tool", ".target"].map((part) =>
            base(el.querySelector(part)!),
          ),
          middle: word.y + word.height / 2 - box.y - box.height / 2,
        };
      });
      expect(height).toBe(size.touch ? 44 : 32);
      expect(Math.abs(bases[0]! - bases[1]!)).toBeLessThanOrEqual(0.5);
      expect(Math.abs(middle)).toBeLessThanOrEqual(1);
    }
  });

  test(`What can't be opened is said where the conversation stands, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/sandbox-2/unknown?mock=1");
    const message = page
      .locator("hub-transcript [role=status]")
      .filter({ hasText: "sandbox-2 isn't connected" });
    await expect(message).toBeVisible();
    const said = (await message.boundingBox())!;
    const field = (await page.locator(".composer").boundingBox())!;
    expect(said.x).toBeCloseTo(field.x, 0);
  });

  test(`Text fades at the edges, and what's there can still be pressed, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-long");
    await expect.poll(() => top(page)).toBeGreaterThan(3000);
    const log = (await page.getByTestId("transcript").boundingBox())!;
    const edges = await page.locator("hub-transcript").evaluate(
      (el, log) =>
        ["::before", "::after"].map((edge) => {
          const drawn = getComputedStyle(el, edge);
          const y = edge === "::before" ? log.y + 3 : log.y + log.height - 3;
          return {
            fades: drawn.backgroundImage.startsWith("linear-gradient"),
            // Clear of the scroll bar.
            clear: parseFloat(drawn.right) >= 4,
            pressed: !!document
              .elementFromPoint(log.x + log.width / 2, y)
              ?.closest("[data-testid=transcript]"),
          };
        }),
      log,
    );
    expect(edges).toEqual(
      Array(2).fill({ fades: true, clear: true, pressed: true }),
    );
  });
}

test("the question's button doesn't stay after Screen with its card in sight", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  const view = (view: "screen" | "transcript") =>
    page.evaluate((view) => {
      document.querySelector("hub-transcript")!.model.setView(view);
    }, view);
  const ask = page.getByTestId("chat-jump");
  await expect(page.locator("[data-chat-msg]").first()).toBeAttached();
  await page.waitForTimeout(500);
  await expect(ask).toHaveCount(0);
  await view("screen");
  // Something that draws the transcript while it's out of sight.
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "builder", "working"),
  );
  await page.waitForTimeout(200);
  await view("transcript");
  await page.waitForTimeout(200);
  await expect(ask).toHaveCount(0);
});

test("a question asked under Screen has its button once back", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  const view = (view: "screen" | "transcript") =>
    page.evaluate((view) => {
      document.querySelector("hub-transcript")!.model.setView(view);
    }, view);
  const ask = page.getByTestId("chat-jump"),
    log = page.getByTestId("transcript");
  await expect(page.locator("[data-chat-msg]").first()).toBeAttached();
  await page.waitForTimeout(500);
  // Not asked yet, and the reader far above where its card stands.
  const question = await page.evaluate(() => {
    const { agent } = document.querySelector("hub-transcript")!.model;
    const question = agent!.chatQuestion;
    window.__mockHub!.patchAgent("local", "builder", {
      chatQuestion: undefined,
    } as never);
    return question;
  });
  await log.evaluate((el) => (el.scrollTop = 0));
  await page.waitForTimeout(200);
  await view("screen");
  await page.evaluate(
    (chatQuestion) =>
      window.__mockHub!.patchAgent("local", "builder", {
        chatQuestion,
      } as never),
    question,
  );
  await page.waitForTimeout(200);
  await view("transcript");
  await expect(ask).toHaveCount(1);
});

for (const size of sizes) {
  test(`a change's line numbers stay whole, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(() => {
      const diff = {
        files: [
          {
            path: "a.go",
            op: "modify" as const,
            added: 3,
            removed: 3,
            hunks: [98, 998, 9990, 12345].map((at) => ({
              old: [at, 3] as [number, number],
              new: [at, 3] as [number, number],
              lines: [" a", "-b", "+c", " d"],
            })),
          },
        ],
      };
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "900:0",
          kind: "call",
          callId: "c1",
          name: "Edit",
          tool: "edit",
          title: "a.go",
          path: "a.go",
          diff,
        },
        {
          id: "901:0",
          kind: "result",
          callId: "c1",
          status: "ok",
          lines: 1,
          text: "ok",
        },
      ]);
    });
    await page.getByTestId("tool-toggle").last().click();
    const lines = page.locator(".dl:not(.h)");
    await expect(lines).toHaveCount(16);
    const seen = await lines.evaluateAll((all) =>
      all.map((line) => {
        const [, next, sign, text] = [...line.children].map((cell) =>
          cell.getBoundingClientRect(),
        );
        return {
          height: line.getBoundingClientRect().height,
          code: Math.round(text!.left),
          apart: [...line.querySelectorAll(".n")].every(
            (n) => n.scrollWidth <= n.clientWidth,
          ),
          before: next!.right <= sign!.left,
        };
      }),
    );
    // One line high each, and up to four digits all code starts at the same place.
    expect(new Set(seen.map((line) => line.height)).size).toBe(1);
    expect(new Set(seen.slice(0, 12).map((line) => line.code)).size).toBe(1);
    expect(seen.every((line) => line.apart && line.before)).toBe(true);
  });
}

for (const size of sizes) {
  test(`a change's columns fit its lines, which wrap as in a file, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const long = "name := value + ".repeat(20);
    await page.evaluate((long) => {
      const change = (at: number, id: number) => [
        {
          id: `${id}:0`,
          kind: "call" as const,
          callId: `c${id}`,
          name: "Edit",
          tool: "edit" as const,
          title: "a.go",
          path: "a.go",
          diff: {
            files: [
              {
                path: "a.go",
                op: "modify" as const,
                added: 2,
                removed: 0,
                hunks: [
                  {
                    old: [at, 0] as [number, number],
                    new: [at, 2] as [number, number],
                    lines: [`+\t\t${long}`, `+    ${long}`],
                  },
                ],
              },
            ],
          },
        },
        {
          id: `${id + 1}:0`,
          kind: "result" as const,
          callId: `c${id}`,
          status: "ok" as const,
          lines: 1,
          text: "ok",
        },
      ];
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        ...change(5, 900),
        ...change(1200, 902),
      ] as TranscriptEvent[]);
    }, long);
    for (const step of await page.getByTestId("tool-toggle").all())
      await step.click();
    const lines = page.locator(".dl:not(.h)");
    await expect(lines).toHaveCount(4);
    /** In widths of one character, from where the code's column starts: where each line's text
     * begins, and where its second row does. And where the column starts, from the line's. */
    const seen = await lines.evaluateAll((all) =>
      all.map((line) => {
        const text = line.lastElementChild!;
        const node = [...text.childNodes].find(
          (n) => n.nodeType === Node.TEXT_NODE && n.textContent,
        )!;
        const box = (i: number) => {
          const range = document.createRange();
          range.setStart(node, i);
          range.setEnd(node, i + 1);
          return range.getBoundingClientRect();
        };
        const words = node.textContent!,
          begins = words.search(/\S/),
          first = box(begins);
        let i = begins;
        while (box(i).top < first.bottom - 1 || !/\S/.test(words[i]!)) i++;
        const column = text.getBoundingClientRect().left,
          ch = first.width;
        return {
          column: column - line.getBoundingClientRect().left,
          begins: Math.round((first.left - column) / ch),
          wraps: Math.round((box(i).left - column) / ch),
        };
      }),
    );
    // Two tabs, then four spaces, each wrapped rest further in than its line.
    const tab = size.touch ? 2 : 4;
    for (const at of [0, 2]) {
      expect(seen[at]).toMatchObject({
        begins: 2 * tab,
        wraps: size.touch ? 6 : 12,
      });
      expect(seen[at + 1]).toMatchObject({ begins: 4, wraps: 6 });
    }
    // Columns for one digit are narrower than those for four.
    expect(seen[0]!.column).toBeLessThan(seen[2]!.column);
  });
}

test("a step's row ends with what it did, told by what it carries", async ({
  page,
}) => {
  const file = (path: string, added: number, removed: number) => ({
    path,
    op: "modify" as const,
    added,
    removed,
  });
  const plan = [
    { title: "Read the test", status: "done" },
    { title: "Fix the race", status: "in_progress" },
    { title: "Run it 50 times", status: "pending" },
    { title: "Rewrite it all", status: "dropped" },
    { title: "Ship it", status: "blocked" },
  ];
  const steps = [
    // Two files: the sums.
    {
      name: "apply_patch",
      diff: { files: [file("a", 3, 1), file("b", 2, 0)] },
    },
    // Only a result carries the change: a new file.
    { name: "Write", result: { diff: { files: [file("c", 120, 0)] } } },
    { name: "TodoWrite", plan },
    { name: "Bash", result: { lines: 1 } },
    { name: "Bash", result: { lines: 0 } },
    { name: "Bash", result: { lines: 2 } },
    { name: "Edit", diff: { files: [file("a", 1, 1)] }, status: "error" },
  ];
  const events = steps.flatMap(({ name, diff, plan, result, status }, i) => [
    {
      kind: "call",
      id: `${3 * i}:0`,
      callId: `c${i}`,
      tool: "other",
      name,
      // As the hub titles a to-do call: with nothing.
      title: plan ? "" : "step",
      ...(diff ? { diff } : {}),
      ...(plan ? { plan } : {}),
    },
    {
      kind: "result",
      id: `${3 * i + 1}:0`,
      callId: `c${i}`,
      status: status ?? "ok",
      lines: 1,
      text: "ok",
      ...result,
    },
    { kind: "text", id: `${3 * i + 2}:0`, text: "ok" },
  ]) as TranscriptEvent[];
  await page.route("**/fixtures/claude.json", (r) =>
    r.fulfill({ json: { ...claude, events } }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await unfold(page);
  const rows = page.locator(".tool-toggle");
  await expect(rows).toHaveText([
    /^\s*apply_patch\s*step\s*\+5 −1\s*$/,
    /^\s*Write\s*step\s*\+120\s*$/,
    /^\s*To do\s*Fix the race\s*1 of 4 done\s*$/,
    /^\s*Bash\s*step\s*$/,
    /^\s*Bash\s*step\s*$/,
    /^\s*Bash\s*step\s*2 lines\s*$/,
    /^\s*Edit\s*step\s*failed\s*$/,
  ]);
  // The list is what was asked: the tool's reply that it took it says nothing.
  await rows.nth(2).click();
  await expect(page.getByTestId("tool-body").nth(2)).toHaveText(
    /^\s*✓ Read the test\s+done\s+→ Fix the race\s+in progress\s+○ Run it 50 times\s+pending\s+○ Rewrite it all dropped\s+○ Ship it blocked\s*$/,
    { useInnerText: true },
  );
  // The words are a screen reader's, but where the mark is a pending item's.
  const items = page.getByTestId("tool-body").nth(2).locator("li");
  await expect(items.locator("small:not(.sr-only)")).toHaveText([
    "dropped",
    "blocked",
  ]);
  await expect(items.locator('[aria-hidden="true"]')).toHaveText([
    "✓",
    "→",
    "○",
    "○",
    "○",
  ]);
});

test("a change's row and panel show what was done, where the result says it", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    const change = (lines: string[], at: number) => {
      const added = lines.filter((line) => line[0] === "+").length,
        removed = lines.filter((line) => line[0] === "-").length;
      return {
        files: [
          {
            path: "a.go",
            op: "modify" as const,
            added,
            removed,
            hunks: [
              {
                old: [at, at && removed] as [number, number],
                new: [at, at && added] as [number, number],
                lines,
              },
            ],
          },
        ],
      };
    };
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "call",
        callId: "c1",
        name: "Edit",
        tool: "edit",
        title: "a.go",
        path: "a.go",
        // Asked for once, with every match to be replaced: where isn't known.
        diff: change(["-one", "+two"], 0),
      },
      {
        id: "901:0",
        kind: "result",
        callId: "c1",
        status: "ok",
        lines: 1,
        text: "ok",
        diff: change(["-one", "-one", "-one", "+two", "+two", "+two"], 7),
      },
    ]);
  });
  const row = page.getByTestId("tool-toggle").last();
  await expect(row).toHaveText(/\+3 −3/);
  await row.click();
  await expect(page.locator(".dl.a")).toHaveCount(3);
  await expect(page.getByTestId("diff")).toHaveCount(1);
});

test("of a change's or a to-do list's one-line reply, only the tool's word that it took it is left out", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  const taken = [
    "ok",
    "The file /w/a.go has been updated successfully.",
    "The file /w/a.go has been updated. All occurrences were successfully replaced.",
    "File created successfully at: /w/a.go (file state is current in your context — no need to Read it back)",
    "The file /w/a.go has been updated successfully. (file state is current in your context — no need to Read it back)",
    "Plan updated",
    "Todos have been modified successfully. Ensure that you continue to use the todo list to track your progress. Please proceed with the current tasks if applicable",
  ];
  const said = [
    "warning: CRLF will be replaced by LF in a.go",
    "The file /w/a.go has been updated successfully. (note: it had been changed on disk)",
    "The file /w/a.go has been updated successfully. (file state is current but the formatter failed)",
    ".",
    "invalid status",
  ];
  await page.evaluate(
    ({ replies }) => {
      window.__mockHub!.appendEvents(
        "box:host",
        "claude/a-2-idle",
        replies.flatMap((text, i) => [
          {
            id: `${900 + 3 * i}:0`,
            kind: "call" as const,
            callId: `c${i}`,
            name: "Edit",
            tool: "edit" as const,
            title: "a.go",
            ...(text === "invalid status"
              ? {
                  plan: [{ title: "Run it", status: "pending" as const }],
                }
              : {
                  path: "/w/a.go",
                  diff: {
                    files: [
                      {
                        path: "/w/a.go",
                        op: "modify" as const,
                        added: 1,
                        removed: 0,
                      },
                    ],
                  },
                }),
          },
          {
            id: `${901 + 3 * i}:0`,
            kind: "result" as const,
            callId: `c${i}`,
            status: "ok" as const,
            lines: 1,
            text,
          },
          // Words between them, or the rows are folded into one.
          { id: `${902 + 3 * i}:0`, kind: "text" as const, text: "Next." },
        ]),
      );
    },
    { replies: [...taken, ...said] },
  );
  await unfold(page);
  const rows = page.getByTestId("tool-toggle");
  await expect(rows).toHaveCount(taken.length + said.length);
  for (const row of await rows.all()) await row.click();
  await expect(page.locator(".tool-result:visible pre")).toHaveText(said);
});

test("an opened search shows its query with the spaces it ran with", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    const search = {
      kind: "call" as const,
      name: "Grep",
      tool: "search" as const,
      // As the hub titles it: on one line.
      title: "func main",
      query: "func  main",
    };
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      { ...search, id: "900:0", callId: "c1" },
      { id: "901:0", kind: "text", text: "And in one folder." },
      { ...search, id: "902:0", callId: "c2", path: "/w/cmd" },
    ]);
  });
  const bodies = page.getByTestId("tool-body");
  for (const row of await page.getByTestId("tool-toggle").all())
    await row.click();
  for (const i of [0, 1]) {
    await expect(bodies.nth(i)).toContainText("Search: func  main", {
      useInnerText: true,
    });
    // The title says nothing that the query doesn't.
    await expect(bodies.nth(i).locator(".desc")).toHaveCount(0);
  }
});

test("a change that doesn't say where it goes is left unnumbered", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    // As the hub reports a Write before its result: all of the file, at no place.
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "call",
        callId: "c1",
        name: "Write",
        tool: "edit",
        title: "new.txt",
        path: "new.txt",
        diff: {
          files: [
            {
              path: "new.txt",
              op: "write",
              added: 120,
              removed: 0,
              hunks: [
                {
                  old: [0, 0],
                  new: [0, 0],
                  lines: Array.from({ length: 120 }, (_, i) => `+line ${i}`),
                },
              ],
            },
          ],
        },
      },
    ]);
  });
  await page.getByTestId("tool-toggle").click();
  await expect(page.locator(".dl:not(.h)")).toHaveCount(120);
  await expect(page.locator(".dl.h")).toHaveCount(0);
  expect((await page.locator(".dl .n").allTextContents()).join("")).toBe("");
});

test("a command that runs on in the background isn't said to have no output", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "call",
        callId: "c1",
        name: "Bash",
        tool: "exec",
        title: "make serve",
        command: { text: "make serve" },
      },
      // As the hub reports one started in the background.
      {
        id: "901:0",
        kind: "result",
        callId: "c1",
        status: "running",
        lines: 0,
        text: "",
      },
    ]);
  });
  await page.getByTestId("tool-toggle").click();
  await expect(page.getByTestId("tool-body")).toHaveText(
    /^\s*No result so far\.\s*$/,
    { useInnerText: true },
  );
});

test("a change's line that holds a line break leaves the page standing, with all its text", async ({
  page,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "call",
        callId: "c1",
        name: "Edit",
        tool: "edit",
        title: "a.ts",
        path: "a.ts",
        diff: {
          files: [
            {
              path: "a.ts",
              op: "modify",
              added: 2,
              removed: 0,
              hunks: [
                {
                  old: [1, 1],
                  new: [1, 3],
                  lines: ["+one\nreturn true", "+const two = 2", " three"],
                },
              ],
            },
          ],
        },
      },
      { id: "901:0", kind: "text", text: "Done." },
    ]);
  });
  // Drawn also while its row is shut.
  await expect(page.getByText("Done.")).toBeVisible();
  await page.getByTestId("tool-toggle").click();
  await expect(page.locator(".dl:not(.h) .dl-text")).toHaveText(
    ["one\nreturn true", "const two = 2", "three"],
    { useInnerText: true },
  );
  expect(errors).toEqual([]);
});

for (const width of [320, 390, 1150])
  test(`a shut row of a change over many files keeps its path and its sums inside, at ${width} px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 700 });
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await expect(page.getByTestId("transcript")).toBeVisible();
    await page.evaluate(() => {
      const files = Array.from({ length: 12 }, (_, i) => ({
        path: `internal/hub/boxes/adapter/long_name_${i}.go`,
        op: "modify" as const,
        added: 1234,
        removed: 1234,
      }));
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "900:0",
          kind: "call",
          callId: "c1",
          name: "apply_patch",
          tool: "edit",
          title: files[0]!.path,
          path: files[0]!.path,
          diff: { files },
        },
      ]);
    });
    const row = page.getByTestId("tool-toggle");
    await expect(row.locator(".target-others")).toHaveText("and 11 more");
    const box = (await row.boundingBox())!;
    for (const part of [".target", ".target-others", ".chip", ".chev"]) {
      const at = (await row.locator(part).boundingBox())!;
      expect(at.x, part).toBeGreaterThanOrEqual(box.x);
      expect(at.x + at.width, part).toBeLessThanOrEqual(box.x + box.width);
    }
    // Enough of the path to tell the file by.
    expect((await row.locator(".target").boundingBox())!.width).toBeGreaterThan(
      70,
    );
    expect(await row.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
    // Where it all fits, it's one line.
    if (width === 1150) expect(box.height).toBeLessThanOrEqual(44);
  });

test("a step that ended with no output says so, also under what it was asked", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    const call = {
      kind: "call" as const,
      name: "Bash",
      tool: "exec" as const,
      title: "Make the folder",
      command: { text: "mkdir -p out" },
    };
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      { ...call, id: "900:0", callId: "c1" },
      {
        id: "901:0",
        kind: "result",
        callId: "c1",
        status: "ok",
        lines: 0,
        text: "",
      },
      { id: "902:0", kind: "text", text: "And once more." },
      { ...call, id: "903:0", callId: "c2" },
    ]);
  });
  for (const row of await page.getByTestId("tool-toggle").all())
    await row.click();
  const bodies = page.getByTestId("tool-body");
  await expect(bodies.nth(0)).toHaveText(
    /^\s*Make the folder\s*No output\.\s*$/,
    { useInnerText: true },
  );
  // The one still running has no more than what it was asked.
  await expect(bodies.nth(1)).toHaveText(/^\s*Make the folder\s*$/, {
    useInnerText: true,
  });
});

for (const size of sizes) {
  test(`an opened step says what it was asked once, in one panel as wide as the text, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    const script = `set -e\nfor d in web web/lit internal/hub; do\n  echo "$d"\ndone`;
    const hunk = (path: string) => ({
      path,
      op: "modify" as const,
      added: 1,
      removed: 1,
      hunks: [
        {
          old: [1, 1] as [number, number],
          new: [1, 1] as [number, number],
          lines: ["-a", "+b"],
        },
      ],
    });
    const call = (id: number, rest: object) => ({
      kind: "call",
      id: `${3 * id}:0`,
      callId: `c${id}`,
      name: "Bash",
      tool: "exec",
      title: script.split("\n").join(" "),
      command: { text: script },
      ...rest,
    });
    const reply = (id: number, rest: object) => ({
      kind: "result",
      id: `${3 * id + 1}:0`,
      callId: `c${id}`,
      status: "ok",
      lines: 1,
      text: "ok",
      ...rest,
    });
    const edit = (path: string, files: string[]) => ({
      name: "Edit",
      tool: "edit",
      title: path,
      path,
      command: undefined,
      diff: { files: files.map(hunk) },
    });
    const long = `web/lit/${"deep/".repeat(30)}a.ts`;
    const events = [
      { kind: "text", id: "0:0", text: "Looking." },
      call(1, {}),
      reply(1, { lines: 3, text: "web\nweb/lit\ninternal/hub" }),
      call(2, edit("web/a.ts", ["web/a.ts"])),
      reply(2, {}),
      call(3, edit(long, [long, "web/b.ts"])),
      reply(3, {}),
      call(4, edit("web/c.ts", ["web/c.ts"])),
      reply(4, { status: "error", text: "String to replace not found." }),
      call(5, {}),
      reply(5, { lines: 0, text: "" }),
      call(6, {}),
    ] as TranscriptEvent[];
    await page.route("**/fixtures/claude.json", (r) =>
      r.fulfill({ json: { ...claude, events } }),
    );
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
    // Three or more steps in a row fold: opened first.
    await page.locator(".step--summary").click();
    const steps = page.locator(".tool-step");
    await expect(steps).toHaveCount(6);
    const row = (i: number) => steps.nth(i).getByTestId("tool-toggle");
    const body = (i: number) => steps.nth(i).getByTestId("tool-body");

    // Of two files a shut row names one, however long its path, and says there's another.
    const others = row(2).locator(".target-others");
    await expect(others).toHaveText("and 1 more");
    await expect(others).toBeInViewport({ ratio: 1 });
    await expect(row(1).locator(".target-others")).toHaveCount(0);
    const name = (await row(2).locator(".target").boundingBox())!;
    const said = (await others.boundingBox())!;
    const sums = (await row(2).locator(".chip").boundingBox())!;
    expect(said.x).toBeGreaterThanOrEqual(name.x + name.width);
    expect(sums.x).toBeGreaterThanOrEqual(said.x + said.width);

    const before = (await row(0).boundingBox())!;
    await row(0).click();
    // The row has all the command's lines, and nothing below says it again.
    await expect(row(0).locator(".target")).toHaveText(script, {
      useInnerText: true,
    });
    await expect(body(0)).toHaveText(/^\s*web\s*web\/lit\s*internal\/hub\s*$/, {
      useInnerText: true,
    });
    const after = (await row(0).boundingBox())!;
    expect([after.x, after.y]).toEqual([before.x, before.y]);
    // One panel from the column's left edge to its right.
    const column = (await page
      .locator('[data-kind="text"]')
      .first()
      .boundingBox())!;
    const panel = (await body(0).boundingBox())!;
    expect([panel.x, panel.x + panel.width]).toEqual([
      column.x,
      column.x + column.width,
    ]);
    // Words selected in the row stay selected, and the row open.
    const target = (await row(0).locator(".target").boundingBox())!;
    await page.mouse.move(target.x + 1, target.y + 8);
    await page.mouse.down();
    await page.mouse.move(target.x + 40, target.y + 8, { steps: 4 });
    await page.mouse.up();
    expect(await page.evaluate(() => String(getSelection()))).toBe("set -e");
    await expect(row(0)).toHaveAttribute("aria-expanded", "true");
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await row(0).click();
    await expect(row(0)).toHaveAttribute("aria-expanded", "false");

    // One file is named in the row, two are each named above their lines.
    for (const i of [1, 2, 3, 4, 5]) await row(i).click();
    await expect(body(1).locator(".diff-file")).toHaveCount(0);
    await expect(body(1).locator(".tool-result")).toBeHidden();
    await expect(body(2).locator(".diff-file")).toHaveCount(2);
    // The opened row's long path wraps after a "/", never inside a name, and is copied as it is.
    expect(
      await row(2)
        .locator(".target")
        .evaluate((el) => {
          const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
          const split: string[] = [];
          for (let node = walk.nextNode(); node; node = walk.nextNode()) {
            if (!node.textContent!.trim()) continue;
            const range = document.createRange();
            range.selectNodeContents(node);
            if (range.getClientRects().length > 1)
              split.push(node.textContent!);
          }
          getSelection()!.selectAllChildren(el.querySelector("bdi")!);
          const copied = String(getSelection());
          getSelection()!.removeAllRanges();
          return { split, copied };
        }),
    ).toEqual({ split: [], copied: long });
    await expect(others).toHaveCount(0);
    await expect(body(3)).toContainText("String to replace not found.");
    await expect(body(4)).toHaveText(/^\s*No output\.\s*$/, {
      useInnerText: true,
    });
    await expect(body(5)).toHaveText(/^\s*No result so far\.\s*$/);
    // No line under the opened group: its rows stand like any others.
    await expect(page.locator(".step--summary")).toHaveCSS(
      "border-bottom-width",
      "0px",
    );
  });
}
