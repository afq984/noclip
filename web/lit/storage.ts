import { Signal } from "signal-polyfill";
import { boxPreview } from "../shared/preview.ts";

/** In localStorage, which every page of the app sees. ENDED changes when pages opened before must
 * stop: the pairing ended, or the data went to another hub. WIPING stays while it is deleted. */
export const ENDED = "hub-lit-ended";
const WIPING = "hub-lit-wiping";
function read(key: string) {
  try {
    return globalThis.localStorage?.getItem(key) ?? null;
  } catch {
    return null;
  }
}
function write(key: string, value?: string) {
  try {
    if (value === undefined) globalThis.localStorage?.removeItem(key);
    else globalThis.localStorage?.setItem(key, value);
  } catch {
    // Without localStorage, only this page knows.
  }
}

/** Durable, device-local data. Screen frames deliberately never enter this store.
 * The boxes preview keeps its own copy so Reset never touches anything else. */
/** Said when the store can't be told whose its data is: only a new start with room helps. */
const cantSave =
  "Couldn't save on this device. Free up storage, then close noclip and open it again.";
/** Said of a write that failed or has had no answer, until a write goes through. */
const unsaved = "Couldn't save on this device; keep this tab open.";
/** The limit that Create, Start and Resume give their write: a button that does nothing is
 * worse than a press a reload can lose. Writes that keep typed text have none. */
export const pressLimit = 1000;
/** Said of a message that nothing saved and nothing sent: its field keeps it. With no
 * connection, the field's note would have it go on reconnecting, so this says to send it. */
export const notSentOffline =
  "Not sent: this device couldn't save it. Send it again when you reconnect.";
export const notSentOnline =
  "Not sent: this device couldn't save it. Send it again in a moment.";
export const notSent = (online: boolean) =>
  online ? notSentOnline : notSentOffline;

