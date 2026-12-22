import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { signedBytes, sign, base64url, mockAuth } from "./auth.ts";
import { claim, readMeta, PairingError } from "./pairing.ts";
import { updateShell } from "./update.ts";
import { RealTransport, closeAction, backoff } from "./transport.ts";
import { Session } from "./session.ts";
import { MockHub } from "../shared/mockhub.ts";
import type { Fixtures } from "../shared/mockhub.ts";
import type { Agent, Box, ClientMessage, HubMessage } from "../shared/protocol.ts";
import { clickURL, pushPayload } from "./notification.ts";

test("signed bytes are UTF-8, origin-bound, with no trailing newline; Go verifies P1363", async () => {
  const fields = ["hub_test", "https://hub.example:8443", "AA_bb-cc", "dev_手機"] as const;
  assert.equal(new TextDecoder().decode(signedBytes(...fields)), "hub-ws-auth-v1\nhub_test\nhttps://hub.example:8443\nAA_bb-cc\ndev_手機");
  const key = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
  await assert.rejects(crypto.subtle.exportKey("pkcs8", key.privateKey));
  const sig = await sign(key.privateKey, ...fields);
  assert.equal(Buffer.from(sig, "base64url").length, 64);
  const publicKey = base64url(await crypto.subtle.exportKey("spki", key.publicKey));
  const verifier = process.env.NOCLIP_SIGNATURE_VERIFIER;
  assert.ok(verifier, "Run this test with bazel test //web:unit_test");
  const result = spawnSync(verifier, [], {
    encoding: "utf8", timeout: 120_000,
    input: JSON.stringify({ fields, sig, publicKey }),
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout.trim(), "verified");
});

test("pairing maps every documented error and preserves tries and retry limits", async () => {
  const key = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
  const cases = [[400, "bad_code"], [410, "expired"], [401, "wrong_code"], [429, "exhausted"], [429, "rate_limited"], [400, "bad_request"], [403, "forbidden"], [500, "internal"]] as const;
  for (const [status, code] of cases) {
    const fake: typeof fetch = async (url, init) => {
      assert.equal(url, "/v1/pair");
      assert.equal(init?.method, "POST");
      const body = JSON.parse(String(init?.body));
      assert.equal(body.code, "K7QF-3MZD");
      assert.ok(body.publicKey);
      assert.ok(!("privateKey" in body));
      return new Response(JSON.stringify({ code, tries_left: 3 }), { status, headers: { "Retry-After": "60" } });
    };
    await assert.rejects(claim("K7QF-3MZD", "Phone", key, fake), e => {
      assert.ok(e instanceof PairingError);
      assert.equal(e.code, code); assert.equal(e.status, status); assert.equal(e.triesLeft, 3);
      assert.equal(e.rateLimited, status === 429); assert.equal(e.retryAfterMs, 60_000);
      return true;
    });
  }
  assert.equal(new PairingError(429, {}, "Thu, 01 Jan 1970 00:00:10 GMT", 1000).retryAfterMs, 9000);
  assert.equal(new PairingError(401, { code: "wrong_code" }, null).triesLeft, undefined);
  const result = await claim("K7QF-3MZD", "Phone", key, async () => Response.json({ deviceId: "dev_test", hubId: "hub_test", vapidKey: "vapid" }));
  assert.equal(result.deviceId, "dev_test");
});

class Socket {
  readyState = 1;
  onmessage: ((event: { data: string }) => void) | undefined;
  onclose: ((event: { code: number }) => void) | undefined;
  onerror: (() => void) | undefined;
  sent: ClientMessage[] = [];
  send(value: string) { this.sent.push(JSON.parse(value) as ClientMessage); }
  message(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
  close(code = 1000) { this.readyState = 3; this.onclose?.({ code }); }
}
function setup(lateClose = false) {
  const sockets: Socket[] = [];
  const network = new EventTarget();
  const visibility = new EventTarget();
  let online = true, visible = true, clears = 0, updates = 0;
  const transport = new RealTransport({ url: "ws://127.0.0.1/v1/ws", network, visibility,
    online: () => online, visible: () => visible, random: () => 0,
    clear: async () => { clears++; }, update: async () => { updates++; },
    socket: (url, protocol) => {
      assert.equal(url, "ws://127.0.0.1/v1/ws"); assert.equal(protocol, "hub.v1");
      const socket = new Socket();
      if (lateClose) socket.close = () => { socket.readyState = 2; };
      sockets.push(socket); return socket as unknown as WebSocket;
    },
  });
  return { transport, sockets, counts: () => ({ clears, updates }),
    online(value: boolean) { online = value; network.dispatchEvent(new Event(value ? "online" : "offline")); },
    visible(value: boolean) { visible = value; visibility.dispatchEvent(new Event("visibilitychange")); },
  };
}
const hello = { t: "hello", proto: 3, hubId: "hub_test", nonce: "nonce", now: 0 } as const;
const welcome: HubMessage = { t: "welcome", device: { id: "dev_phone", name: "Phone" }, epoch: "epoch", now: 0, vapidKey: "key", limits: { textBytes: 16384, queuePerAgent: 8 }, settings: { delays: { needsYouS: 20 } } };
const flush = async () => { await new Promise<void>(resolve => setImmediate(resolve)); };

test("transport delivers peer references separately from the transcript cursor", t => {
  const { transport, sockets } = setup(); t.after(() => transport.close());
  const seen: HubMessage[] = []; transport.subscribe(m => seen.push(m));
  transport.connect();
  const cursor = "cursor:key:gen:pv:20:anchor";
  const refs = { t: "chat.peerRefs", m: "local", key: "claude/session",
    forCursor: cursor, msgs: ["msg_aaaaaaaaaaaaaaaa"] } as const;
  const events: HubMessage = { t: "conv.events", m: refs.m, key: refs.key, cursor, events: [] };
  sockets[0]!.message(refs);
  sockets[0]!.message(events);
  assert.deepEqual(seen, [refs, events]);
});

test("all close actions, bounded jitter, retry, offline and visibility", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  assert.deepEqual([4400, 4401, 4403, 4408, 4426, 1006].map(closeAction), ["reconnect", "pair", "revoke", "reconnect", "update", "reconnect"]);
  assert.equal(backoff(0, () => 0), 250); assert.equal(backoff(0, () => 1), 500);
  assert.equal(backoff(999, () => 1), 30_000);
  const s = setup(); t.after(() => s.transport.close()); s.transport.connect();
  s.sockets[0]!.close(4408); t.mock.timers.tick(249); assert.equal(s.sockets.length, 1);
  t.mock.timers.tick(1); assert.equal(s.sockets.length, 2);
  s.visible(false); s.sockets[1]!.close(4400); t.mock.timers.tick(60_000); assert.equal(s.sockets.length, 2);
  s.visible(true); assert.equal(s.sockets.length, 3);
  s.online(false); assert.equal(s.transport.health.state, "offline"); t.mock.timers.tick(60_000); assert.equal(s.sockets.length, 3);
  s.online(true); assert.equal(s.sockets.length, 4);
  s.sockets[3]!.close(4400); s.visible(false); t.mock.timers.tick(60_000); assert.equal(s.sockets.length, 4);
  s.visible(true); assert.equal(s.sockets.length, 5);
  for (const [code, state] of [[4401, "pairing"], [4403, "revoked"], [4426, "update"]] as const) {
    const f = setup(); t.after(() => f.transport.close()); f.transport.connect(); f.sockets[0]!.close(code); await flush();
    assert.equal(f.transport.health.state, state);
    t.mock.timers.tick(60_000); assert.equal(f.sockets.length, 1);
    assert.equal(f.counts().clears, code === 4403 ? 1 : 0); assert.equal(f.counts().updates, code === 4426 ? 1 : 0);
  }
});

test("heartbeat sends every 20 seconds, exposes RTT and reconnects after two missed pongs", t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const s = setup(); t.after(() => s.transport.close()); s.transport.connect();
  s.sockets[0]!.message(welcome);
  const seen: HubMessage[] = []; s.transport.subscribe(m => seen.push(m));
  s.sockets[0]!.message({ t: "future.version", value: "ignored" }); assert.equal(seen.length, 0);
  t.mock.timers.tick(20_000);
  assert.equal(s.sockets[0]!.sent[0]?.t, "ping");
  s.sockets[0]!.message({ t: "pong", re: (s.sockets[0]!.sent[0] as { id: string }).id, now: 0 });
  assert.ok(s.transport.health.rtt! >= 0); assert.ok(s.transport.health.p90! >= 0);
  t.mock.timers.tick(20_000); t.mock.timers.tick(20_000); t.mock.timers.tick(20_000);
  assert.equal(s.transport.health.closeCode, 4400); assert.equal(s.transport.health.state, "reconnecting");
});

