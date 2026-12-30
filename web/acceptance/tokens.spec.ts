import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

/** Opaque sRGB of CSS colours painted in order, as the screen shows them. */
const paint = (page: Page, layers: string[]) =>
  page.evaluate((layers) => {
    const probe = document.createElement("span");
    document.body.append(probe);
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 1;
    const context = canvas.getContext("2d", { willReadFrequently: true })!;
    for (const layer of layers) {
      probe.style.color = layer;
      context.fillStyle = getComputedStyle(probe).color;
      context.fillRect(0, 0, 1, 1);
    }
    probe.remove();
    return [...context.getImageData(0, 0, 1, 1).data.slice(0, 3)];
  }, layers);
const luminance = (rgb: number[]) => {
  const [r, g, b] = rgb.map((v) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
};
const contrast = (a: number[], b: number[]) => {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi! + 0.05) / (lo! + 0.05);
};
const near = (actual: number[], expected: number[]) =>
  expect(
    Math.max(...actual.map((v, i) => Math.abs(v - expected[i]!))),
  ).toBeLessThanOrEqual(1);

// Text on every surface, tinted ones included, keeps 4.5:1 in both themes.
const pairs: [text: string, surface: string[]][] = [
  ["--text", ["--bg-content"]],
  ["--text", ["--bg-content", "--bg-subtle"]],
  ["--text", ["--bg-card", "--bg-selected"]],
  ["--text-muted", ["--bg-content"]],
  ["--text-muted", ["--bg-card"]],
  ["--text-muted", ["--bg-sidebar"]],
  ["--text-muted", ["--bg-content", "--bg-subtle"]],
  ["--text-muted", ["--bg-card", "--bg-selected"]],
  ["--text-muted", ["--bg-card", "--bg-subtle"]],
  ["--text-muted", ["--bg-card", "--bg-hover"]],
  ["--text-muted", ["--bg-content", "--attention-bg"]],
  ["--text-muted", ["--bg-content", "--danger-bg"]],
  ["--text-muted", ["--bg-sidebar", "--bg-row-hover"]],
  ["--text-muted", ["--bg-sidebar", "--bg-row-selected"]],
  ["--attention-text", ["--bg-sidebar", "--bg-row-hover"]],
  ["--attention-text", ["--bg-content", "--attention-bg"]],
  ["--danger", ["--bg-content", "--danger-bg"]],
  ["--accent-text", ["--bg-card", "--bg-selected"]],
  ["--code-keyword", ["--bg-content"]],
  ["--code-string", ["--bg-content"]],
  ["--text", ["--bg-content", "--bg-subtle", "--bg-active"]],
  ["--text", ["--bg-over", "--bg-active"]],
  ["--text-muted", ["--bg-raised"]],
  ["--accent-text", ["--bg-raised"]],
  ["--danger", ["--bg-raised"]],
  ["--on-accent", ["--accent"]],
];
for (const colorScheme of ["light", "dark"] as const)
  test(`text contrast is at least 4.5:1 on every surface, ${colorScheme}`, async ({
    newPage,
  }) => {
    const page = await newPage({ colorScheme });
    await page.goto("/?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    for (const [text, surface] of pairs) {
      const ratio = contrast(
        await paint(page, [...surface.map((s) => `var(${s})`), `var(${text})`]),
        await paint(
          page,
          surface.map((s) => `var(${s})`),
        ),
      );
      expect(ratio, `${text} on ${surface.join(" + ")}`).toBeGreaterThanOrEqual(
        4.5,
      );
    }
  });

test("dark sidebar and error surfaces follow T3 Code", async ({ newPage }) => {
  const page = await newPage({ colorScheme: "dark" });
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  // T3 Code's scoped dark sidebar: black. The open row is lighter than its 7 % of #f1f3f7.
  near(await paint(page, ["var(--bg-sidebar)"]), [0, 0, 0]);
  near(await paint(page, ["#000", "var(--bg-row-selected)"]), [36, 36, 37]);
  // Its dark error: red-500 lifted 10 % toward white, at 16 % over the canvas.
  near(
    await paint(page, ["#000", "var(--danger-bg)"]),
    await paint(page, [
      "#000",
      "color-mix(in srgb, color-mix(in srgb, oklch(63.7% 0.237 25.331) 90%, #fff) 16%, transparent)",
    ]),
  );
});

