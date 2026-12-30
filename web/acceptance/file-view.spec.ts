import type { HubFileView } from "../lit/file-view.ts";
import { test, expect, type Page } from "../shared/browser-test.ts";
import type { TextLink, TranscriptEvent } from "../shared/protocol.ts";

async function open(page: Page) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("composer-input")).toBeVisible();
}

function answer(text: string, ...links: TextLink[]): TranscriptEvent {
  return {
    id: "900:0",
    kind: "text",
    text,
    links,
    ts: new Date(1_800_000_000_000).toISOString(),
  };
}

test("linked raster images use the file download URL in the viewer", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/pixel.png";
  const download = "/v1/file?fixture=pixel";
  const png = Buffer.from(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGOor6//DwAFewJ94ITM6gAAAABJRU5ErkJggg==",
    "base64",
  );
  const row = answer("[Open image](pixel.png)", { target: "pixel.png", path });
  await page.route("**/v1/file?fixture=pixel", (route) =>
    route.fulfill({ body: png, contentType: "image/png" }),
  );
  await page.evaluate(
    ({ row, path, download, size }) => {
      window.__mockHub!.setFile(
        path,
        { kind: "image", size, modified: 1_800_000_000_000 },
        download,
      );
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path, download, size: png.length },
  );
  await page.getByRole("link", { name: "Open image" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(
    view.getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", download);
  const image = view.getByRole("img", { name: "pixel.png" });
  await expect(image).toHaveAttribute("src", download);
  await expect
    .poll(() =>
      image.evaluate((node) => (node as HTMLImageElement).naturalWidth),
    )
    .toBe(1);
});

test("large linked text bounds the line window around a late line", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/long.txt";
  const body = "[Start](long.txt) and [Late](long.txt:30000)";
  const row = answer(
    body,
    { target: "long.txt", path },
    { target: "long.txt:30000", path, line: 30_000 },
  );
  await page.evaluate(
    ({ row, path }) => {
      const text = "x\n".repeat(50_000);
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: text.length,
        modified: 1_800_000_000_000,
        data: btoa(text),
      });
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  const view = page.getByRole("dialog", { name: "File viewer" });
  await page.getByRole("link", { name: "Start", exact: true }).click();
  await expect(view.getByRole("status")).toHaveText(
    "Showing lines 1–20,000 of 50,000. Download for the rest.",
  );
  await expect(view.locator(".file-line")).toHaveCount(20_000);
  await view.getByRole("button", { name: "Close file" }).click();
  await page.getByRole("link", { name: "Late", exact: true }).click();
  await expect(view.getByRole("status")).toHaveText(
    "Showing lines 20,000–39,999 of 50,000. Download for the rest.",
  );
  await expect(view.locator(".file-line")).toHaveCount(20_000);
  await expect(view.locator("#L30000")).toHaveClass(/file-line--selected/);
  await expect(view.locator("#L30000")).toBeInViewport();
});

test("file Escape works after clicking text and the header escapes bidi controls", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/dir\u202e/name\u202e.txt";
  const body = "[Escaped name](note.txt)";
  const row = answer(body, { target: "note.txt", path });
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: 4,
        modified: 1_800_000_000_000,
        data: btoa("text"),
      });
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  const link = page.getByRole("link", { name: "Escaped name" });
  await link.click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(view.locator(".viewer-details b")).toHaveText("name\\u202e.txt");
  await expect(view.locator(".viewer-details small")).toContainText(
    "/fixtures/dir\\u202e",
  );
  await view.locator(".file-line-text").click();
  await expect(
    view.getByRole("button", { name: "Close file" }),
  ).not.toBeFocused();
  await page.keyboard.press("Escape");
  await expect(view).toHaveCount(0);
  await expect(link).toBeFocused();
});