test("session authenticates, reports online before welcome and continues sends without resetting agents", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const s = setup(); const seen: HubMessage[] = [];
  const session = new Session(s.transport, mockAuth, () => ({ agents: { epoch: "epoch", v: 7 }, sends: { since: 3 } }));
  let online = false;
  session.onConnection(value => { online = value; });
  t.after(() => session.close()); session.subscribe(m => { if (m.t === "welcome") assert.equal(online, true); seen.push(m); }); session.connect();
  s.sockets[0]!.message(hello); await flush(); assert.equal(s.sockets[0]!.sent[0]?.t, "auth");
  s.sockets[0]!.message(welcome);
  assert.deepEqual(s.sockets[0]!.sent[1], { t: "resume", id: "~r1", agents: { epoch: "epoch", v: 7 }, sends: { since: 3 } });
  assert.deepEqual(seen.map(m => m.t), ["welcome"]);
  s.sockets[0]!.message({ t: "agents.snapshot", epoch: "current", v: 8, machines: [], agents: [] });
  s.sockets[0]!.message({ t: "sends.more", since: 503 });
  assert.deepEqual(s.sockets[0]!.sent[2], { t: "resume", id: "~r2", agents: { epoch: "current", v: 8 }, sends: { since: 503 } });
});

test("session passes on a paged list only when whole, and keeps its cursor until then", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const s = setup(); const seen: HubMessage[] = [];
  const session = new Session(s.transport, mockAuth, () => ({ agents: { epoch: "old", v: 1 }, sends: { since: 0 } }));
  t.after(() => session.close()); session.subscribe(m => { if (m.t !== "welcome") seen.push(m); }); session.connect();
  const agent = (term: string) => ({ m: "local", term }) as Agent;
  const box = (id: string) => ({ box: id }) as Box;
  const first: HubMessage = { t: "agents.snapshot", epoch: "e", v: 5, machines: [], agents: [agent("a")], more: true };
  const middle: HubMessage = { t: "agents.page", epoch: "e", v: 5, boxes: [box("b-1")], agents: [agent("b")], more: true };
  const last: HubMessage = { t: "agents.page", epoch: "e", v: 5, agents: [agent("c")] };
  const open = async () => {
    const socket = s.sockets.at(-1)!;
    socket.message(hello); await flush(); socket.message(welcome);
    return socket;
  };
  // A socket that closes half-way leaves nothing behind, and its later pages belong to no list.
  let socket = await open();
  socket.message(first); socket.message(middle);
  socket.close(1006); t.mock.timers.tick(500);
  socket = await open();
  socket.message(last);
  assert.deepEqual(seen, []);
  // A new snapshot starts over. A page of another list is dropped.
  socket.message(first); socket.message(first);
  socket.message({ ...last, v: 4 }); socket.message(middle);
  socket.message({ t: "sends.more", since: 9 });
  assert.deepEqual(socket.sent.at(-1), { t: "resume", id: "~r3", agents: { epoch: "old", v: 1 }, sends: { since: 9 } });
  socket.message(last);
  assert.deepEqual(seen, [{ t: "agents.snapshot", epoch: "e", v: 5, machines: [], boxes: [box("b-1")],
    agents: [agent("a"), agent("b"), agent("c")] }]);
  socket.message({ t: "sends.more", since: 10 });
  assert.deepEqual(socket.sent.at(-1), { t: "resume", id: "~r4", agents: { epoch: "e", v: 5 }, sends: { since: 10 } });
  assert.deepEqual(first.agents, [agent("a")]);
});

