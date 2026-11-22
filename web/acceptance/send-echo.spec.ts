import { expect, test, type Page } from "../shared/browser-test.ts";
import type { Pending } from "../lit/model.ts";
import type { EventID, SendInput } from "../shared/protocol.ts";

const key = "claude/fixture";
const label = "Previously sent prompt";

async function loadReceipt(
  page: Page,
  echo: EventID,
  options: {
    scenario?: string;
    transcript?: Pending["transcript"];
    raw?: boolean;
  } = {},
) {
  const at = Date.now() - 86400000;
  const input: SendInput = options.raw
    ? {
        kind: "raw",
        aim: { stable: "frame" },
        payload: { text: label, submit: true },
      }
    : {
        kind: "text",
        aim: { conv: key, lastPrompt: null, dialog: null },
        payload: { text: label },
      };
  const receipt: Pending = {
    request: {
      t: "send",
      id: "receipt",
      rid: "receipt",
      m: "local",
      term: "claude",
      clientAt: at,
      heldMs: 0,
      ...input,
    },
    label,
    createdAt: at,
    state: "done",
    echo,
    result: {
      t: "send.state",
      rid: "receipt",
      state: "done",
      outcome: "delivered",
      version: 1,
      at,
      promptId: echo,
    },
    ...(options.transcript ? { transcript: options.transcript } : {}),
  };
  await page.goto("/fixtures/claude.json");
  await page.evaluate(
    (receipt) =>
      new Promise<void>((resolve, reject) => {
        const request = indexedDB.open("hub-lit-v1", 1);
        request.onupgradeneeded = () =>
          request.result.createObjectStore("data");
        request.onerror = () => reject(request.error);
        request.onsuccess = () => {
          const db = request.result;
          const tx = db.transaction("data", "readwrite");
          tx.objectStore("data").put([receipt], "pending");
          tx.oncomplete = () => {
            db.close();
            resolve();
          };
          tx.onabort = () => {
            db.close();
            reject(tx.error);
          };
        };
      }),
    receipt,
  );
  await page.goto(
    `/a/local/claude?mock=1&scenario=${options.scenario ?? "standard"}`,
  );
  await expect(
    page.getByTestId("event").filter({ hasText: "describe" }),
  ).toBeVisible();
  return page.getByTestId("pending-message").filter({ hasText: label });
}

test("a delivered send from an unloaded older page has no card", async ({
  page,
}) => {
  const card = await loadReceipt(page, "46:0", { scenario: "midturn" });
  await expect(
    page.getByRole("button", { name: "Load earlier messages" }),
  ).toBeVisible();
  await expect(page.getByTestId("transcript")).toHaveAttribute(
    "data-event-count",
    "2",
  );
  await expect(card).toHaveCount(0);
});

test("a delivered send before a compaction boundary has no card", async ({
  page,
}) => {
  const card = await loadReceipt(page, "3907:0");
  await expect(page.getByText("Context compacted")).toBeVisible();
  await expect(card).toHaveCount(0);
});

test("an echoed raw send from a different segment has no card", async ({
  page,
}) => {
  const card = await loadReceipt(page, "9000:0", {
    raw: true,
    transcript: { key: "claude/previous-segment", gen: "abcdef0123456789" },
  });
  await expect(card).toHaveCount(0);
});

test("an echo in a later position of the newest row keeps its card until the transcript advances", async ({
  page,
}) => {
  const card = await loadReceipt(page, "4329:1");
  await expect(card).toContainText("Sent");
  await page.evaluate(
    (key) => window.__mockHub!.append("local", key, "Later prompt"),
    key,
  );
  await expect(
    page.getByTestId("event").filter({ hasText: "Later prompt" }),
  ).toBeVisible();
  await expect(card).toHaveCount(0);
});
