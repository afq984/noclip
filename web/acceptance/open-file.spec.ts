import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";
import { unfold } from "../shared/folded.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// "Open file" in an opened Read, Edit or Write step of a host agent.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const root = "/home/jo/website";
const at = 1794016800000;
const lines = Array.from({ length: 200 }, (_, i) => `line ${i + 1}`);

const transcript = (page: Page) => page.getByTestId("transcript");
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const button = (page: Page) =>
  transcript(page).getByRole("button", { name: "Open file" });
/** Also the ones that are folded away, which have no role to be found by. */
const anyButton = (page: Page) => transcript(page).getByTestId("open-file");
const row = (page: Page, name: string) =>
  transcript(page).getByTestId("tool-toggle").filter({ hasText: name });

type Call = Partial<Extract<TranscriptEvent, { kind: "call" }>>;
const call = (n: number, more: Call): TranscriptEvent => ({
  id: `${900 + n}:0`,
  kind: "call",
  callId: `c${n}`,
  tool: "read",
  name: "Read",
  title: "main.go",
  path: `${root}/main.go`,
  ts: new Date(at).toISOString(),
  ...more,
});
const result = (n: number, ts = at + 1000): TranscriptEvent => ({
  id: `${950 + n}:0`,
  kind: "result",
  callId: `c${n}`,
  status: "ok",
  lines: 1,
  text: "done",
  ts: new Date(ts).toISOString(),
});
/** Words between two steps: steps that follow one another are folded into one row. */
const word = (n: number): TranscriptEvent => ({
  id: `${975 + n}:0`,
  kind: "text",
  text: "And then:",
  ts: new Date(at).toISOString(),
});
/** Each step followed by words, in the order given. */
const apart = (steps: TranscriptEvent[][]) =>
  steps.flatMap((step, i) => [
    ...step.map((event, j) => ({
      ...event,
      id: `${900 + i * 3 + j}:0` as const,
    })),
    { ...word(i), id: `${900 + i * 3 + 2}:0` as const },
  ]);
const append = (page: Page, events: TranscriptEvent[]) =>
  page.evaluate(
    (events) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events),
    events,
  );
const give = (page: Page, path: string, modified = at) =>
  page.evaluate(
    ({ path, body, modified }) =>
      window.__mockHub!.setFile(
        path,
        { kind: "text", size: body.length, modified, data: btoa(body) },
        "/v1/file?t=one",
      ),
    { path, body: lines.join("\n") + "\n", modified },
  );

async function open(page: Page) {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(transcript(page)).toBeVisible();
}

test("a Read opens at the line it began at, and the row still opens the step", async ({
  page,
}) => {
  await open(page);
  await give(page, `${root}/main.go`);
  await append(page, [call(1, { line: 120, range: [120, 170] }), result(1)]);
  await expect(button(page)).toBeHidden();
  await row(page, "Read").click();
  await button(page).click();
  await expect(view(page).locator("#L120")).toHaveClass(/selected/);
  await expect(view(page).locator("#L120")).toBeInViewport();
  await expect(view(page).locator(".file-line--selected")).toHaveCount(1);
  await expect(view(page)).not.toContainText("Changed since");
  await page.getByRole("button", { name: "Close file" }).click();
  await expect(button(page)).toBeFocused();
});

test("a Read that only says where it starts opens there", async ({ page }) => {
  await open(page);
  await give(page, `${root}/main.go`);
  await append(page, [call(1, { line: 120 }), result(1)]);
  await row(page, "Read").click();
  await button(page).click();
  await expect(view(page).locator("#L120")).toHaveClass(/selected/);
});

test("a Read from the top, an Edit and a Write open the file", async ({
  page,
}) => {
  await open(page);
  await give(page, `${root}/main.go`);
  await append(
    page,
    apart([
      [call(1, { line: 1, range: [1, 50] }), result(1)],
      [call(2, { tool: "edit", name: "Edit" }), result(2)],
      [call(3, { tool: "edit", name: "Write" }), result(3)],
    ]),
  );
  await unfold(page);
  for (const name of ["Read", "Edit", "Write"]) {
    await row(page, name).click();
    await button(page).click();
    await expect(view(page)).toContainText("line 3");
    await expect(view(page).locator(".file-line--selected")).toHaveCount(0);
    await page.getByRole("button", { name: "Close file" }).click();
    await row(page, name).click();
  }
});

test("a file changed after the step says so", async ({ page }) => {
  await open(page);
  await give(page, `${root}/main.go`, at + 60_000);
  await append(page, [call(1, { line: 120, range: [120, 170] }), result(1)]);
  await row(page, "Read").click();
  await button(page).click();
  await expect(view(page)).toContainText("Changed since this step");
});

test("a line past the end of the file is said of the step", async ({
  page,
}) => {
  await open(page);
  await give(page, `${root}/main.go`);
  await append(page, [call(1, { line: 900, range: [900, 950] }), result(1)]);
  await row(page, "Read").click();
  await button(page).click();
  await expect(view(page)).toContainText("changed since this step.");
});

test("other steps, and a path that isn't whole, have no such button", async ({
  page,
}) => {
  await open(page);
  await append(
    page,
    apart([
      [
        call(1, {
          tool: "exec",
          name: "Bash",
          path: undefined as never,
          command: { text: "ls" },
        }),
        result(1),
      ],
      [call(2, { path: "main.go" }), result(2)],
      [call(3, { tool: "delete", name: "Delete" }), result(3)],
    ]),
  );
  await unfold(page);
  for (const name of ["Bash", "Read", "Delete"]) await row(page, name).click();
  await expect(transcript(page).getByTestId("tool-body").last()).toBeVisible();
  await expect(anyButton(page)).toHaveCount(0);
});

test("a terminal agent's step has no such button", async ({ page }) => {
  await page.goto("/a/local/claude?mock=1");
  await expect(transcript(page)).toBeVisible();
  // Its path is whole, and it's still not this computer's host agent.
  await page.evaluate(
    (event) =>
      window.__mockHub!.appendEvents("local", "claude/fixture", [event]),
    call(1, {}),
  );
  const read = row(page, "main.go").last();
  // Folded with the steps before it, or not.
  await read.dispatchEvent("click");
  await expect(read).toHaveAttribute("aria-expanded", "true");
  await expect(anyButton(page)).toHaveCount(0);
});

test("on a phone its button has no more room than it is high", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
  });
  await open(page);
  await append(page, [
    call(1, { line: 1, range: [1, 50] }),
    { ...result(1), lines: 2, text: "one\ntwo" } as TranscriptEvent,
  ]);
  await row(page, "Read").click();
  const room = (await page.locator(".step-files").boundingBox())!;
  const press = (await button(page).boundingBox())!;
  expect([room.height, press.height]).toEqual([44, 44]);
});
