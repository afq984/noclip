import { test, expect } from "../shared/browser-test.ts";

for (const query of ["", "?mock=1"]) {
  test(`insecure context shows only the HTTPS guard (${query || "real"})`, async ({
    page,
  }) => {
    await page.addInitScript(() => {
      Object.defineProperty(window, "isSecureContext", { value: false });
      const attempts = { storage: 0, sockets: 0, workers: 0 };
      Object.assign(window, { httpsGuardAttempts: attempts });
      indexedDB.open = () => {
        attempts.storage++;
        throw new Error("HTTPS guard opened IndexedDB");
      };
      window.WebSocket = class {
        constructor() {
          attempts.sockets++;
          throw new Error("HTTPS guard opened a WebSocket");
        }
      } as unknown as typeof WebSocket;
      navigator.serviceWorker.register = async () => {
        attempts.workers++;
        throw new Error("HTTPS guard registered a service worker");
      };
    });
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.goto(`/${query}`);
    await expect(page.locator("body > .empty h2")).toHaveText(
      "Open the hub over HTTPS",
    );
    await expect(page.locator("body > .empty p")).toHaveText(
      "This page was loaded over plain HTTP. Pairing, sign-in and notifications only work over a secure connection.",
    );
    await expect(page.locator("hub-app, .app-shell, button")).toHaveCount(0);
    expect(
      await page
        .locator("body")
        .evaluate((body) =>
          [...body.children]
            .filter((element) => !["SCRIPT", "LINK"].includes(element.tagName))
            .map((element) => element.outerHTML),
        ),
    ).toEqual([
      '<div class="empty"><h2>Open the hub over HTTPS</h2><p>This page was loaded over plain HTTP. Pairing, sign-in and notifications only work over a secure connection.</p></div>',
    ]);
    const box = (await page.locator("body > .empty").boundingBox())!;
    const viewport = page.viewportSize()!;
    expect(Math.abs(box.x + box.width / 2 - viewport.width / 2)).toBeLessThan(
      1,
    );
    expect(Math.abs(box.y + box.height / 2 - viewport.height / 2)).toBeLessThan(
      1,
    );
    expect(
      await page.evaluate(
        () =>
          (window as unknown as { httpsGuardAttempts: object })
            .httpsGuardAttempts,
      ),
    ).toEqual({ storage: 0, sockets: 0, workers: 0 });
    expect(errors).toEqual([]);
  });
}
