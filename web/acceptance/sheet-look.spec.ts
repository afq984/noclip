import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Sheets with one thing to do look alike (docs/design/ui/design.md, Sheets).

const url = (path: string) => `${path}?mock=1&scenario=box-host-mixed`;
const row = async (page: Page, name: string) => {
  await page.goto(url("/a/box:host/a-2-idle"));
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name, exact: true }).click();
};
const sheets = [
  ["Stop agent", (page: Page) => row(page, "Stop agent…"), "Stop agent"],
  ["Rename agent", (page: Page) => row(page, "Rename"), "Save"],
  [
    "New box",
    async (page: Page) => {
      await page.goto(url("/"));
      await page.getByRole("button", { name: "New box" }).click();
    },
    "Create box",
  ],
] as const;

const accent = (page: Page) =>
  page.evaluate(() => {
    const probe = document.body.appendChild(document.createElement("i"));
    probe.style.color = "var(--accent)";
    const { color } = getComputedStyle(probe);
    probe.remove();
    return color;
  });

test("the other sheets' one button is blue too, and the ticks", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-agent-ended-stopped-box");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  const blue = await accent(page);
  await page.getByRole("button", { name: /^Box .+ actions$/ }).click();
  await expect(
    page
      .getByRole("dialog")
      .getByRole("button", { name: "Start", exact: true }),
  ).toHaveCSS("background-color", blue);
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "New box" }).click();
  const sheet = page.getByRole("dialog", { name: "New box" });
  await expect(sheet.getByRole("button", { name: "Create box" })).not.toHaveCSS(
    "background-color",
    blue,
  );
  await expect(sheet.getByRole("checkbox").first()).toHaveCSS(
    "accent-color",
    blue,
  );
});

for (const [size, viewport] of [
  ["a desk", { width: 1106, height: 723 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  for (const [name, open, act] of sheets)
    test(`the button of "${name}" on ${size}`, async ({ page }) => {
      await page.setViewportSize(viewport);
      await open(page);
      const sheet = page.getByRole("dialog", { name });
      const button = sheet.getByRole("button", { name: act, exact: true });
      await expect(button).toBeVisible();
      // New box's has nothing to make yet; then it's ready, and blue as the others are.
      if (name === "New box") await sheet.getByLabel("Name").fill("work");
      // Not under the pointer that opened the sheet, which would show its hover colour.
      await page.mouse.move(0, 0);
      await expect(button).toHaveCSS("background-color", await accent(page));
      const [left, right, above] = await button.evaluate((el) => {
        const sheet = el.closest(".sheet")!,
          { paddingLeft, borderLeftWidth } = getComputedStyle(sheet),
          edge = parseFloat(paddingLeft) + parseFloat(borderLeftWidth),
          box = sheet.getBoundingClientRect(),
          own = el.getBoundingClientRect(),
          // New box's stands in a foot of its own, which follows the words.
          before = (
            el.previousElementSibling ??
            el.parentElement!.previousElementSibling!
          ).getBoundingClientRect();
        return [
          own.left - box.left - edge,
          box.right - own.right - edge,
          own.top - before.bottom,
        ];
      });
      expect(right).toBeCloseTo(0, 0);
      expect(above).toBeCloseTo(24, 0);
      if (viewport.width < 900) expect(left).toBeCloseTo(0, 0);
      else expect(left).toBeGreaterThan(100);
    });

test("Delete box… is a plain row that starts where the sheet's words do", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-agent-working");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.evaluate(() => {
    const m = document.querySelector("hub-agents")!.model;
    m.boxSupport = { ...m.boxSupport!, delete: true };
  });
  await page.getByRole("button", { name: "Box agent-working actions" }).click();
  const button = page.getByRole("button", { name: "Delete box…" });
  await expect(button).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  await expect(button).toHaveCSS("border-top-color", "rgba(0, 0, 0, 0)");
  const off = await button.evaluate((el) => {
    const words = document.createRange();
    words.selectNodeContents(el);
    const title = el.closest(".sheet")!.querySelector("h2")!;
    return (
      words.getBoundingClientRect().left - title.getBoundingClientRect().left
    );
  });
  expect(off).toBeCloseTo(0, 0);
});

test("a waiting message's clock and a draft's pencil are drawn", async ({
  page,
}) => {
  await page.goto(url("/a/box:host/a-6-working"));
  await expect(page.getByTestId("app-ready")).toBeAttached();
  const field = page.getByTestId("composer-input");
  await field.fill("Also check the importer.");
  await page.getByTestId("composer-send").click();
  const waits = page.locator(".msg-meta", { hasText: "Waiting" });
  await expect(waits.locator(".drawn svg")).toBeVisible();
  await expect(waits).not.toContainText("◷");
  await page.setViewportSize({ width: 1106, height: 723 });
  await field.fill("And");
  const pencil = page.getByLabel("Draft saved").first();
  await expect(pencil.locator("svg")).toBeVisible();
  expect((await pencil.boundingBox())!.width).toBeGreaterThanOrEqual(12);
});

test("New box has each tick beside its name", async ({ page }) => {
  await page.goto(url("/"));
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.evaluate(() =>
    window.__mockHub!.offerHarnesses(
      ["One", "Two"].map((name) => ({
        kind: name.toLowerCase(),
        name,
        agents: true,
        places: ["box"],
        files: true,
      })),
    ),
  );
  await page.getByRole("button", { name: "New box" }).click();
  const row = page.locator(".box-harnesses > .setting-row").first();
  await expect(row).toBeVisible();
  const tick = (await row.locator("input").boundingBox())!;
  const name = (await row.locator("span").boundingBox())!;
  expect(name.x - tick.x - tick.width).toBeLessThan(20);
});

test("on a phone, Settings' buttons stand clear of a row's lines and share a left edge", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(url("/settings"));
  const settings = page.locator("hub-settings");
  await expect(
    settings.getByRole("button", { name: "Reload noclip" }),
  ).toBeVisible();
  await settings.evaluate((el) => {
    const { model } = el as unknown as {
      model: { devices: object[] };
    };
    model.devices = [
      ...model.devices,
      { id: "d9", name: "Work laptop", current: false },
    ];
    (el as unknown as { requestUpdate(): void }).requestUpdate();
  });
  const revoke = settings.getByRole("button", { name: "Revoke" });
  await expect(revoke).toBeVisible();
  const [above, below] = await revoke.evaluate((el) => {
    const own = el.getBoundingClientRect(),
      row = el.parentElement!.getBoundingClientRect();
    return [own.top - row.top, row.bottom - own.bottom];
  });
  expect(above).toBeGreaterThanOrEqual(4);
  expect(below).toBeGreaterThanOrEqual(4);
  const [reload, details] = await settings
    .locator(".set-acts > button")
    .evaluateAll((all) =>
      [all[0]!, all.at(-1)!].map((el) => {
        const words = document.createRange();
        words.selectNodeContents(el);
        return {
          edge: el.getBoundingClientRect().left,
          words: words.getBoundingClientRect().left,
        };
      }),
    );
  expect(details!.words).toBeCloseTo(reload!.edge, 0);
});
