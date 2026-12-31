import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { LoginCopy } from "../shared/protocol.ts";

// Copying a box's logins again from Host.

declare global {
  interface Window {
    __refuse?: string;
    __copies: {
      harnesses: string[];
      answer(r: Record<string, LoginCopy>): void;
    }[];
  }
}

test.use({
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  isMobile: true,
});

async function open(page: Page, harnesses = ["claude"]) {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-models",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate((harnesses) => {
    window.__mockHub!.patchBox("b-scenario", { label: "work", harnesses });
    const m = document.querySelector("hub-agents")!.model;
    m.boxSupport = { ...m.boxSupport!, copyLogin: true };
    window.__copies = [];
    const ask = m.askRequest.bind(m);
    m.askRequest = (q) => {
      if (q.t !== "box.copyLogin") return ask(q);
      return new Promise((done) =>
        window.__copies.push({
          harnesses: q.harnesses,
          answer: (logins) => done({ t: "ok", re: q.id, logins }),
        }),
      );
    };
  }, harnesses);
}
const answer = (page: Page, r: Record<string, LoginCopy>) =>
  page.evaluate((r) => window.__copies.at(-1)!.answer(r), r);
const sheet = (page: Page) => page.getByRole("dialog");
async function actions(page: Page) {
  await page.getByRole("button", { name: "Back to Agents" }).click();
  await page.getByRole("button", { name: "Box work actions" }).click();
}
/** Two answers stand side by side, equally wide, the one that does it at the right. */
async function beside(page: Page, left: string, right: string) {
  const [a, b] = await Promise.all(
    [left, right].map((name) =>
      sheet(page).getByRole("button", { name, exact: true }).boundingBox(),
    ),
  );
  expect(a!.y).toBe(b!.y);
  expect(a!.width).toBeCloseTo(b!.width, 0);
  expect(a!.x + a!.width).toBeLessThan(b!.x);
}

test("the box's sheet copies its login, and closing it doesn't end the copy", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { loginCopied: { claude: 456 } }),
  );
  await actions(page);
  await sheet(page).getByRole("button", { name: "Copy login again…" }).click();
  await expect(sheet(page)).toContainText("Copy login into box work again?");
  await expect(sheet(page)).toContainText(
    "Your Claude Code login is copied in, if Host has one. Your agents on Host may get logged out.",
  );
  await expect(sheet(page)).toContainText(
    "It replaces the one in the box, if there is one. This helps only if Claude Code still works on Host.",
  );
  await expect(sheet(page).getByRole("checkbox")).toHaveCount(0);
  expect(await page.evaluate(() => window.__copies.length)).toBe(0);
  await sheet(page)
    .getByRole("button", { name: "Copy login", exact: true })
    .click();
  await expect(
    sheet(page).getByRole("button", { name: "Copying…" }),
  ).toBeDisabled();
  await sheet(page).getByRole("button", { name: "Close dialog" }).click();
  await page.getByRole("button", { name: "Box work actions" }).click();
  await sheet(page).getByRole("button", { name: "Copy login again…" }).click();
  await expect(
    sheet(page).getByRole("button", { name: "Copying…" }),
  ).toBeDisabled();
  await answer(page, { claude: "copied" });
  await expect(sheet(page)).toContainText(
    "Claude Code login copied into box work.",
  );
  await expect(sheet(page)).toContainText(
    "Agents in the box use it from their next message.",
  );
  await sheet(page).getByRole("button", { name: "Done" }).click();
  await expect(sheet(page)).toHaveCount(0);
  expect(await page.evaluate(() => window.__copies.length)).toBe(1);
});