test("stale auth resolves while the replacement socket is still open", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const s = setup();
  const resolvers: (() => void)[] = [];
  const session = new Session(s.transport, h => new Promise(resolve => resolvers.push(() => resolve({
    t: "auth", proto: 3, device: "d", sig: `sig-for-${h.nonce}`, shell: "test",
  }))));
  t.after(() => session.close()); session.connect();
  s.sockets[0]!.message({ ...hello, nonce: "A" });
  s.sockets[0]!.close(1006); t.mock.timers.tick(250);
  assert.equal(s.sockets[1]!.readyState, 1);
  resolvers[0]!(); await flush();
  assert.equal(s.sockets[1]!.sent.length, 0, "old signature must not reach an open replacement");
  s.sockets[1]!.message({ ...hello, nonce: "B" }); resolvers[1]!(); await flush();
  const auth = Array.from(s.sockets[1]!.sent)[0]; assert.ok(auth?.t === "auth");
  assert.equal(auth.sig, "sig-for-B");
});

test("timeouts detach immediately even if close never fires, and visibility probes have a 5s deadline", t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  for (const handshake of [true, false]) {
    const s = setup(true); t.after(() => s.transport.close()); s.transport.connect();
    const online: boolean[] = []; s.transport.onConnection(value => online.push(value));
    if (!handshake) s.sockets[0]!.message(welcome);
    t.mock.timers.tick(handshake ? 20_000 : 60_000);
    assert.equal(s.transport.health.state, "reconnecting"); assert.equal(online.at(-1), false);
    t.mock.timers.tick(250); assert.equal(s.sockets.length, 2);
    s.sockets[0]!.onclose?.({ code: 1006 }); // Late close cannot detach the new socket.
    s.sockets[1]!.message(welcome); s.visible(false); s.visible(true);
    const ping = s.sockets[1]!.sent.at(-1)!;
    assert.equal(ping.t, "ping");
    t.mock.timers.tick(4999); assert.equal(s.transport.health.state, "connected");
    t.mock.timers.tick(1); assert.equal(s.transport.health.state, "reconnecting");
    t.mock.timers.tick(250); assert.equal(s.sockets.length, 3);
    s.transport.close();
  }
});