test("Download renews an expiring link before a native click", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  const path = "/fixtures/sample.bin";
  const body = "[Binary sample](sample.bin)";
  const row = answer(body, { target: "sample.bin", path });
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(
        path,
        { kind: "binary", size: 24, modified: 1_800_000_000_000 },
        "/v1/file?t=expired",
        120_000,
      );
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  await page.route("**/v1/file?t=expired", (route) =>
    route.fulfill({ status: 403 }),
  );
  await page.route("**/v1/file?t=fresh", (route) =>
    route.fulfill({
      body: "fixture",
      headers: {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": 'attachment; filename="sample.bin"',
      },
    }),
  );
  await page.getByRole("link", { name: "Binary sample" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(
    view.getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", "/v1/file?t=expired");
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, { error: "gone" }, "/v1/file?t=fresh");
  }, path);
  await page.clock.fastForward(65_000);
  const downloadLink = view.getByRole("link", {
    name: "Download",
    exact: true,
  });
  await expect(downloadLink).toHaveAttribute("href", "/v1/file?t=fresh");
  // Let the original URL expire before activating its replacement.
  await page.clock.fastForward(60_000);
  await page.evaluate(() => {
    document.addEventListener("click", (event) => {
      if (
        !(event.target instanceof HTMLAnchorElement) ||
        !event.target.download
      )
        return;
      queueMicrotask(() => {
        document.body.dataset.directDownload = String(
          event.isTrusted && !event.defaultPrevented,
        );
      });
    });
  });
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    downloadLink.click(),
  ]);
  expect(download.url()).toMatch(/t=fresh$/);
  await expect(page.locator("body")).toHaveAttribute(
    "data-direct-download",
    "true",
  );
  await expect(view.getByText("Not a text file.")).toBeVisible();
});

test("large linked Markdown finds a late reference heading with an earlier definition", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/chapters.md";
  const body = "[Open later chapter](chapters.md#topic-1)";
  const row = answer(body, {
    target: "chapters.md#topic-1",
    path,
    heading: "topic-1",
  });
  await page.evaluate(
    ({ row, path }) => {
      const text =
        "[docs]: https://example.test/guide\n\n# Topic\n\n" +
        "Body line\n".repeat(30_000) +
        "\n# [Topic][docs]\nLater section.";
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: text.length,
        modified: 1_800_000_000_000,
        data: btoa(text),
      });
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open later chapter" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(view.getByRole("status")).toHaveText(
    "Showing lines 10,008–30,007 of 30,007. Download for the rest.",
  );
  await expect(view.getByRole("heading", { name: "Topic" })).toBeInViewport();
  await expect(
    view.getByRole("heading", { name: "Topic" }).getByRole("link"),
  ).toHaveAttribute("href", "https://example.test/guide");
  await expect(view.getByText("Later section.")).toBeVisible();
});

test("file views explain busy reads and hide downloads for unknown oversize files", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/sample.txt";
  const body = "[Open sample](sample.txt)";
  const row = answer(body, { target: "sample.txt", path });
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(path, { error: "read_pending" });
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  const link = page.getByRole("link", { name: "Open sample" });
  const view = page.getByRole("dialog", { name: "File viewer" });
  await link.click();
  await expect(view.getByRole("status")).toHaveText(
    "Still waiting for an earlier read of this file. Try again later.",
  );
  await view.getByRole("button", { name: "Close file" }).click();
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, { error: "busy" });
  }, path);
  await link.click();
  await expect(view.getByRole("status")).toHaveText(
    /^Too many files are being read on .+\. Try again shortly\.$/,
  );
  await view.getByRole("button", { name: "Close file" }).click();
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, {
      kind: "unknown_large",
      size: 0,
      modified: 1_800_000_000_010,
    });
  }, path);
  await link.click();
  await expect(view.getByText("Over 1 MiB, not shown here.")).toBeVisible();
  await expect(view.locator(".viewer-details small")).toContainText(
    "Over 1 MiB",
  );
  await expect(view.getByRole("link", { name: /Download/ })).toHaveCount(0);
});