test("what didn't work is said, also under the box, and is tried again alone", async ({
  page,
}) => {
  await open(page, ["claude", "codex"]);
  await actions(page);
  await sheet(page).getByRole("button", { name: "Copy logins…" }).click();
  await expect(sheet(page).getByRole("checkbox")).toHaveCount(2);
  // The user picks which: until then there's nothing to copy.
  await expect(
    sheet(page).getByRole("checkbox", { checked: true }),
  ).toHaveCount(0);
  await expect(
    sheet(page).getByRole("button", { name: "Copy login", exact: true }),
  ).toBeDisabled();
  await expect(sheet(page)).toContainText(
    "Choose the logins to copy. Your agents on Host may get logged out.",
  );
  await sheet(page).getByRole("checkbox", { name: "Claude Code" }).check();
  await expect(sheet(page)).toContainText(
    "Your Claude Code login is copied in, if Host has one.",
  );
  await sheet(page).getByRole("checkbox", { name: "Codex" }).check();
  const tick = (await sheet(page).getByRole("checkbox").first().boundingBox())!;
  const name = (await sheet(page)
    .getByText("Claude Code", { exact: true })
    .boundingBox())!;
  expect(name.x - (tick.x + tick.width)).toBeLessThan(32);
  await beside(page, "Cancel", "Copy logins");
  await sheet(page)
    .getByRole("button", { name: "Copy logins", exact: true })
    .click();
  await answer(page, { claude: "copied", codex: "unknown" });
  await beside(page, "Done", "Try again");
  await expect(sheet(page)).toContainText(
    "Claude Code login copied into box work.",
  );
  await expect(sheet(page)).toContainText(
    "Can't tell if the Codex login was copied. Copy it again to be sure.",
  );
  await sheet(page).getByRole("button", { name: "Close dialog" }).click();
  await expect(page.getByTestId("box-group")).toContainText(
    "Can't tell if the Codex login was copied.",
  );
  await page.getByRole("button", { name: "Box work actions" }).click();
  await sheet(page).getByRole("button", { name: "Copy logins…" }).click();
  await sheet(page).getByRole("button", { name: "Try again" }).press("Enter");
  expect(await page.evaluate(() => window.__copies.at(-1)!.harnesses)).toEqual([
    "codex",
  ]);
  for (const [result, words] of [
    ["none", "No Codex login to copy. Log in to Codex on Host first."],
    ["failed", "Couldn't copy the Codex login."],
  ] as const) {
    await answer(page, { codex: result });
    await expect(sheet(page)).toContainText(words);
    await sheet(page).getByRole("button", { name: "Try again" }).press("Enter");
  }
  await answer(page, { codex: "restart" });
  const restart =
    "Nothing was copied. Box work was started before noclip could do this.";
  await expect(sheet(page)).toContainText(restart);
  // It can't work before the box starts again.
  await expect(
    sheet(page).getByRole("button", { name: "Try again" }),
  ).toHaveCount(0);
  await sheet(page).getByRole("button", { name: "Done" }).click();
  await page.getByRole("button", { name: "Box work actions" }).click();
  await sheet(page).getByRole("button", { name: "Copy logins…" }).click();
  for (const name of ["Claude Code", "Codex"])
    await sheet(page).getByRole("checkbox", { name }).check();
  await sheet(page)
    .getByRole("button", { name: "Copy logins", exact: true })
    .click();
  await answer(page, { claude: "restart", codex: "restart" });
  // Once for the box, in the sheet and under its heading.
  await expect(sheet(page).getByText(restart)).toHaveCount(1);
  await expect(page.getByTestId("box-group").getByText(restart)).toHaveCount(1);
  // The old answer goes with the restart it asked for.
  await sheet(page).getByRole("button", { name: "Close dialog" }).click();
  for (const phase of ["stopped", "running"] as const)
    await page.evaluate(
      (phase) => window.__mockHub!.patchBox("b-scenario", { phase }),
      phase,
    );
  await expect(page.getByTestId("box-group").getByText(restart)).toHaveCount(0);
  await page.getByRole("button", { name: "Box work actions" }).click();
  await sheet(page).getByRole("button", { name: "Copy logins…" }).click();
  await expect(sheet(page).getByRole("checkbox")).toHaveCount(2);
});

test("a rejected login is copied from its conversation, and only that one", async ({
  page,
}) => {
  await open(page, ["claude", "codex"]);
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 123,
      loginRejectedSince: 123,
    }),
  );
  const line = page.getByTestId("login-rejected");
  const copied = "If you just copied it, stop the agent and send a message.";
  await expect(line).not.toContainText(copied);
  await line.getByRole("button", { name: "Copy login…" }).click();
  await expect(sheet(page).getByRole("checkbox")).toHaveCount(2);
  await expect(
    sheet(page).getByRole("checkbox", { name: "Claude Code" }),
  ).toBeChecked();
  await expect(
    sheet(page).getByRole("checkbox", { name: "Codex" }),
  ).not.toBeChecked();
  await sheet(page)
    .getByRole("button", { name: "Copy login", exact: true })
    .click();
  expect(await page.evaluate(() => window.__copies.at(-1)!.harnesses)).toEqual([
    "claude",
  ]);
  await answer(page, { claude: "copied" });
  await sheet(page).getByRole("button", { name: "Done" }).click();
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { loginCopied: { claude: 456 } }),
  );
  await expect(page.getByTestId("login-copied")).toContainText(
    /Claude Code login copied at \d\d:\d\d\./,
  );
  await expect(page.getByTestId("login-copied")).toContainText(
    "Send your message again.",
  );
  await expect(line).toHaveCount(0);
  // The copy didn't help the running agent.
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 789,
    }),
  );
  await expect(line).toContainText(copied);
  await expect(
    line.getByRole("button", { name: "Copy login again…" }),
  ).toBeVisible();
});