test("a closing socket during signing is transient; auth rejection and terminal codes can reconnect", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const s = setup(true); const errors: unknown[] = [];
  let resolveAuth: ((a: Awaited<ReturnType<typeof mockAuth>>) => void) | undefined;
  let reject = false;
  const session = new Session(s.transport, () => reject ? Promise.reject(Error("no credential")) : new Promise(r => { resolveAuth = r; }), () => ({}), e => errors.push(e));
  t.after(() => session.close()); session.connect(); s.sockets[0]!.message(hello);
  s.sockets[0]!.readyState = 2;
  resolveAuth!(await mockAuth(hello)); await flush();
  assert.deepEqual(errors, []); assert.equal(s.transport.health.state, "reconnecting");
  t.mock.timers.tick(250); assert.equal(s.sockets.length, 2);
  reject = true; s.sockets[1]!.message(hello); await flush();
  assert.equal(errors.length, 1); reject = false; session.connect(); assert.equal(s.sockets.length, 3);
  for (const code of [4401, 4403, 4426]) {
    s.sockets.at(-1)!.onclose?.({ code }); await flush();
    const before: number = s.sockets.length; session.connect(); assert.equal(s.sockets.length, before + 1);
  }
});

test("health stays offline throughout retries after three failures", t => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const s = setup(); t.after(() => s.transport.close()); s.transport.connect();
  for (let i = 0; i < 3; i++) { s.sockets.at(-1)!.close(1006); t.mock.timers.tick(backoff(i, () => 0)); }
  assert.equal(s.transport.health.state, "offline");
  s.sockets.at(-1)!.message(welcome); assert.equal(s.transport.health.state, "connected");
});

