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
    "managed by codex",
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const sheet = page.getByRole("dialog", { name: "Conversation", exact: true });
  await expect(sheet.locator(".prompt-row").first()).toBeVisible();
  const picker = sheet.getByRole("combobox", { name: "Managed by" });
  await picker.selectOption("");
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
  await picker.selectOption("devbox/permission");
  await expect(page.locator(".conv-header .meta")).toContainText(
    "· managed by permission",
  );
  await expect(page.locator(".conv-header .managed")).toHaveAttribute(
    "title",
    "Managed by permission",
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
            if (a.m === "devbox" && a.term === "codex") return { ...a, label };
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
      `· devbox · Claude Code · ${cwd}`,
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
    "· Local · Claude Code",
  ]);
});

for (const width of [360, 1440]) {
  test(`manager picker assigns, clears and recovers from refusal at ${width}px`, async ({
    newPage,
  }, info) => {
    const colorScheme = width === 360 ? "light" : "dark";
    const page = await newPage({
      viewport: { width, height: width === 360 ? 800 : 900 },
      colorScheme,
      ...(width === 360 ? { hasTouch: true, isMobile: true } : {}),
    });
    await page.route("**/fixtures/agents.json", (route) =>
      route.fulfill({
        json: {
          ...agents,
          agents: agents.agents.map((agent) => {
            if (agent.m !== "devbox") return agent;
            switch (agent.term) {
              case "approval":
                return {
                  ...agent,
                  managed: { by: { m: "devbox", term: "worker-working" } },
                };
              case "codex":
                return { ...agent, label: "zeta" };
              case "permission":
                return { ...agent, label: "ALPHA" };
              case "question":
                return { ...agent, stale: true };
              default:
                return agent;
            }
          }),
        },
      }),
    );
    await page.goto("/a/devbox/worker?mock=1");
    const open = () =>
      page.getByRole("button", { name: "More", exact: true }).click();
    const sheet = page.getByRole("dialog", { name: "Conversation" });
    const picker = sheet.getByRole("combobox", { name: "Managed by" });
    const worker = '[data-agent="devbox/worker"]';
    const main = page.getByTestId("machine-group").locator(worker);
    const managed = page.getByTestId("managed-group").locator(worker);
    const meta = page.getByTestId("conversation").locator(".meta");
    await open();
    await expect(picker.locator("option")).toHaveText([
      "Nobody (yours)",
      "ALPHA",
      "zeta",
    ]);
    await expect(picker).toHaveValue("devbox/codex");
    expect((await picker.boundingBox())!.height).toBeGreaterThanOrEqual(
      width === 360 ? 44 : 32,
    );

    await picker.selectOption("");
    await expect(sheet).toBeHidden();
    await expect(main).toHaveCount(1);
    await expect(managed).toHaveCount(0);
    await open();
    await expect(sheet.locator("#manager-explain")).toHaveText(
      "Pick an agent to watch worker. A managed agent leaves Needs you and only pushes chat.",
    );
    await page.evaluate(() =>
      window.__mockHub!.failNextManage("unknown_manager"),
    );
    await picker.selectOption("devbox/permission");
    await expect(sheet.getByTestId("manager-status")).toHaveText(
      "That agent isn't running.",
    );
    await expect(sheet).toBeVisible();
    await expect(picker).toHaveValue("");
    await picker.selectOption("devbox/permission");
    await expect(sheet).toBeHidden();
    await expect(meta).toContainText("· managed by ALPHA");
    await expect(main).toHaveCount(0);
    await expect(managed).toHaveCount(1);
    await open();
    await expect(picker).toHaveValue("devbox/permission");
    await expect(sheet.locator("#manager-explain")).toHaveText(
      "ALPHA watches worker. It stays out of Needs you and only pushes chat. They can message each other.",
    );
    await page.screenshot({
      path: info.outputPath(`manager-picker-${width}-${colorScheme}.png`),
    });
    await page.evaluate(() => window.__mockHub!.online(false));
    await expect(picker).toBeDisabled();
  });

  test(`an away manager's worker is visible in its machine group at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.route("**/fixtures/agents.json", (route) =>
      route.fulfill({
        json: {
          ...agents,
          agents: agents.agents
            .filter((agent) => agent.m !== "devbox" || agent.term !== "codex")
            .map((agent) =>
              agent.term === "worker" && agent.m === "devbox"
                ? { ...agent, managed: { ...agent.managed, away: true } }
                : agent,
            ),
        },
      }),
    );
    await page.goto("/a/devbox/worker?mock=1");
    const worker = '[data-agent="devbox/worker"]';
    await expect(
      page.getByTestId("conversation").locator(".meta"),
    ).toContainText("· manager away");
    await expect(page.getByTestId("machine-group").locator(worker)).toHaveCount(
      1,
    );
    await expect(page.getByTestId("needs-you").locator(worker)).toHaveCount(1);
    await expect(page.getByTestId("managed-group").locator(worker)).toHaveCount(
      0,
    );
    await page.getByRole("button", { name: "More", exact: true }).click();
    const picker = page.getByTestId("manager-select");
    await expect(picker).toHaveValue("devbox/codex");
    await expect(picker.locator("option:checked")).toHaveText("Not running");
    await expect(picker.locator("option:checked")).toBeDisabled();
    await expect(page.locator("#manager-explain")).toHaveText(
      "Its manager isn't running. After a minute away, worker counts as yours again until it's back.",
    );
  });
}
