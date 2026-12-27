import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Stop for a box's agent: it takes Send's place while a turn is open and nothing is typed
// (tasks/first-day-ux.md, point 1).

const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const stop = (page: Page) => page.getByTestId("composer-stop");
const hint = (page: Page) => page.locator("#composer-hint");
const sends = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => ({
      kind: s.request.kind,
      aim: s.request.kind === "interrupt" ? s.request.aim : undefined,
    })),
  );
const fail = (
  page: Page,
  how: "busy" | "unacknowledged" | "harness_refused" | "turn_ending",
) => page.evaluate((how) => window.__mockHub!.failNextBox(how), how);

/** Opens the one agent of a mock box scenario, the clock held. */
async function open(page: Page, scenario: string) {
  await page.clock.install();
  await page.goto(
    `/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-${scenario}`,
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
}

for (const [what, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test(`Stop stands where Send does, on ${what}`, async ({ page }) => {
    await page.setViewportSize(viewport);
    await open(page, "working");
    await expect(stop(page)).toHaveAccessibleName("Stop");
    await expect(send(page)).toHaveCount(0);
    const place = await stop(page).boundingBox();
    await field(page).fill("Then the README.");
    await expect(send(page)).toHaveAccessibleName("Queue");
    await expect(stop(page)).toHaveCount(0);
    expect(await send(page).boundingBox()).toEqual(place);
    await field(page).fill("");
    await expect(stop(page)).toBeVisible();
    await page.clock.runFor(700);
    await fail(page, "unacknowledged");
    await stop(page).click();
    await expect(hint(page)).toHaveText("Stopping…");
    expect(await stop(page).boundingBox()).toEqual(place);
  });

test("Stop interrupts the open turn once, and is offered again without an answer", async ({
  page,
}) => {
  await open(page, "working");
  await expect(stop(page)).toBeVisible();
  // It has only just appeared.
  await stop(page).click();
  expect(await sends(page)).toEqual([]);

  await page.clock.runFor(700);
  await fail(page, "unacknowledged");
  await stop(page).click();
  await expect(hint(page)).toHaveText("Stopping…");
  await expect(stop(page)).toHaveAttribute("aria-disabled", "true");
  await stop(page).click({ force: true });
  const interrupt = {
    kind: "interrupt",
    aim: { run: expect.any(String), turn: "t-scenario" },
  };
  expect(await sends(page)).toEqual([interrupt]);

  await page.clock.runFor(31_000);
  await expect(hint(page)).toHaveText("Stop isn’t confirmed. Try again.");
  await expect(page.locator(".composer [role=status]")).toHaveText(
    "Stop isn’t confirmed. Try again.",
  );
  expect(await sends(page)).toEqual([interrupt]);
  await stop(page).click();
  // This one the mock's agent takes: the turn ends, and Send is back.
  await expect(send(page)).toBeDisabled();
  await expect(stop(page)).toHaveCount(0);
  await expect(page.getByText("Stop isn’t confirmed")).toHaveCount(0);
  expect(await sends(page)).toEqual([interrupt, interrupt]);
});

// Refused before the hub saved it, and by the harness after.
for (const how of ["busy", "harness_refused"] as const)
  test(`a refused Stop is offered again at once: ${how}`, async ({ page }) => {
    await open(page, "working");
    await expect(stop(page)).toBeVisible();
    await page.clock.runFor(700);
    await fail(page, how);
    await stop(page).click();
    await expect(hint(page)).toHaveText("Couldn’t stop it. Try again.");
    await expect(stop(page)).not.toHaveAttribute("aria-disabled", "true");
    await stop(page).click();
    await expect(stop(page)).toHaveCount(0);
  });

test("a double tap on Send doesn't stop the agent", async ({ page }) => {
  await open(page, "background");
  await field(page).fill("Check the links too.");
  const place = (await send(page).boundingBox())!;
  const tap = () =>
    page.mouse.click(place.x + place.width / 2, place.y + place.height / 2);
  // From here the page's time passes only as told: the second tap comes 550 ms after the first
  // however slow this computer is, past what press-guard.ts holds back and within Stop's 600.
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 100));
  await tap();
  await page.clock.runFor(50);
  // The message opened a turn, and Stop stands where Send was.
  await expect(stop(page)).toBeVisible();
  await page.clock.runFor(500);
  await tap();
  expect((await sends(page)).map((s) => s.kind)).toEqual(["text"]);
});

test("Stop is described by nothing, and its words are read out as they change", async ({
  page,
}) => {
  await open(page, "working");
  // Nothing beside it: how Send goes comes with the first letter.
  await expect(hint(page)).toHaveCount(0);
  await field(page).fill("a");
  await expect(hint(page)).toContainText("without interrupting");
  await field(page).fill("");
  await expect(hint(page)).toHaveCount(0);
  await expect(stop(page)).not.toHaveAttribute("aria-describedby");
  const said = page.locator(".composer [role=status]");
  await expect(said).toHaveText("");
  const region = await said.elementHandle();
  await page.clock.runFor(700);
  await fail(page, "unacknowledged");
  await stop(page).click();
  await expect(said).toHaveText("Stopping…");
  // The same element as before the press.
  expect(await region!.evaluate((e) => e.textContent)).toBe("Stopping…");
  await expect(stop(page)).not.toHaveAttribute("aria-describedby");
});

for (const [what, touch] of [
  ["a desk", false],
  ["a phone", true],
] as const)
  test.describe(what, () => {
    test.use({
      viewport: touch
        ? { width: 390, height: 844 }
        : { width: 1280, height: 800 },
      hasTouch: touch,
      isMobile: touch,
    });
    // By the turn's end, and by the connection's.
    for (const how of ["ends", "drops"] as const)
      test(`focus stays in the composer when the turn ${how} under Stop, on ${what}`, async ({
        page,
      }) => {
        await open(page, "working");
        await expect(stop(page)).toBeVisible();
        await page.clock.runFor(700);
        await stop(page).focus();
        if (how === "ends") await page.keyboard.press("Enter");
        else await page.evaluate(() => window.__mockHub!.online(false));
        await expect(page.locator(".composer .send")).toBeDisabled();
        // On a phone it's the card, which has a name to be read out.
        const held = touch
          ? page.getByRole("form", { name: "Message a-scenario" })
          : field(page);
        await expect(held).toBeFocused();
      });
  });

test("no Stop where nothing can be sent", async ({ page }) => {
  await open(page, "suspended");
  await expect(send(page)).toBeDisabled();
  await expect(stop(page)).toHaveCount(0);
});

test("a turn that was already ending is no error", async ({ page }) => {
  await open(page, "working");
  await expect(stop(page)).toBeVisible();
  await page.clock.runFor(700);
  await fail(page, "turn_ending");
  await stop(page).click();
  await expect(hint(page)).toHaveText("Stopping…");
  await page.clock.runFor(1000);
  await expect(hint(page)).toHaveText("Stopping…");
  await expect(page.getByText("Couldn’t stop it")).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { turn: "" }),
  );
  await expect(stop(page)).toHaveCount(0);
});

// Both keep the turn, and the hub refuses an Interrupt of either.
for (const [what, driver] of [
  ["suspended", { state: "live", reason: "session_moved" }],
  ["stopping", { state: "stopping" }],
] as const)
  test(`no Stop for an agent that is ${what}`, async ({ page }) => {
    await open(page, "working");
    await expect(stop(page)).toBeVisible();
    await page.evaluate(
      (driver) =>
        window.__mockHub!.boxScene("a-scenario", {
          driver: { ...driver, run: "j-scenario" },
        }),
      driver,
    );
    await expect(stop(page)).toHaveCount(0);
    await expect(send(page)).toBeDisabled();
  });
