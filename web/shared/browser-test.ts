import { expect, test as base } from "@playwright/test";
import type {
  BrowserContext,
  BrowserContextOptions,
  Page,
} from "@playwright/test";

export { expect };
export type { Locator, Page } from "@playwright/test";

export const test = base.extend<{
  newPage: (options: BrowserContextOptions) => Promise<Page>;
}>({
  newPage: [
    async ({ browser, context }, use) => {
      const violations: string[] = [];
      // What a page throws and nothing catches: the page may look right all the same.
      const errors: string[] = [];
      const watchers: Promise<unknown>[] = [];
      const extraContexts: BrowserContext[] = [];
      const watch = async (context: BrowserContext) => {
        context.on("weberror", (error) =>
          errors.push(error.error().stack || String(error.error())),
        );
        context.on("console", (message) => {
          if (
            message.type() === "error" &&
            /content security policy/i.test(message.text())
          ) {
            violations.push(message.text());
          }
        });
        await context.exposeFunction(
          "reportCSPViolation",
          (message: string) => {
            violations.push(message);
          },
        );
        await context.addInitScript(() => {
          const scope = window as typeof window & {
            reportCSPViolation(message: string): Promise<void>;
          };
          window.addEventListener("securitypolicyviolation", (event) => {
            void scope.reportCSPViolation(
              `${event.violatedDirective}: ${event.blockedURI}`,
            );
          });
        });
        context.on("serviceworker", (worker) => {
          watchers.push(
            worker.evaluate(() => {
              const scope = globalThis as typeof globalThis & {
                cspViolations: string[];
                errors: string[];
              };
              scope.cspViolations = [];
              // Playwright tells of no error in a service worker. These see what's thrown
              // once they're in place, not what's thrown as the worker starts.
              scope.errors = [];
              globalThis.addEventListener("error", (event) => {
                const { error, message } = event as ErrorEvent;
                scope.errors.push(error?.stack || message);
              });
              globalThis.addEventListener("unhandledrejection", (event) => {
                const { reason } = event as Event & { reason?: Error };
                scope.errors.push(reason?.stack || String(reason));
              });
              globalThis.addEventListener(
                "securitypolicyviolation",
                (event) => {
                  const violation = event as SecurityPolicyViolationEvent;
                  scope.cspViolations.push(
                    `${violation.violatedDirective}: ${violation.blockedURI}`,
                  );
                },
              );
            }),
          );
        });
      };

      await watch(context);
      try {
        await use(async (options) => {
          const extra = await browser.newContext({
            reducedMotion: "reduce",
            ...options,
          });
          extraContexts.push(extra);
          await watch(extra);
          return extra.newPage();
        });

        await Promise.all(watchers);
        for (const ctx of [context, ...extraContexts]) {
          for (const worker of ctx.serviceWorkers()) {
            const found = await worker.evaluate(() => {
              const { cspViolations, errors } = globalThis as unknown as {
                cspViolations: string[];
                errors: string[];
              };
              return { cspViolations, errors };
            });
            violations.push(...found.cspViolations);
            errors.push(...found.errors);
          }
        }
        expect(violations, "Content Security Policy violations").toEqual([]);
        expect(errors, "Errors thrown in a page").toEqual([]);
      } finally {
        await Promise.all(extraContexts.map((ctx) => ctx.close()));
      }
    },
    { auto: true },
  ],
});
