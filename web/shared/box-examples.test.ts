// The mock's side of testdata/box-examples.json. internal/hub/api/examples_test.go runs the same on the hub.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MockHub, type Fixtures } from "./mockhub.ts";
import type { BoxFailure } from "./mock-box-hub.ts";
import type { Box, BoxHarness, ClientMessage, HubMessage } from "./protocol.ts";

/** A message to send, from the phone unless it says tablet, or something that happens to the hub. */
type Step =
  | (ClientMessage & { device?: "tablet" })
  | { restart: true }
  | { fail: BoxFailure };
type Example = {
  name: string;
  unsupported?: boolean;
  off?: string;
  recorded?: (Box & { pendingInstall?: boolean })[];
  send?: Step[];
  welcome?: { sendVersion: number; off?: string };
  boxes?: Box[];
  /** An error by its code, any other answer by its type, and the box and reason it names. */
  replies?: {
    re: string;
    code?: string;
    t?: string;
    box?: string;
    reason?: string;
  }[];
  /** Each boxUpsert both devices get, as "box phase reason". A box the hub names is #1, #2, in order. */
  upserts?: string[];
  /** The list after the last restart. */
  restarted?: Box[];
};
const read = (path: string): unknown =>
  JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8"));
const fixtures = Object.fromEntries(
  ["agents", "claude", "codex", "asks", "screens", "fetch"].map((name) => [
    name,
    read(`./fixtures/${name}.json`),
  ]),
) as unknown as Fixtures;
const { harnesses, examples } = read("./testdata/box-examples.json") as {
  harnesses: BoxHarness[];
  examples: Example[];
};
const settle = () => new Promise<void>((r) => setImmediate(r));

for (const e of examples)
  test(`box example: ${e.name}`, async () => {
    const hub = new MockHub(fixtures);
    hub.boxes.harnesses = e.unsupported ? undefined : harnesses;
    hub.attach.offer(false); // As in the Go examples, uploads are off.
    if (e.off) hub.boxes.off = e.off;
    hub.boxes.boxes.splice(
      0,
      Infinity,
      ...(e.recorded ?? []).map(({ pendingInstall, ...box }) => ({
        ...box,
        ...(pendingInstall ? { reason: "pending_install" as const } : {}),
      })),
    );
    hub.boxes.restart();
    if (!e.unsupported) {
      hub.boxes.offerBindMounts(true);
      // The hub doesn't say what a box whose record it can't read has.
      for (const box of hub.boxes.boxes)
        if (box.reason === "closed") delete box.bindMounts;
    }
    const devices = ["phone", "tablet"].map((name) => {
      const transport = hub.transport(`dev_${name}`),
        got: HubMessage[] = [];
      transport.subscribe((m) => got.push(m));
      return { transport, got };
    });
    const connect = async () => {
      for (const { transport } of devices) {
        transport.connect();
        transport.send({
          t: "auth",
          proto: 3,
          device: transport.device,
          sig: "mock",
          shell: "test",
        });
        transport.send({ t: "resume", id: "r" });
      }
      await settle();
    };
    await connect();
    const welcome = devices[0]!.got.find((m) => m.t === "welcome")!;
    const snapshot = devices[0]!.got.find((m) => m.t === "agents.snapshot")!;
    assert.deepEqual(
      welcome.boxes,
      e.welcome && {
        harnesses,
        filesOut: true,
        sendResumes: true,
        comments: { bytes: 16384, count: 30, selection: true },
        ...(e.welcome?.off ? {} : { bindMounts: true }),
        ...e.welcome,
      },
    );
    assert.deepEqual(snapshot.boxes, e.boxes);
    let restarted: Box[] | undefined;
    for (const step of e.send ?? []) {
      if ("fail" in step) hub.boxes.failNext(step.fail);
      else if ("restart" in step) {
        hub.restart();
        await connect();
        restarted = devices[0]!.got
          .filter((m) => m.t === "agents.snapshot")
          .at(-1)!.boxes;
      } else {
        const { device, ...q } = step;
        devices[device ? 1 : 0]!.transport.send(q as ClientMessage);
        await settle();
      }
    }
    const upserts = devices.map(({ got }) =>
      got.flatMap((m) => (m.t === "agents.delta" ? (m.boxUpsert ?? []) : [])),
    );
    const names = new Map<string, string>();
    const name = (id: string) =>
      e.recorded?.some((b) => b.box === id)
        ? id
        : (names.get(id) ?? names.set(id, `#${names.size + 1}`).get(id)!);
    const seen = upserts.map((list) =>
      list.map((b) =>
        [name(b.box), b.phase, b.reason].filter(Boolean).join(" "),
      ),
    );
    assert.deepEqual(seen[0], e.upserts ?? []);
    assert.deepEqual(seen[1], e.upserts ?? []);
    const asked = new Set((e.send ?? []).map((q) => ("id" in q ? q.id : "")));
    const replies = devices
      .flatMap(({ got }) => got)
      .flatMap((m) => {
        if (!("re" in m) || !asked.has(m.re!)) return [];
        const detail =
          m.t === "err"
            ? (m.detail as { box?: string; reason?: string } | undefined)
            : undefined;
        const box = m.t === "ok" ? (m as { box?: string }).box : detail?.box;
        return [
          {
            re: m.re!,
            ...(m.t === "err" ? { code: m.code } : { t: m.t }),
            ...(box ? { box: name(box) } : {}),
            ...(detail?.reason ? { reason: detail.reason } : {}),
          },
        ];
      })
      .sort((a, b) => a.re.localeCompare(b.re));
    assert.deepEqual(replies, e.replies ?? []);
    assert.deepEqual(
      restarted?.map((b) => ({ ...b, box: name(b.box) })),
      e.restarted,
    );
  });
