import { test, expect } from "../shared/browser-test.ts";

test("Settings shows available Hold defaults in order and disables them offline", async ({
  page,
}) => {
  await page.goto("/settings?mock=1");
  const settings = page.getByRole("region", { name: "Settings" });
  await expect(settings.getByRole("heading", { level: 2 })).toHaveText([
    "Notifications",
    "Approvals",
    "Display on this device",
    "Saved on this device",
    "Machines",
    "Devices",
  ]);
  const rows = settings.getByRole("checkbox", { name: /^Hold .+ approvals$/ });
  await expect(
    settings.getByText(
      "Held command approvals wait up to 10 minutes for your devices. An agent's own switch, in its ⋯ sheet, overrides this.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toHaveAccessibleName("Hold Claude approvals");
  await expect(rows.nth(1)).toHaveAccessibleName("Hold Codex approvals");
  const claude = settings.getByRole("checkbox", {
    name: "Hold Claude approvals",
  });
  const codex = settings.getByRole("checkbox", {
    name: "Hold Codex approvals",
  });
  await expect(claude).toBeChecked();
  await expect(codex).not.toBeChecked();
  await expect(
    settings.getByText("Claude may show a dialog during the hold."),
  ).toBeVisible();
  await expect(
    settings.getByText("Codex may show a dialog during the hold."),
  ).toHaveCount(0);
  await claude.click();
  await expect(claude).not.toBeChecked();
  await expect(codex).not.toBeChecked();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(claude).toBeDisabled();
  await expect(codex).toBeDisabled();
});

test("an override of an off default stays visible offline and cannot be cleared", async ({
  page,
}) => {
  await page.goto("/settings?mock=1");
  const defaultHold = page.getByRole("checkbox", {
    name: "Hold Claude approvals",
  });
  await defaultHold.click();
  await expect(defaultHold).not.toBeChecked();
  await page.getByRole("button", { name: "Close settings" }).click();
  await page
    .getByTestId("needs-you")
    .locator('[data-testid="agent-row"][data-agent="devbox/permission"]')
    .click();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const hold = page.getByTestId("hold-switch");
  const clear = page.getByTestId("hold-default");
  await hold.click();
  await expect(hold).toHaveAttribute("aria-checked", "true");
  await expect(hold).toContainText("Overrides the Claude default (off).");
  await expect(clear).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(hold).toHaveAttribute("aria-disabled", "true");
  await expect(hold).toContainText("Overrides the Claude default (off).");
  await expect(clear).toBeDisabled();
});

test("the agent switch shows its override and can return to the default", async ({
  page,
}) => {
  await page.goto("/settings?mock=1");
  const defaultHold = page.getByRole("checkbox", {
    name: "Hold Claude approvals",
  });
  await expect(defaultHold).toBeChecked();
  await page.getByRole("button", { name: "Close settings" }).click();
  await page
    .getByTestId("needs-you")
    .locator('[data-testid="agent-row"][data-agent="devbox/permission"]')
    .click();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const hold = page.getByTestId("hold-switch");
  const clear = page.getByTestId("hold-default");
  await expect(hold).toHaveAttribute("aria-checked", "true");
  await expect(clear).toHaveCount(0);
  await hold.click();
  await expect(hold).toHaveAttribute("aria-checked", "false");
  await expect(hold).toContainText("Overrides the Claude default (on).");
  await clear.click();
  await expect(hold).toHaveAttribute("aria-checked", "true");
  await expect(clear).toHaveCount(0);
  await expect(hold).not.toContainText("Overrides the Claude default");
});
