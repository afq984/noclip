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
/** The ground, the line, the corners, the shadow and the sides. A line is a border, or a shadow
 * as wide outside the box. */
const look = (page: Page, selector: string) =>
  page.locator(selector).evaluate((el) => {
    const s = getComputedStyle(el);
    const { left, right } = el.getBoundingClientRect();
    const drawn = s.borderTopWidth === "0px";
    const line = `${s.borderTopColor} 0px 0px 0px 1px, `;
    const shadow = drawn
      ? s.boxShadow.replace(/^(.+?\)) 0px 0px 0px 1px, /, "")
      : s.boxShadow;
    return {
      ground: s.backgroundColor,
      line: drawn
        ? s.boxShadow.slice(0, s.boxShadow.length - shadow.length)
        : line,
      corners: s.borderTopLeftRadius,
      shadow,
      sides: drawn ? [left - 1, right + 1] : [left, right],
    };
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

for (const [deviceScaleFactor, height] of [
  [1.1, 727],
  [1.5, 723],
  [1.75, 800],
  [2.625, 723],
] as const)
  test(`no sliver of it shows below the actions, screen scale ${deviceScaleFactor}`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: 1106, height },
      deviceScaleFactor,
    });
    await open(page, {
      ...question,
      parts: [...question.parts, ...question.parts],
    });
    const card = page.getByTestId("ask-card");
    /** The last pixels above the card's line, left of its buttons. */
    const clip = async () => {
      const box = (await card.boundingBox())!;
      return {
        x: box.x + 16,
        y: Math.floor(box.y + box.height) - 8,
        width: 100,
        height: 8,
      };
    };
    const blank = await page.context().newPage();
    /** The largest difference in brightness within a row of the screen's pixels, of 255. */
    const contrast = async () =>
      blank.evaluate(
        async (data) => {
          const image = new Image();
          image.src = `data:image/png;base64,${data}`;
          await image.decode();
          const canvas = document.createElement("canvas");
          const { width, height } = Object.assign(canvas, {
            width: image.width,
            height: image.height,
          });
          const context = canvas.getContext("2d")!;
          context.drawImage(image, 0, 0);
          return Math.max(
            ...Array.from({ length: height }, (_, y) => {
              const row = context
                .getImageData(0, y, width, 1)
                .data.filter((_, i) => i % 4 === 0);
              return Math.max(...row) - Math.min(...row);
            }),
          );
        },
        (await page.screenshot({ clip: await clip() })).toString("base64"),
      );
    for (let top = 1; top < 60; top += 3) {
      await card.evaluate(
        (el, top) =>
          new Promise((done) => {
            el.scrollTop = top;
            requestAnimationFrame(() => requestAnimationFrame(done));
          }),
        top,
      );
      expect(await contrast(), `${top}`).toBeLessThan(8);
    }
  });
