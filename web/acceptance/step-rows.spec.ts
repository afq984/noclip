import { expect, test } from "../shared/browser-test.ts";
import type { Locator, Page } from "../shared/browser-test.ts";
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
    await page.goto("/a/local/claude?mock=1&scenario=long");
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
    await page.goto("/a/local/claude?mock=1");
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
    ["error", 2, "✕ exit 2"],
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
  await page.goto("/a/local/claude?mock=1");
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
  await page.goto("/a/local/claude?mock=1");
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
    await page.goto("/a/local/claude?mock=1");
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
    const said = (await page
      .locator("hub-transcript [role=status]")
      .first()
      .boundingBox())!;
    const field = (await page.locator(".composer").boundingBox())!;
    expect(said.x).toBeCloseTo(field.x, 0);
  });

  test(`Text fades at the edges, and what's there can still be pressed, ${size.name}`, async ({
    newPage,
  }) => {
    const page = await opened(newPage, size);
    await page.goto("/a/local/claude?mock=1&scenario=long");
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
      title: "step",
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
  await page.goto("/a/local/claude?mock=1");
  const rows = page.locator(".tool-toggle");
  await expect(rows).toHaveText([
    /^\s*apply_patch\s*step\s*\+5 −1\s*$/,
    /^\s*Write\s*step\s*\+120\s*$/,
    /^\s*To do\s*Fix the race\s*1 of 3 done\s*$/,
    /^\s*Bash\s*step\s*$/,
    /^\s*Bash\s*step\s*$/,
    /^\s*Bash\s*step\s*2 lines\s*$/,
    /^\s*Edit\s*step\s*failed\s*$/,
  ]);
});