test("a harness whose agents keep the old login asks for a Stop", async ({
  page,
}) => {
  await open(page);
  const says = (known: { rereadsLogin?: false }) =>
    page.evaluate((known) => {
      const m = document.querySelector("hub-agents")!.model;
      const harnesses = m.boxSupport!.harnesses.map(
        ({ rereadsLogin: _, ...h }) => ({ ...h, ...known }),
      );
      m.boxSupport = { ...m.boxSupport!, harnesses };
    }, known);
  await says({ rereadsLogin: false });
  await page.evaluate(() => {
    window.__mockHub!.patchBox("b-scenario", { loginCopied: { claude: 456 } });
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 123,
      loginRejectedSince: 123,
    });
  });
  await expect(page.getByTestId("login-copied")).toHaveText(
    /^\s*Claude Code login copied at \d\d:\d\d\.\s+Stop the agent and send a message\.\s*$/,
  );
  await actions(page);
  await sheet(page).getByRole("button", { name: "Copy login again…" }).click();
  await sheet(page)
    .getByRole("button", { name: "Copy login", exact: true })
    .click();
  await answer(page, { claude: "copied" });
  await expect(sheet(page)).toContainText(
    "Running agents keep the old login. Stop one and send it a message to use the new one.",
  );
  // An earlier hub doesn't say which.
  await says({});
  await expect(sheet(page)).toContainText(
    "If an agent's login is still rejected, stop the agent and send a message.",
  );
});

test("a stopped box offers it switched off", async ({ page }) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { phase: "stopped" }),
  );
  await actions(page);
  await expect(
    sheet(page).getByRole("button", { name: "Copy login…" }),
  ).toBeDisabled();
  await expect(sheet(page)).toContainText("Start the box to copy logins.");
});

/** The hub gives boxes harnesses, and answers as the test says. */
async function gives(page: Page, box: object) {
  await open(page);
  await page.evaluate((box) => {
    window.__mockHub!.patchBox("b-scenario", box);
    const m = document.querySelector("hub-agents")!.model;
    m.boxSupport = { ...m.boxSupport!, addHarness: true };
    const ask = m.askRequest.bind(m);
    m.askRequest = async (q) => {
      if (q.t !== "box.harnesses.add" && q.t !== "box.harnesses.remove")
        return ask(q);
      if (window.__refuse)
        return {
          t: "err",
          re: q.id,
          code: "box_failed",
          msg: window.__refuse,
        };
      window.__mockHub!.patchBox("b-scenario", {
        addedHarnesses: q.t === "box.harnesses.add" ? [q.harness] : [],
      });
      return { t: "ok", re: q.id };
    };
  }, box);
}

for (const phase of ["running", "stopped"] as const)
  test(`a harness is added to a ${phase} box from its next start, and taken back until then`, async ({
    page,
  }) => {
    await gives(page, { phase });
    await actions(page);
    const add = sheet(page).getByRole("button", { name: "Add Codex…" });
    await expect(sheet(page).getByText("Add Claude Code…")).toHaveCount(0);
    await add.click();
    await expect(sheet(page)).toContainText("Add Codex to box work?");
    await expect(sheet(page)).toContainText(
      "The box has it from its next start. Your Codex login is copied in then, if Host has one. Your agents on Host may get logged out.",
    );
    const press = sheet(page).getByRole("button", {
      name: "Add Codex",
      exact: true,
    });
    await page.evaluate(() => (window.__refuse = "harness codex: not there"));
    await press.click();
    await expect(sheet(page).getByRole("alert")).toHaveText(
      "Couldn't add Codex: harness codex: not there",
    );
    await page.evaluate(() => (window.__refuse = ""));
    await page.waitForTimeout(650); // data-once
    await press.click();
    await expect(sheet(page)).toContainText("Codex · from the next start");
    await expect(add).toHaveCount(0);
    const back = sheet(page).getByRole("button", { name: "Don't add Codex" });
    await page.evaluate(() => (window.__refuse = "box work: not there"));
    await back.click();
    await expect(sheet(page).getByRole("alert")).toHaveText(
      "Couldn't take it back: box work: not there",
    );
    await page.evaluate(() => (window.__refuse = ""));
    await page.waitForTimeout(650); // data-once
    await back.click();
    await expect(add).toBeVisible();
    await expect(sheet(page)).not.toContainText("from the next start");
  });