test("pairing maps network TypeErrors for both meta and claim", async () => {
  const fetcher: typeof fetch = async () => { throw new TypeError("network failed"); };
  const key = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
  for (const request of [() => readMeta(fetcher), () => claim("code", "Phone", key, fetcher)]) {
    await assert.rejects(request(), e => e instanceof PairingError && e.code === "unreachable" && e.message === "Can't reach the hub");
  }
});

test("4426 waits for activation and reloads once per immutable shell version", async () => {
  const worker = Object.assign(new EventTarget(), { state: "installing" });
  const data = new Map<string, string>(); let reloads = 0;
  const env = { workers: { getRegistration: async () => ({ update: async () => {}, installing: worker }) } as unknown as ServiceWorkerContainer,
    storage: { getItem: (key: string) => data.get(key) ?? null, setItem: (key: string, value: string) => { data.set(key, value); } }, reload: () => { reloads++; } };
  const update = updateShell("app-abc.js", env); await flush(); assert.equal(reloads, 0);
  worker.state = "activated"; worker.dispatchEvent(new Event("statechange")); await update;
  assert.equal(reloads, 1);
  await assert.rejects(updateShell("app-abc.js", env), /still incompatible after reloading/);
  assert.equal(reloads, 1);
  await updateShell("app-def.js", env); assert.equal(reloads, 2);
  assert.deepEqual([...data.keys()], ["hub.shell-reload:app-abc.js", "hub.shell-reload:app-def.js"]);
});

test("same session wrapper preserves mock handshake and reconnect stream", async t => {
  const read = (name: string) => JSON.parse(readFileSync(new URL(`../shared/fixtures/${name}.json`, import.meta.url), "utf8"));
  const fixtures = Object.fromEntries(["agents", "claude", "codex", "asks", "screens", "fetch"].map(n => [n, read(n)])) as unknown as Fixtures;
  const hub = new MockHub(fixtures); const session = new Session(hub.transport(), mockAuth);
  t.after(() => session.close()); const seen: string[] = []; session.subscribe(m => seen.push(m.t)); session.connect(); await flush();
  assert.deepEqual(seen.slice(0, 2), ["welcome", "agents.snapshot"]);
  hub.online(false); hub.online(true); await flush();
  assert.equal(seen.filter(t => t === "welcome").length, 2);
  assert.equal(seen.filter(t => t === "agents.snapshot").length, 2);
});

test("notification payload preserves Ask and safely limits click destinations", () => {
  const payload = { v: 1, type: "needs_you", tag: "agent:local:t7", title: "Approval", body: "Check", url: "/a/local/t7?s=claude%2Fx&d=dlg_1", ask: { id: "dlg_1" }, resolved: ["a", 3] };
  assert.deepEqual(pushPayload(payload)?.ask, payload.ask);
  assert.deepEqual(pushPayload(payload)?.resolved, ["a"]);
  assert.equal(pushPayload({ ...payload, v: 2 }), undefined);
  assert.equal(clickURL(payload.url, "https://hub.test"), "https://hub.test" + payload.url);
  for (const url of ["https://evil.test", "//evil.test", "javascript:alert(1)"]) assert.equal(clickURL(url, "https://hub.test"), "https://hub.test/");
});
