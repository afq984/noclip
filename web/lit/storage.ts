/** Durable, device-local data. Screen frames deliberately never enter this store. */
export class LocalData {
  private db: Promise<IDBDatabase | undefined> | undefined;
  warning = "";
  private database() {
    return (this.db ??=
      typeof indexedDB === "undefined"
        ? Promise.resolve(undefined)
        : new Promise((resolve) => {
            const request = indexedDB.open("hub-lit-v1", 1);
            request.onupgradeneeded = () =>
              request.result.createObjectStore("data");
            request.onsuccess = () => {
              request.result.onversionchange = () => {
                request.result.close();
                this.db = undefined;
              };
              resolve(request.result);
            };
            request.onerror = () => {
              this.warning = "Device storage unavailable; keep this tab open.";
              resolve(undefined);
            };
          }));
  }
  draftJournal(): Record<string, string> | undefined {
    try {
      if (typeof localStorage === "undefined") return undefined;
      const raw = localStorage.getItem("hub-lit-draft-recovery");
      if (!raw) return undefined;
      const value: unknown = JSON.parse(raw);
      if (!value || typeof value !== "object" || Array.isArray(value))
        return undefined;
      return Object.fromEntries(
        Object.entries(value).filter(
          (entry): entry is [string, string] => typeof entry[1] === "string",
        ),
      );
    } catch {
      return undefined;
    }
  }
  journalDrafts(drafts: Record<string, string>) {
    try {
      if (typeof localStorage !== "undefined")
        localStorage.setItem("hub-lit-draft-recovery", JSON.stringify(drafts));
    } catch {
      this.warning =
        "Draft recovery storage unavailable; allow the draft to save before closing.";
    }
  }
  async get<T>(key: string): Promise<T | undefined> {
    const db = await this.database();
    if (!db) return undefined;
    return new Promise((resolve) => {
      const r = db.transaction("data").objectStore("data").get(key);
      r.onsuccess = () => resolve(r.result as T | undefined);
      r.onerror = () => resolve(undefined);
    });
  }
  async set(key: string, value: unknown): Promise<void> {
    const db = await this.database();
    if (!db) return;
    return new Promise((resolve) => {
      const tx = db.transaction("data", "readwrite");
      tx.objectStore("data").put(value, key);
      tx.oncomplete = () => resolve();
      tx.onerror = () => {
        this.warning = "Device storage is full; keep this tab open.";
        resolve();
      };
      tx.onabort = () => resolve();
    });
  }
}