// Without light-dark() support the light values stand: selection, Send, focus and attention
// keep working whatever the system theme.
for (const colorScheme of ["light", "dark"] as const)
  test(`without light-dark() the app keeps a usable light theme, ${colorScheme}`, async ({
    newPage,
  }) => {
    const page = await newPage({ colorScheme });
    await page.route("**/assets/*.css", async (route) => {
      const response = await route.fetch();
      const css = (await response.text()).replaceAll(
        "light-dark(",
        "no-light-dark(",
      );
      await route.fulfill({ response, body: css });
    });
    await page.goto("/a/devbox/question?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const style = (selector: string, property: string) =>
      page
        .locator(selector)
        .first()
        .evaluate(
          (el, property) => getComputedStyle(el).getPropertyValue(property),
          property,
        );
    near(
      await paint(page, [await style("body", "background-color")]),
      [252, 252, 252],
    );
    await page.getByTestId("ask-option").first().click();
    const chosen = '.opt[aria-checked="true"]';
    near(
      await paint(page, ["#fff", await style(chosen, "background-color")]),
      await paint(page, [
        "#fff",
        "color-mix(in srgb, oklch(0.488 0.217 264) 10%, #fff)",
      ]),
    );
    near(
      await paint(page, [await style(`${chosen} .radio`, "border-top-color")]),
      await paint(page, ["oklch(0.488 0.217 264)"]),
    );
    const send = page.getByTestId("ask-send");
    await expect(send).toBeEnabled();
    const fill = await paint(page, [
      await style("[data-testid=ask-send]", "background-color"),
    ]);
    near(fill, await paint(page, ["oklch(0.488 0.217 264)"]));
    expect(
      contrast(
        fill,
        await paint(page, [await style("[data-testid=ask-send]", "color")]),
      ),
    ).toBeGreaterThanOrEqual(4.5);
    await send.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(send).toBeFocused();
    expect(await style("[data-testid=ask-send]", "outline-style")).toBe(
      "solid",
    );
    near(
      await paint(page, [
        await style("[data-testid=ask-send]", "outline-color"),
      ]),
      fill,
    );
    if (await page.getByTestId("back-agents").isVisible())
      await page.getByTestId("back-agents").click();
    near(
      await paint(page, [await style(".group-h--attention", "color")]),
      await paint(page, ["var(--attention-text)"]),
    );
  });

test("the UI font is the self-hosted Inter, loaded from the app's own assets", async ({
  page,
}) => {
  const fonts: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "font") fonts.push(request.url());
  });
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const loaded = await page.evaluate(async () => {
    await document.fonts.ready;
    return [...document.fonts]
      .filter((f) => f.family.replaceAll('"', "") === "Inter Variable")
      .map((f) => `${f.style} ${f.status}`);
  });
  expect(loaded).toContain("normal loaded");
  expect(
    await page.evaluate(() => getComputedStyle(document.body).fontFamily),
  ).toMatch(/^"Inter Variable"/);
  const origin = new URL(page.url()).origin;
  expect(fonts.length).toBeGreaterThan(0);
  for (const url of fonts) {
    expect(new URL(url).origin).toBe(origin);
    expect(new URL(url).pathname).toMatch(
      /^\/assets\/InterVariable[\w-]*\.woff2$/,
    );
  }
});

test("in the dark a button over text stands out from what is under it", async ({
  newPage,
}) => {
  const page = await newPage({ colorScheme: "dark" });
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-long");
  const log = page.getByTestId("transcript");
  await expect(log).toBeVisible();
  await expect
    .poll(async () => {
      await log.hover();
      await page.mouse.wheel(0, -600);
      return page.getByTestId("jump-latest").count();
    })
    .toBe(1);
  await page.mouse.move(0, 0);
  const ground = await page
    .getByTestId("jump-latest")
    .evaluate((el) => getComputedStyle(el).backgroundColor);
  const button = await paint(page, [ground]);
  for (const under of [["--bg-content"], ["--bg-content", "--bg-subtle"]])
    expect(
      contrast(
        button,
        await paint(
          page,
          under.map((token) => `var(${token})`),
        ),
      ),
    ).toBeGreaterThan(1.2);
});

test("in the dark what stands on a card is lighter than the card, never a hole", async ({
  newPage,
}) => {
  const page = await newPage({ colorScheme: "dark" });
  const ground = (selector: string) =>
    page
      .locator(selector)
      .first()
      .evaluate((el) => getComputedStyle(el).backgroundColor);
  const lighter = async (on: string, card: string) =>
    expect(
      luminance(await paint(page, [await ground(on)])),
      on,
    ).toBeGreaterThan(luminance(await paint(page, [await ground(card)])));
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await page.getByRole("button", { name: "New box" }).click();
  await lighter(".sheet input", ".sheet");
  await lighter(".sheet .btn:not(.btn-quiet, .sheet-close)", ".sheet");
  await page.goto("/a/devbox/permission?mock=1&scenario=exact-bash");
  await lighter(".ask .xs-code", ".ask");
});
