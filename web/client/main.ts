/** Deliberately minimal integration page; the web app loads separately. */
import { pair, credentials, RealTransport, Session, realAuth, attachPush } from "./index.ts";
import { sign } from "./auth.ts";
import type { ClientMessage, HubMessage } from "../shared/protocol.ts";
import { stored, consumePushOpen, writePushState } from "./storage.ts";
import type { PushState } from "./push.ts";

let session: Session | undefined;
let transport: RealTransport | undefined;
let detachPush: (() => void) | undefined;
let agents: { epoch: string; v: number } | undefined;
let socket: WebSocket | undefined;
const messages: HubMessage[] = [];
const health: unknown[] = [];
const harness = {
  pair, credentials, messages, health,
  pushState: {
    async load() { const cred = await credentials.load(); return cred ? stored<PushState>("push", "get", undefined, cred.deviceId) : undefined; },
    save: (state: PushState) => writePushState(state),
  },
  consumePushOpen,
  async connect(badSignature = false) {
    detachPush?.(); session?.close();
    transport = new RealTransport({ socket: (url, protocol) => { socket = new WebSocket(url, protocol); return socket; } });
    transport.onHealth(h => health.push(h));
    const authenticate = realAuth("client-test");
    session = new Session(transport, async hello => {
      const auth = await authenticate(hello);
      if (badSignature) auth.sig = await sign((await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign"])).privateKey,
        hello.hubId, location.origin, hello.nonce, auth.device);
      return auth;
    }, () => agents ? { agents, sends: { since: 0 } } : { sends: { since: 0 } });
    session.subscribe(m => { messages.push(m); if (m.t === "agents.snapshot" || m.t === "agents.delta") agents = { epoch: m.epoch, v: m.v }; });
    detachPush = attachPush(session);
    session.connect();
  },
  send(message: ClientMessage) { session!.send(message); },
  close() { detachPush?.(); session?.close(); },
  drop() { socket?.close(4000, "integration forced drop"); },
  async registerWorker() { await navigator.serviceWorker.register("/sw.js"); await navigator.serviceWorker.ready; },
};
declare global { interface Window { clientHarness: typeof harness } }
window.clientHarness = harness;
