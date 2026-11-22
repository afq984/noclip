import type { Meta, PairError, PairReply } from "../shared/protocol.ts";
import { base64url } from "./auth.ts";
import { credentials } from "./storage.ts";

export type PairCode = PairError["code"] | "forbidden" | "unreachable";
const wording: Record<PairCode, string> = {
  bad_code: "Enter the eight-character pairing code", expired: "Code expired; run noclip pair again",
  wrong_code: "Code does not match", exhausted: "No tries remain; run noclip pair again",
  rate_limited: "Too many pairing requests; wait before retrying", bad_request: "Invalid device name or public key",
  forbidden: "This origin cannot pair with the hub", internal: "The hub could not complete pairing",
  unreachable: "Can't reach the hub",
};
export class PairingError extends Error {
  readonly code: PairCode;
  readonly status: number;
  readonly triesLeft: number | undefined;
  readonly retryAfterMs: number | undefined;
  readonly rateLimited: boolean;
  constructor(status: number, body: { code?: string; tries_left?: number }, retryAfter: string | null, now = Date.now()) {
    const code = body.code && Object.hasOwn(wording, body.code) ? body.code as PairCode : status === 403 ? "forbidden" : status === 429 ? "rate_limited" : "internal";
    super(wording[code]);
    this.name = "PairingError";
    this.code = code;
    this.status = status;
    this.triesLeft = body.tries_left;
    this.rateLimited = status === 429;
    const delay = retryAfter === null ? NaN : /^\d+$/.test(retryAfter) ? Number(retryAfter) * 1000 : Date.parse(retryAfter) - now;
    this.retryAfterMs = Number.isFinite(delay) ? Math.max(0, delay) : undefined;
  }
}
export type HubMeta = Meta;
async function reachable(fetcher: typeof fetch, url: string, init: RequestInit) {
  try { return await fetcher(url, init); }
  catch (error) { if (error instanceof TypeError) throw new PairingError(0, { code: "unreachable" }, null); throw error; }
}
export async function readMeta(fetcher: typeof fetch = fetch): Promise<HubMeta> {
  const r = await reachable(fetcher, "/v1/meta", { cache: "no-store" });
  if (!r.ok) throw Error(`The hub returned a metadata error: ${r.status}`);
  return r.json() as Promise<HubMeta>;
}
export async function claim(code: string, name: string, keyPair: CryptoKeyPair, fetcher: typeof fetch = fetch): Promise<PairReply> {
  const publicKey = base64url(await crypto.subtle.exportKey("spki", keyPair.publicKey));
  const r = await reachable(fetcher, "/v1/pair", { method: "POST", headers: { "Content-Type": "application/json" },
    cache: "no-store", body: JSON.stringify({ code, name, publicKey }) });
  if (!r.ok) throw new PairingError(r.status, await r.json().catch(() => ({})), r.headers.get("Retry-After"));
  return r.json() as Promise<PairReply>;
}
export async function pair(code: string, name: string): Promise<PairReply> {
  const meta = await readMeta();
  const keyPair = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
  const result = await claim(code, name, keyPair);
  if (result.hubId !== meta.hubId) throw Error("The hub changed during pairing; pair again");
  await credentials.save({ hubId: result.hubId, deviceId: result.deviceId, keyPair }, result.vapidKey);
  return result;
}
