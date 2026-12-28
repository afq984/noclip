import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// A question, a permission and a plan stand on a card like the message field's, and all in it
// starts at one edge (docs/design/ui/design.md, Ask card).

const question = {
  kind: "ask" as const,
  parts: [
    {
      header: "Generator",
      question: "Which generator should write the docs site?",
      options: [{ label: "mdbook", description: "Small" }, { label: "Hugo" }],
    },
    {
      header: "Hosts",
      question: "Where should it be served from?",
      options: [{ label: "Pages" }, { label: "Our own server" }],
    },
  ],
};
const plan = {
  kind: "plan" as const,
  parts: [{ question: "# One key\n\nThe key moves out of the loop." }],
};
async function open(page: Page, what?: typeof question | typeof plan) {
  await page.goto(
    what
      ? "/a/box:host/a-6-working?mock=1&scenario=box-host-mixed"
      : "/a/devbox/permission?mock=1&scenario=exact-bash",
  );
  await expect(page.getByTestId("app-ready")).toBeAttached();
  if (what)
    await page.evaluate(
      (what) =>
        window.__mockHub!.boxScene("a-6-working", {
          status: "blocked",
          questions: [{ id: "q1", since: 1794016800000, ...what }],
        }),
      what,
    );
  await expect(page.getByTestId("ask-card")).toBeVisible();
}
const look = (page: Page, selector: string) =>
  page.locator(selector).evaluate((el) => {
    const s = getComputedStyle(el);
    const { left, right } = el.getBoundingClientRect();
    return [
      s.backgroundColor,
      s.borderTopColor,
      s.borderTopWidth,
      s.borderTopLeftRadius,
      s.boxShadow,
      left,
      right,
    ];
  });

for (const width of [320, 390, 1106])
  for (const [name, what] of [
    ["question", question],
    ["permission", undefined],
    ["plan", plan],
  ] as const)
    test(`a ${name}'s card looks like the message field, with one edge inside, ${width} px`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 800 });
      await open(page, what);
      expect(await look(page, ".ask")).toEqual(await look(page, ".composer"));
      const edges = await page.getByTestId("ask-card").evaluate((card) => {
        const words = (el: Element) => {
          const range = new Range();
          range.selectNodeContents(el);
          return range.getBoundingClientRect().left;
        };
        return [
          ...[
            ...card.querySelectorAll(
              ".mark, .options input, .options .radio, .xs-code",
            ),
          ].map((el) => el.getBoundingClientRect().left),
          ...[
            ...card.querySelectorAll(
              ".qchip, .ask-q, .ask-plan p, .ask-actions .btn-quiet:first-of-type",
            ),
          ]
            .filter((el) => el.textContent!.trim() !== "Esc")
            .map(words),
          document.querySelector(".composer .field")!.getBoundingClientRect()
            .left + 9,
        ];
      });
      expect(edges.length).toBeGreaterThan(2);
      expect(Math.max(...edges) - Math.min(...edges)).toBeLessThanOrEqual(1.5);
    });

test("nothing that scrolls in the card shows beside its head and its actions", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 560 });
  await open(page, question);
  const card = page.getByTestId("ask-card");
  await card.locator(".opt").first().click();
  for (const top of [0, 40, 80, 120]) {
    await card.evaluate((el, top) => void (el.scrollTop = top), top);
    // What is hit at both edges of the two bars is the bars themselves.
    expect(
      await card.evaluate((el) => {
        const { left, right, top, bottom } = el.getBoundingClientRect();
        return [left + 8, right - 8].flatMap((x) =>
          [
            [top + 12, ".ask-head"],
            [bottom - 12, ".ask-actions"],
          ].map(
            ([y, bar]) =>
              !!document
                .elementFromPoint(x, y as number)
                ?.closest(bar as string),
          ),
        );
      }),
    ).toEqual([true, true, true, true]);
  }
});
