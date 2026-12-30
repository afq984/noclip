import { expect, test } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

test("the virtual transcript spacer reserves height under the hub policy", async ({
  page,
}) => {
  const response = await page.goto(
    "/a/box:host/a-2-idle?mock=1&scenario=host-long",
  );
  expect(response?.headers()["content-security-policy"]).toContain(
    "style-src 'self'",
  );
  const log = page.getByTestId("transcript");
  await expect(log).toHaveAttribute("data-event-count", "2000");
  await expect
    .poll(() =>
      log
        .locator(".col > [aria-hidden=true]")
        .first()
        .evaluate((spacer) => spacer.getBoundingClientRect().height),
    )
    .toBeGreaterThan(0);
});

test("terminal zoom changes rendered font size under the hub policy", async ({
  page,
}) => {
  await page.goto("/a/devbox/permission?mock=1&view=screen");
  await expect(page.getByTestId("screen-run").first()).toContainText("Bash");
  const screen = page.getByTestId("screen");
  const fontSize = () =>
    screen.evaluate((el) => parseFloat(getComputedStyle(el).fontSize));
  const initial = await fontSize();
  await page.getByRole("button", { name: "Larger terminal text" }).click();
  await expect.poll(fontSize).toBeGreaterThan(initial);
});

test("Markdown table alignment applies on the first render under the hub policy", async ({
  page,
}) => {
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: {
        ...claude,
        events: [
          { id: "0:0", kind: "user", source: "prompt", text: "Show the table" },
          {
            id: "100:0",
            kind: "text",
            text: "| Left | Center | Right |\n| :--- | :---: | ---: |\n| L | C | R |",
          },
        ],
      },
    }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const table = page.getByRole("table");
  for (const [index, align] of ["left", "center", "right"].entries()) {
    await expect(table.getByRole("columnheader").nth(index)).toHaveCSS(
      "text-align",
      align,
    );
    await expect(table.getByRole("cell").nth(index)).toHaveCSS(
      "text-align",
      align,
    );
  }
});