test("what came of an added harness's first login is said under the box", async ({
  page,
}) => {
  await gives(page, {
    harnesses: ["claude", "codex"],
    noLogin: { codex: "none" },
  });
  await page.getByRole("button", { name: "Back to Agents" }).click();
  const group = page.getByTestId("box-group");
  await expect(group).toContainText("No Codex login to copy.");
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { noLogin: { codex: "failed" } }),
  );
  await expect(group).toContainText("Couldn't copy the Codex login.");
  await expect(group).not.toContainText("still has the old one");
  await expect(group).not.toContainText("No Codex login to copy.");
  // Someone may have logged in inside the box.
  await page.getByRole("button", { name: "Box work actions" }).click();
  await sheet(page).getByRole("button", { name: "Copy logins…" }).click();
  const title = sheet(page).locator(".box-sheet-title");
  await expect(title).toHaveText("Copy logins into box work?");
  await sheet(page).getByRole("checkbox", { name: "Codex" }).check();
  await expect(title).toHaveText("Copy login into box work?");
  await expect(sheet(page)).toContainText(
    "It replaces the one in the box, if there is one.",
  );
  await sheet(page).getByRole("checkbox", { name: "Claude Code" }).check();
  await expect(title).toHaveText("Copy logins into box work?");
  await expect(sheet(page)).toContainText(
    "They replace those in the box, if there are any.",
  );
  await sheet(page).getByRole("checkbox", { name: "Claude Code" }).uncheck();
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { noLogin: {} }),
  );
  // The absence of a warning after reconnecting is no proof of a copy.
  await expect(title).toHaveText("Copy login into box work?");
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { loginCopied: { codex: 456 } }),
  );
  await expect(title).toHaveText("Copy login into box work again?");
  await expect(group).not.toContainText("No Codex login to copy.");
});

test("a stopped Antigravity agent needs only a message after a copy", async ({
  page,
}) => {
  await open(page, ["agy"]);
  await page.evaluate(() => {
    window.__mockHub!.patchBox("b-scenario", { loginCopied: { agy: 456 } });
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      kind: "agy",
      harnessName: "Antigravity",
      status: "unknown",
      driver: { state: "stopped", run: "j-scenario", resume: true },
      loginRejectedAt: 123,
      loginRejectedSince: 123,
    });
  });
  await expect(page.getByTestId("login-copied")).toBeVisible();
  await expect(page.getByTestId("login-copied")).toHaveText(
    /Antigravity login copied at \d\d:\d\d\.\s+Send a message\.\s*$/,
  );
});

test("a first copy from a conversation warns about a login made inside the box", async ({
  page,
}) => {
  await open(page, ["claude"]);
  await page.evaluate(() => {
    window.__mockHub!.patchBox("b-scenario", { noLogin: { claude: "failed" } });
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 123,
      loginRejectedSince: 123,
    });
  });
  await page
    .getByTestId("login-rejected")
    .getByRole("button", { name: "Copy login…" })
    .click();
  await expect(sheet(page)).toContainText(
    "It replaces the one in the box, if there is one.",
  );
});

test("without a copy record after reload the sheet makes no claim about an earlier login", async ({
  page,
}) => {
  await open(page);
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.patchBox("b-scenario", {
      label: "work",
      harnesses: ["claude"],
    });
    const m = document.querySelector("hub-agents")!.model;
    m.boxSupport = { ...m.boxSupport!, copyLogin: true };
  });
  await actions(page);
  await sheet(page).getByRole("button", { name: "Copy login…" }).click();
  await expect(sheet(page).locator(".box-sheet-title")).toHaveText(
    "Copy login into box work?",
  );
  await expect(sheet(page)).toContainText(
    "It replaces the one in the box, if there is one.",
  );
});