export class LocalData {
  private db: Promise<IDBDatabase | undefined> | undefined;
  private name = boxPreview ? "hub-lit-preview" : "hub-lit-v1";
  private prefix = this.name === "hub-lit-v1" ? "hub-lit" : this.name;
  private journal = `${this.prefix}-draft-recovery`;
  /** Where a page says which unsent things the user has just taken out, for the others. */
  private removal = `${this.prefix}-removed`;
  private said = new Signal.State("");
  /** What the app says of this store. */
  get warning() {
    return this.said.get();
  }
  set warning(text: string) {
    this.said.set(text);
  }
  /** Set while erasing and after it succeeds: nothing is read or written. */
  private erasing = false;
  private since = read(ENDED);
  private get gone() {
    return this.erasing || this.unfinished || read(ENDED) !== this.since;
  }
  /** A pairing's data is still to be deleted. */
  get unfinished() {
    return read(WIPING) !== null;
  }
  /** Another page has ended the pairing, or given the phone away, since this one loaded. */
  get stale() {
    return !this.unfinished && read(ENDED) !== this.since;
  }
  /** Stops the pages opened before, and keeps this one going. */
  private announce() {
    write(ENDED, `${Date.now()} ${Math.random()}`);
    this.since = read(ENDED);
  }
  /** Starts a pairing's end: nothing is read or written until ended(). */
  end() {
    // To finish an end that was begun, the others have been told.
    if (!this.unfinished) this.announce();
    write(WIPING, "1");
    write(this.journal);
  }
  ended() {
    write(WIPING);
    // Nothing is left to protect.
    this.erasing = false;
    this.warning = "";
  }
  private database() {
    if (this.gone) return Promise.resolve(undefined);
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
    if (this.gone) return undefined;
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
  /** Every tab writes the one journal, so a write says which drafts it changes: what `drafts` has
   * for those `keys` goes in, or comes out, and the rest stays as stored. With no `keys`, `drafts`
   * is the whole of it. */
  journalDrafts(drafts: Record<string, string>, keys?: string[]) {
    try {
      if (this.gone || typeof localStorage === "undefined") return;
      const stored = keys && this.draftJournal();
      let all = drafts;
      if (stored) {
        all = stored;
        for (const key of keys)
          if (drafts[key] === undefined) delete all[key];
          else all[key] = drafts[key];
      }
      localStorage.setItem(this.journal, JSON.stringify(all));
    } catch {
      this.warning =
        "Draft recovery storage unavailable; allow the draft to save before closing.";
    }
  }
  /** The drafts another page has just written or taken out, as its `storage` event tells; a draft
   * taken out has no value. */
  draftsElsewhere(event: {
    key: string | null;
    oldValue: string | null;
    newValue: string | null;
  }): [string, string | undefined][] {
    if (this.gone || event.key !== this.journal || event.newValue === null)
      return [];
    try {
      const was = JSON.parse(event.oldValue ?? "{}"),
        is = JSON.parse(event.newValue);
      return Object.keys({ ...was, ...is })
        .filter((key) => was[key] !== is[key])
        .map((key) => [key, is[key]]);
    } catch {
      return [];
    }
  }
  /** Says which messages and files are gone, by their IDs: the other pages drop them too. */
  tellRemoved(ids: string[]) {
    try {
      if (this.gone || !ids.length || typeof localStorage === "undefined")
        return;
      localStorage.setItem(this.removal, JSON.stringify(ids));
    } catch {
      // A message is still looked up in the database before it's posted.
    }
  }
  /** What another page's `tellRemoved` named, as this page's `storage` event tells. */
  removedElsewhere(event: {
    key: string | null;
    newValue: string | null;
  }): string[] {
    if (this.gone || event.key !== this.removal || event.newValue === null)
      return [];
    try {
      return JSON.parse(event.newValue);
    } catch {
      return [];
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
    // A draft can be only files, which are kept by the draft's key while it has any.
    // New agent's has a record of its own, and so have the starts that weren't answered.
    const form = await this.get<{ text?: string }>("newForm");
    const starts = await this.get<unknown[]>("newStarts");
    const drafts =
      !!form?.text ||
      !!starts?.length ||
      Object.values(
        this.draftJournal() ??
          (await this.get<Record<string, string>>("drafts")) ??
          {},
      ).some(Boolean) ||
      Object.keys((await this.get<object>("boxFiles")) ?? {}).length > 0;
    const pending =
      (await this.get<{ state: string; dismissed?: boolean }[]>("pending")) ??
      [];
    const boxSends = await this.get<{
      messages: { state?: unknown; first?: true; rejected?: string }[];
    }>("boxSends");
    const held =
      pending.filter((p) => p.state === "held" && !p.dismissed).length +
      (boxSends?.messages.filter((m) => !m.state && !m.first && !m.rejected)
        .length ?? 0) +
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
    this.announce();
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
        if (typeof localStorage !== "undefined") {
          localStorage.removeItem(this.journal);
          localStorage.removeItem(this.removal);
        }
      } catch {
        // Unavailable storage holds no journal.
      }
    }
    this.erasing = done;
    return done;
  }
  /** Runs `use` on the database, and once more on a new connection if this one takes nothing
   * any more: a browser may close it, as iOS does to an app in the background. `none` where
   * there is no database, or the pairing is ending. It throws if the second try fails too.
   * Calls begin their transactions in the order they were made, so a later write wins. */
  private async using<T>(none: T, use: (db: IDBDatabase) => Promise<T>) {
    for (let again = false; ; again = true) {
      const opened = this.database();
      try {
        const db = await opened;
        // The end may have come while the database opened.
        if (this.gone) return none;
        if (db) return await use(db);
        if (!again) return none;
        throw new Error("The database didn't open again.");
      } catch (error) {
        if (this.db === opened) this.db = undefined;
        if (again) throw error;
      }
    }
  }
  /** It throws rather than call something that can't be read unsaved. */
  get<T>(key: string): Promise<T | undefined> {
    return this.using<T | undefined>(
      undefined,
      (db) =>
        new Promise((resolve) => {
          const r = db.transaction("data").objectStore("data").get(key);
          r.onsuccess = () => resolve(r.result as T | undefined);
          r.onerror = () => resolve(undefined);
        }),
    );
  }
  removePages(machine: string) {
    const prefix = "page:" + machine;
    return this.write((store) =>
      store.delete(IDBKeyRange.bound(prefix + "/", prefix + "0", false, true)),
    );
  }
  /** False if the database is there and didn't take the write. It never throws. It waits for
   * the write however long that takes, unless the caller gives a `limit` in milliseconds: then
   * it answers false after that, and the write may still be taken later. */
  set(key: string, value: unknown, limit?: number): Promise<boolean> {
    return this.write((store) => store.put(value, key), limit);
  }
  /** Stores what `change` makes of what is stored, in one transaction, so that another tab's
   * write comes before it or after it. Else as `set`. */
  update<T>(key: string, change: (stored: T | undefined) => T, limit?: number) {
    return this.write((store, step) => {
      const read = store.get(key);
      read.onsuccess = step(() => store.put(change(read.result), key));
    }, limit);
  }
  /** As `update`, of several values at once: `change` is given what is stored under `keys`, and
   * says what to store under which. */
  rewrite(
    keys: string[],
    change: (stored: Record<string, unknown>) => Record<string, unknown>,
  ) {
    return this.write((store, step) => {
      const stored: Record<string, unknown> = {};
      let left = keys.length;
      for (const key of keys) {
        const read = store.get(key);
        read.onsuccess = step(() => {
          stored[key] = read.result;
          if (--left) return;
          for (const [at, value] of Object.entries(change(stored)))
            store.put(value, at);
        });
      }
    });
  }
  /** `step` makes a callback of the work's: what it throws aborts the write, which then answers
   * false. Thrown out of the callback it would abort too, and be an error of the page's. */
  private write(
    work: (
      store: IDBObjectStore,
      step: (does: () => void) => () => void,
    ) => void,
    limit?: number,
  ): Promise<boolean> {
    const written = this.using(
      true,
      (db) =>
        new Promise<boolean>((resolve) => {
          const tx = db.transaction("data", "readwrite");
          work(tx.objectStore("data"), (does) => () => {
            try {
              does();
            } catch (error) {
              // To the user it couldn't save; a fault in the change itself must show too.
              console.error(error);
              tx.abort();
            }
          });
          tx.oncomplete = () => {
            if (this.warning === unsaved) this.warning = "";
            resolve(true);
          };
          tx.onerror = () => {
            this.warning = "Device storage is full; keep this tab open.";
            resolve(false);
          };
          // A store with no room aborts.
          tx.onabort = () => {
            this.warning ||= unsaved;
            resolve(false);
          };
        }),
    );
    return new Promise((resolve) => {
      const failed = () => {
        this.warning = unsaved;
        resolve(false);
      };
      const timer = limit === undefined ? undefined : setTimeout(failed, limit);
      void written.then(
        (done) => {
          clearTimeout(timer);
          resolve(done);
        },
        () => {
          clearTimeout(timer);
          failed();
        },
      );
    });
  }
}
