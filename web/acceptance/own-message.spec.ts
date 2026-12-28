import { expect, test } from "../shared/browser-test.ts";

// The user's own messages in a conversation.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

test("a message the hub cut stands once, and whole after Show more", async ({
  page,
}) => {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.setFetch(
      "long1",
      "claude/a-2-idle",
      "Here is the report.\nthe middle of it\nIts last line.",
    );
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "user",
        source: "prompt",
        text: "Here is the report.",
        more: { h: "long1", lines: 900, bytes: 40000, tail: "Its last line." },
      },
    ]);
  });
  const said = page.locator(".msg-user");
  await expect(said).toContainText("Its last line.");
  const transcript = page.getByTestId("transcript");
  await expect(transcript.getByText("Here is the report.")).toHaveCount(1);
  await said.getByRole("button", { name: /^Show more/ }).click();
  await expect(said).toContainText("the middle of it");
  await expect(said.getByRole("button", { name: /^Show more/ })).toHaveCount(0);
  await expect(transcript.getByText("Here is the report.")).toHaveCount(1);
});
