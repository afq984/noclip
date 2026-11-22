import { test, expect } from "../shared/browser-test.ts";
import agents from "../shared/fixtures/agents.json" with { type: "json" };

test("managed section folds, counts working agents and stays out of attention", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/?mock=1");
  const group = page.getByTestId("managed-group");
  const heading = group.getByRole("button", { name: "Managed" });
  await expect(heading).toHaveAttribute("aria-expanded", "false");
  await expect(group.locator(".count")).toHaveText("· 2");
  await expect(group.locator(".note")).toHaveText("1 working");
  await expect(group.getByTestId("agent-row")).toHaveCount(2);
  await expect(group.getByTestId("agent-row").first()).toBeHidden();
  await expect(
    page.getByTestId("needs-you").getByTestId("agent-row"),
  ).toHaveCount(3);
  await expect(
    page.getByTestId("machine-group").locator('[data-agent="devbox/worker"]'),
  ).toHaveCount(0);
  await expect(page.locator(".desktop-empty")).toContainText(
    "3 agents need you",
  );
  await page.keyboard.press("Alt+n");
  await expect(page).toHaveURL(/\/a\/devbox\/approval/);
  await page.keyboard.press("Alt+ArrowDown");
  await expect(page).toHaveURL(/\/a\/local\/claude/);
  await page.keyboard.press("Alt+ArrowUp");
  await expect(page).toHaveURL(/\/a\/devbox\/approval/);
  await heading.click();
  await group.locator('[data-agent="devbox/worker"]').click();
  await expect(page.locator(".conv-header .meta")).toContainText(
    "managed by claude",
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const sheet = page.getByRole("dialog", { name: "Conversation", exact: true });
  await expect(sheet.locator(".prompt-row").first()).toBeVisible();
  await sheet
    .getByRole("button", { name: "Mark as mine", exact: true })
    .click();
  await expect(sheet).toBeHidden();
  await expect(page.locator(".conv-header .meta")).not.toContainText("managed");
  await expect(group.locator(".count")).toHaveText("· 1");
  await expect(
    page.getByTestId("needs-you").getByTestId("agent-row"),
  ).toHaveCount(4);
  await expect(
    page.getByTestId("machine-group").locator('[data-agent="devbox/worker"]'),
  ).toHaveCount(1);
  await page.getByRole("button", { name: "More", exact: true }).click();
  await sheet
    .getByRole("button", { name: "Mark as managed", exact: true })
    .click();
  await expect(page.locator(".conv-header .meta")).toContainText("· managed");
  await expect(page.locator(".conv-header .meta")).not.toContainText(
    "managed by",
  );
  await expect(page.locator(".conv-header .managed")).toHaveAttribute(
    "title",
    "Managed",
  );
  await expect(group.locator(".count")).toHaveText("· 2");
  await page.evaluate(() =>
    window.__mockHub!.setStatus("devbox", "worker-working", "idle"),
  );
  await expect(group.locator(".note")).toBeEmpty();
  await page.reload();
  await expect(heading).toHaveAttribute("aria-expanded", "true");
});

for (const width of [390, 1440])
  test(`managed header fits its contents at ${width}px`, async ({ page }) => {
    const label = "Release Coordination Manager";
    const cwd = "/workspace/projects/frontend/conversation-header";
    await page.route("**/fixtures/agents.json", (route) =>
      route.fulfill({
        json: {
          ...agents,
          agents: agents.agents.map((a) => {
            if (a.m === "local" && a.term === "claude") return { ...a, label };
            if (a.m === "devbox" && a.term === "worker") return { ...a, cwd };
            return a;
          }),
        },
      }),
    );
    await page.setViewportSize({ width, height: 844 });
    await page.goto("/a/devbox/worker?mock=1");

    const meta = page.getByTestId("conversation").locator(".meta");
    await expect(meta.locator(":scope > span")).toHaveText([
      "Needs approval",
      `· managed by ${label}`,
      `· devbox · claude · ${cwd}`,
    ]);
    await expect(meta.locator(".managed")).toHaveAttribute(
      "title",
      `Managed by ${label}`,
    );

    const layout = await meta.evaluate((line) => {
      const managed = line.querySelector(".managed")!;
      const by = managed.querySelector(".by")!;
      const where = line.querySelector(".where")!;
      const range = document.createRange();
      range.setStart(managed.firstChild!, 0);
      range.setEnd(managed.firstChild!, "· managed".length);
      const text = range.getBoundingClientRect();
      const box = line.getBoundingClientRect();
      return {
        managedFits: text.left >= box.left && text.right <= box.right,
        lineOverflows: line.scrollWidth > line.clientWidth,
        byTruncates: by.scrollWidth > by.clientWidth,
        byEllipsis: getComputedStyle(by).textOverflow,
        whereTruncates: where.scrollWidth > where.clientWidth,
        whereCollapsed: where.clientWidth === 0,
      };
    });
    expect(layout).toEqual({
      managedFits: true,
      lineOverflows: false,
      byTruncates: width === 390,
      byEllipsis: "ellipsis",
      whereTruncates: width === 390,
      whereCollapsed: width === 390,
    });
  });

test("unmanaged header keeps status and location text", async ({ page }) => {
  await page.goto("/a/local/claude?mock=1");
  const meta = page.getByTestId("conversation").locator(".meta");
  await expect(meta.locator(":scope > span")).toHaveText([
    "Idle",
    "· Local · claude",
  ]);
});

test("managed toggle retains the existing 44px touch target", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  await page.goto("/a/devbox/worker?mock=1");
  await page.getByRole("button", { name: "More", exact: true }).click();
  const button = page.getByRole("button", {
    name: "Mark as mine",
    exact: true,
  });
  const bounds = await button.boundingBox();
  expect(bounds!.height).toBeGreaterThanOrEqual(44);
  expect(bounds!.width).toBeGreaterThanOrEqual(44);
  await button.click();
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Mark as managed", exact: true }),
  ).toBeVisible();
});
