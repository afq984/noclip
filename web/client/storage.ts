/** Shared by page and worker. Notification Ask copies are consumed on app entry. */
export const DATABASE = "hub-client";
export interface Credential {
  hubId: string;
  deviceId: string;
  keyPair: CryptoKeyPair;
}
async function open() {
  return new Promise<IDBDatabase>((resolve, reject) => {
    const r = indexedDB.open(DATABASE, 2);
    r.onupgradeneeded = () => {
      if (!r.result.objectStoreNames.contains("cred")) r.result.createObjectStore("cred");
      if (!r.result.objectStoreNames.contains("push")) r.result.createObjectStore("push");
      else r.transaction!.objectStore("push").clear(); // v1 state was not device-scoped.
      r.result.createObjectStore("push-open");
    };
    r.onsuccess = () => { r.result.onversionchange = () => r.result.close(); resolve(r.result); };
    r.onerror = () => reject(r.error);
    r.onblocked = () => reject(Error("Credential database is blocked"));
  });
}
export async function stored<T>(store: "cred" | "push" | "push-open", operation: "get" | "put" | "clear", value?: T, key: IDBValidKey = "singleton"): Promise<T | undefined> {
  const db = await open();
  try {
    return await new Promise<T | undefined>((resolve, reject) => {
      const tx = db.transaction(store, operation === "get" ? "readonly" : "readwrite");
      const s = tx.objectStore(store);
      const r = operation === "get" ? s.get(key) : operation === "put" ? s.put(value, key) : s.clear();
      tx.oncomplete = () => resolve(operation === "get" ? r.result as T | undefined : undefined);
      tx.onabort = () => reject(tx.error ?? Error("Storage transaction aborted"));
      tx.onerror = () => reject(tx.error);
    });
  } finally { db.close(); }
}
/** Compare and replace in one transaction so an acknowledgement cannot erase renewal. */
export async function acknowledgePush<T>(expected: T, next: T, deviceId: string): Promise<void> {
  const db = await open();
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(["cred", "push"], "readwrite");
      const store = tx.objectStore("push");
      const cred = tx.objectStore("cred").get("singleton");
      cred.onsuccess = () => {
        if ((cred.result as Credential | undefined)?.deviceId !== deviceId) return;
        const request = store.get(deviceId);
        request.onsuccess = () => {
          if (JSON.stringify(request.result) === JSON.stringify(expected)) store.put(next, deviceId);
        };
      };
      tx.oncomplete = () => resolve();
      tx.onabort = () => reject(tx.error ?? Error("Push acknowledgement aborted"));
      tx.onerror = () => reject(tx.error);
    });
  } finally { db.close(); }
}
export async function writePushState<T extends { deviceId: string }>(state: T): Promise<void> {
  const db = await open();
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(["cred", "push"], "readwrite");
      const request = tx.objectStore("cred").get("singleton");
      request.onsuccess = () => {
        if ((request.result as Credential | undefined)?.deviceId !== state.deviceId) { tx.abort(); return; }
        tx.objectStore("push").put(state, state.deviceId);
      };
      tx.oncomplete = () => resolve(); tx.onabort = () => reject(tx.error ?? Error("Device changed during push registration")); tx.onerror = () => reject(tx.error);
    });
  } finally { db.close(); }
}
export const credentials = {
  load: () => stored<Credential>("cred", "get"),
  async save(value: Credential, vapidKey?: string) {
    const db = await open();
    try {
      await new Promise<void>((resolve, reject) => {
        const tx = db.transaction(["cred", "push"], "readwrite");
        tx.objectStore("cred").put(value, "singleton");
        tx.objectStore("push").clear();
        if (vapidKey) tx.objectStore("push").put({ deviceId: value.deviceId, vapidKey, renew: true }, value.deviceId);
        tx.oncomplete = () => resolve();
        tx.onabort = () => reject(tx.error ?? Error("Credential saving aborted"));
        tx.onerror = () => reject(tx.error);
      });
    } finally { db.close(); }
  },
  /** Waits for every open connection to close, and says so when one doesn't at once. */
  async clear(blocked?: () => void) {
    const names = new Set([DATABASE, "hub-lit-v1",
      ...((await indexedDB.databases?.()) ?? []).flatMap(db => db.name ? [db.name] : []),
    ]);
    await Promise.all([...names].map(name => new Promise<void>((resolve, reject) => {
      const request = indexedDB.deleteDatabase(name);
      request.onsuccess = () => resolve(); request.onerror = () => reject(request.error);
      request.onblocked = () => blocked?.();
    })));
    try { globalThis.localStorage?.removeItem("hub-lit-draft-recovery"); } catch { /* Storage may be denied independently of IndexedDB. */ }
  },
};

export interface PushOpen { t: "push.open"; url: string; ask: unknown }
export async function savePushOpen(value: PushOpen) { await stored("push-open", "put", value, value.url); }
/** Durable cold-start hand-off. Matching entry data can be consumed only once. */
export async function consumePushOpen(url = location.href): Promise<PushOpen | undefined> {
  const db = await open();
  try {
    return await new Promise<PushOpen | undefined>((resolve, reject) => {
      const tx = db.transaction("push-open", "readwrite");
      const store = tx.objectStore("push-open"); const request = store.get(url);
      request.onsuccess = () => { store.delete(url); };
      tx.oncomplete = () => resolve(request.result as PushOpen | undefined);
      tx.onabort = () => reject(tx.error); tx.onerror = () => reject(tx.error);
    });
  } finally { db.close(); }
}
