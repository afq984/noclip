import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// A file's row names it from the agent's folder or from home, and never loses the name
// (tasks/first-day-ux-5.md, 3).

const deep = "a-rather-long-folder-name/".repeat(4);
async function open(page: Page, paths: string[]) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate((paths) => {
    window.__mockHub!.boxScene("a-2-idle", { cwd: "~/website" });
    window.__mockHub!.appendEvents(
      "box:host",
      "claude/a-2-idle",
      paths.map((path, i) => ({
        id: `${900000000 + i}:${0}` as const,
        kind: "call" as const,
        uid: `file-${i}`,
        callId: `file-${i}`,
        name: "Write",
        tool: "edit" as const,
        title: path,
        path,
      })),
    );
  }, paths);
}
const targets = (page: Page) => page.locator(".target--path");

test.use({ viewport: { width: 390, height: 844 } });

test("from the agent's folder, else from home, else whole", async ({
  page,
}) => {
  await open(page, [
    "/home/ann/website/docs/intro.md",
    "/home/ann/.claude/plans/cozy.md",
    "/etc/hosts",
  ]);
  await expect(targets(page)).toHaveText([
    "docs/intro.md",
    "~/.claude/plans/cozy.md",
    "/etc/hosts",
  ]);
});

test("a long path is cut at its start", async ({ page }) => {
  await open(page, [`/home/ann/website/${deep}the-name.md`]);
  const target = targets(page);
  await expect(target).toBeVisible();
  const [cut, start, end] = await target.evaluate((el) => {
    // Beside Lit's own comment nodes.
    const text = [...el.querySelector("bdi")!.childNodes].find(
      (n) => n.nodeType === Node.TEXT_NODE,
    )!;
    const range = document.createRange();
    const x = (from: number, to: number) => {
      range.setStart(text, from);
      range.setEnd(text, to);
      return range.getBoundingClientRect();
    };
    const box = el.getBoundingClientRect();
    const length = text.textContent!.length;
    return [
      el.scrollWidth > el.clientWidth,
      x(0, 1).right <= box.left,
      x(length - 1, length).right <= box.right + 1 &&
        x(length - 1, length).left >= box.left,
    ];
  });
  expect([cut, start, end]).toEqual([true, true, true]);
});
