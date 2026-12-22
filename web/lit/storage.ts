import { boxPreview } from "../shared/preview.ts";

/** Durable, device-local data. Screen frames deliberately never enter this store.
 * The boxes preview keeps its own copy so Reset never touches anything else. */
/** Said when the store can't be told whose its data is: only a new start with room helps. */
const cantSave =
  "Couldn't save on this device. Free up storage, then close noclip and open it again.";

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
  /** Records what data stored before this was recorded belongs to: its hub ("" if no credential
   * names one) or its device. False if the database takes no write: then nobody can pair, as the
   * next start would take that data for the new pairing's. */
  async adopt(key: "hub" | "device", id: string) {
    if (this.erasing) return false;
    if ((await this.get(key)) === undefined) await this.set(key, id);
    const done =
      !(await this.database()) || (await this.get(key)) !== undefined;
    if (!done) this.warning = cantSave;
    return done;
  }
  /** What is stored that wasn't sent, as "your drafts and 2 unsent messages"; "" for nothing. */
  async unsent() {
    const drafts = Object.values(
      this.draftJournal() ??
        (await this.get<Record<string, string>>("drafts")) ??
        {},
    ).some(Boolean);
    const pending =
      (await this.get<{ state: string; dismissed?: boolean }[]>("pending")) ??
      [];
    const held =
      pending.filter((p) => p.state === "held" && !p.dismissed).length +
      ((await this.get<unknown[]>("heldChat"))?.length ?? 0);
    return [
      drafts ? "your drafts" : "",
      held ? `${held} unsent message${held > 1 ? "s" : ""}` : "",
    ]
      .filter(Boolean)
      .join(" and ");
  }
  /** Makes the store this hub's. What another hub left is deleted before anything reads it, and
   * the answer says what of that was unsent. If it can't be deleted, nothing is read or written. */
  async claim(hub: string): Promise<string> {
    const owner = await this.get<string>("hub");
    if (owner === hub) return "";
    if (owner === undefined) {
      // adopt() names whatever can be written, so nothing is known here: delete nothing.
      if (await this.database()) {
        this.erasing = true;
        this.warning = cantSave;
      }
      return "";
    }
    const lost = await this.unsent();
    const db = await this.database();
    if (!db) return "";
    this.journalDrafts({});
    // One transaction, so that the data never passes to the new hub in part.
    const done = await new Promise<boolean>((resolve) => {
      const tx = db.transaction("data", "readwrite");
      tx.objectStore("data").clear();
      tx.objectStore("data").put(hub, "hub");
      tx.oncomplete = () => resolve(true);
      tx.onerror = tx.onabort = () => {
        console.error(tx.error);
        resolve(false);
      };
    });
    if (!done) {
      this.erasing = true;
      this.warning =
        "Couldn't delete saved data. Close noclip and open it again.";
    }
    return done && lost ? `Deleted ${lost} for the old hub.` : "";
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
  /** False if the database is there and didn't take the write. */
  async set(key: string, value: unknown): Promise<boolean> {
    const db = await this.database();
    if (!db) return true;
    return new Promise((resolve) => {
      const tx = db.transaction("data", "readwrite");
      tx.objectStore("data").put(value, key);
      tx.oncomplete = () => resolve(true);
      tx.onerror = () => {
        this.warning = "Device storage is full; keep this tab open.";
        resolve(false);
      };
      tx.onabort = () => resolve(false);
    });
  }
}