for (const extension of ["md", "txt"]) {
  test(`file view escapes a missing heading in .${extension}`, async ({
    page,
  }) => {
    await open(page);
    const path = `/fixtures/example.${extension}`;
    const body = `[Open example](example.${extension}#left%E2%80%AEright)`;
    const row = answer(body, {
      target: `example.${extension}#left%E2%80%AEright`,
      path,
      heading: "left\u202eright",
    });
    await page.evaluate(
      ({ row, path }) => {
        window.__mockHub!.setFile(path, {
          kind: "text",
          size: 6,
          modified: 1_800_000_000_000,
          data: btoa("sample"),
        });
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
      },
      { row, path },
    );
    await page.getByRole("link", { name: "Open example" }).click();
    const view = page.getByRole("dialog", { name: "File viewer" });
    await expect(view.getByRole("status")).toHaveText(
      "No heading “left\\u202eright” in the file now. It may have changed since the link was sent.",
    );
  });
}

test("a detached file view discards the open response and its ticket", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/detached.txt";
  const body = "[Open detached file](detached.txt)";
  const row = answer(body, { target: "detached.txt", path });
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(
        path,
        {
          kind: "text",
          size: 6,
          modified: 1_800_000_000_000,
          data: btoa("sample"),
        },
        "/v1/file?t=detached",
      );
      const view = document.querySelector<HubFileView>("hub-file-view")!;
      const chat = view.model.chat;
      const request = chat.request.bind(chat);
      chat.request = async (message) => {
        const response = await request(message);
        if (message.t === "file.open" && message.path === path) {
          view.remove();
          setTimeout(async () => {
            await view.updateComplete;
            const ticket = view.querySelector(
              'a[aria-label="Download file"][href]',
            );
            document.body.dataset.detachedDownload = ticket
              ? "installed"
              : "discarded";
          }, 0);
        }
        return response;
      };
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open detached file" }).click();
  await expect(page.locator("body")).toHaveAttribute(
    "data-detached-download",
    "discarded",
  );
});

test("file ticket renewal backs off and resumes when the page becomes visible", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  const path = "/fixtures/renew.txt";
  const body = "[Open renewable file](renew.txt)";
  const row = answer(body, { target: "renew.txt", path });
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(
        path,
        {
          kind: "text",
          size: 6,
          modified: 1_800_000_000_000,
          data: btoa("sample"),
        },
        "/v1/file?t=initial",
        120_000,
      );
      const view = document.querySelector<HubFileView>("hub-file-view")!;
      const chat = view.model.chat;
      const request = chat.request.bind(chat);
      let calls = 0;
      chat.request = async (message) => {
        if (message.t === "file.ticket" && message.path === path) {
          document.body.dataset.ticketCalls = String(++calls);
          if (document.hidden || calls < 6) return undefined;
        }
        return request(message);
      };
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [row]);
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open renewable file" }).click();
  const download = page.getByRole("link", { name: "Download file" });
  await expect(download).toHaveAttribute("href", "/v1/file?t=initial");
  await page.clock.pauseAt(
    new Date(await page.evaluate(() => Date.now() + 1_000)),
  );
  const calls = (count: number) =>
    expect(page.locator("body")).toHaveAttribute(
      "data-ticket-calls",
      String(count),
    );
  await page.clock.fastForward(65_000);
  await calls(1);
  for (const [attempt, delay] of [3_000, 6_000, 12_000, 30_000].entries()) {
    await page.clock.fastForward(delay - 100);
    await calls(attempt + 1);
    await page.clock.fastForward(100);
    await calls(attempt + 2);
  }

  const visibility = (hidden: boolean) =>
    page.evaluate((hidden) => {
      Object.defineProperty(document, "hidden", {
        configurable: true,
        value: hidden,
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }, hidden);
  await visibility(true);
  await page.clock.fastForward(60_000);
  await calls(5);
  await expect(download).toHaveCount(0);
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, { error: "gone" }, "/v1/file?t=renewed");
  }, path);
  await visibility(false);
  await calls(6);
  await expect(download).toHaveAttribute("href", "/v1/file?t=renewed");
  await expect(
    page.getByRole("dialog", { name: "File viewer" }).getByText("sample"),
  ).toBeVisible();
});
