import type { ClientMessage, HubMessage } from "../shared/protocol.ts";
import { credentials } from "./storage.ts";

export function base64url(bytes: ArrayBuffer | Uint8Array): string {
  return btoa(String.fromCharCode(...new Uint8Array(bytes))).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}
export function unbase64url(value: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(atob(value.replaceAll("-", "+").replaceAll("_", "/")), c => c.charCodeAt(0));
}
export function signedBytes(hubId: string, origin: string, nonce: string, deviceId: string): Uint8Array<ArrayBuffer> {
  return new TextEncoder().encode(`hub-ws-auth-v1\n${hubId}\n${origin}\n${nonce}\n${deviceId}`);
}
export async function sign(key: CryptoKey, hubId: string, origin: string, nonce: string, deviceId: string): Promise<string> {
  return base64url(await crypto.subtle.sign({ name: "ECDSA", hash: "SHA-256" }, key, signedBytes(hubId, origin, nonce, deviceId)));
}
export type Authenticate = (hello: Extract<HubMessage, { t: "hello" }>) => Promise<Extract<ClientMessage, { t: "auth" }>>;
export function realAuth(shell: string, origin = location.origin): Authenticate {
  return async hello => {
    const cred = await credentials.load();
    if (!cred || cred.hubId !== hello.hubId) throw Error("Pairing required for this hub");
    return { t: "auth", proto: 4, device: cred.deviceId, shell,
      sig: await sign(cred.keyPair.privateKey, cred.hubId, origin, hello.nonce, cred.deviceId) };
  };
}
export const mockAuth: Authenticate = async () => ({ t: "auth", proto: 4, device: "dev_phone", sig: "", shell: "mock" });
