// The mock's side of testdata/box-examples.json. internal/hub/api/examples_test.go runs the same on the hub.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MockHub, type Fixtures } from "./mockhub.ts";
import type { Box, BoxHarness, ClientMessage, HubMessage } from "./protocol.ts";

type Example = {
  name: string;
  unsupported?: boolean;
  off?: string;
  recorded?: (Box & { pendingInstall?: boolean })[];
  send?: ClientMessage[];
  welcome?: { sendVersion: number; off?: string };
  boxes?: Box[];
  /** An error by its code, any other answer by its type. */
  replies?: { re: string; code?: string; t?: string }[];
};
const read = (path: string): unknown => JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8"));
const fixtures = Object.fromEntries(["agents", "claude", "codex", "asks", "screens", "fetch"]
  .map((name) => [name, read(`./fixtures/${name}.json`)])) as unknown as Fixtures;
const { harnesses, examples } = read("./testdata/box-examples.json") as { harnesses: BoxHarness[]; examples: Example[] };

for (const e of examples)
  test(`box example: ${e.name}`, async () => {
    const hub = new MockHub(fixtures);
    hub.proto = 3;
    hub.boxes.harnesses = e.unsupported ? undefined : harnesses;
    if (e.off) hub.boxes.off = e.off;
    hub.boxes.boxes.splice(0, Infinity, ...(e.recorded ?? []).map(({ pendingInstall, ...box }) =>
      ({ ...box, ...(pendingInstall ? { reason: "pending_install" as const } : {}) })));
    hub.boxes.restart();
    const transport = hub.transport("dev_phone"), got: HubMessage[] = [];
    transport.subscribe((m) => got.push(m));
    transport.connect();
    for (const q of [{ t: "auth", proto: 3 as 2, device: "dev_phone", sig: "mock", shell: "test" },
      { t: "resume", id: "r" }, ...(e.send ?? [])] as ClientMessage[]) transport.send(q);
    await new Promise<void>((r) => setImmediate(r));
    const welcome = got.find((m) => m.t === "welcome")!, snapshot = got.find((m) => m.t === "agents.snapshot")!;
    assert.deepEqual(welcome.boxes, e.welcome && { harnesses, ...e.welcome });
    assert.deepEqual(snapshot.boxes, e.boxes);
    const asked = new Set((e.send ?? []).map((q) => "id" in q ? q.id : ""));
    assert.deepEqual(got.flatMap((m) => !("re" in m) || !asked.has(m.re!) ? []
      : [m.t === "err" ? { re: m.re, code: m.code } : { re: m.re, t: m.t }]), e.replies ?? []);
  });
