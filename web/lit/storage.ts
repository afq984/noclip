import { boxPreview } from "../shared/preview.ts";

/** Durable, device-local data. Screen frames deliberately never enter this store.
 * The boxes preview keeps its own copy so Reset never touches anything else. */
export class LocalData {
  private db: Promise<IDBDatabase | undefined> | undefined;
  private name = boxPreview ? "hub-lit-preview" : "hub-lit-v1";
  private journal = `${this.name === "hub-lit-v1" ? "hub-lit" : this.name}-draft-recovery`;
  warning = "";
  /** Set while erasing and after it succeeds: nothing is read or written. */
  private erasing = false;
  private database() {
    if (this.erasing) return Promise.resolve(undefined);
    return (this.db ??=
      typeof indexedDB === "undefined"
        ? Promise.resolve(undefined)
        : new Promise((resolve) => {
            const request = indexedDB.open(this.name, 1);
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
    if (this.erasing) return undefined;
    try {
      if (typeof localStorage === "undefined") return undefined;
      const raw = localStorage.getItem(this.journal);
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
      if (!this.erasing && typeof localStorage !== "undefined")
        localStorage.setItem(this.journal, JSON.stringify(drafts));
    } catch {
      this.warning =
        "Draft recovery storage unavailable; allow the draft to save before closing.";
    }
  }
  /** Stops all reads and writes, for a tab that is about to reload. */
  halt() {
    this.erasing = true;
  }
  /** Deletes everything this store holds on the device: the database first,
   * then the draft journal, so a tab still finishing an edit can't write the
   * journal back. Returns false, and goes on storing, when the database may
   * still be there. */
  async erase() {
    this.erasing = true;
    (await this.db)?.close();
    this.db = undefined;
    const done =
      typeof indexedDB === "undefined" ||
      (await new Promise<boolean>((resolve) => {
        try {
          const request = indexedDB.deleteDatabase(this.name);
          request.onsuccess = () => resolve(true);
          request.onerror = request.onblocked = () => resolve(false);
        } catch {
          resolve(false);
        }
      }));
    if (done) {
      try {
        if (typeof localStorage !== "undefined")
          localStorage.removeItem(this.journal);
      } catch {
        // Unavailable storage holds no journal.
      }
    }
    this.erasing = done;
    return done;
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
