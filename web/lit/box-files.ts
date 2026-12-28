import { Signal } from "signal-polyfill";
import type { Agent, Box, SentFile } from "../shared/protocol.ts";
import { uuid4 } from "../shared/uuid.ts";
import { newDraft } from "./agent-start.ts";
import { boxOf } from "./boxes.ts";
import { goesAlone, isCommand, named } from "./commands.ts";
import { reportOf } from "./harness.ts";
import { asksPicker } from "./composer-line.ts";
import type { HubStore } from "./model.ts";
import { UploadError, uploadFile, type Uploaded } from "./upload.ts";

export type FileError =
  | "failed"
  /** Its upload hadn't finished when the app was closed, or the hub no longer has it. */
  | "lost"
  | "too_large"
  /** With the files before it, too much for one message. */
  | "total"
  | "bad_type"
  | "folder"
  | "storage_full";

/** A file in the draft of a message to an agent. */
export type BoxFile = {
  id: string;
  name: string;
  media: string;
  bytes: number;
  width?: number | undefined;
  height?: number | undefined;
  /** The hub's ID, once it has the file. */
  blob?: string | undefined;
  state: "waiting" | "uploading" | "ready" | "error";
  error?: FileError | undefined;
  progress: number;
  /** What's sent again after a broken connection. Kept on the device until the hub has it, so
   * that the upload outlasts the page. */
  file?: File | undefined;
};

/** What was pasted, dropped or picked: a folder can't be sent, and says so. */
export type Added = File | { folder: string };

export type SavedBoxFiles = Record<
  string,
  Pick<
    BoxFile,
    | "id"
    | "name"
    | "media"
    | "bytes"
    | "width"
    | "height"
    | "blob"
    | "error"
    | "file"
  >[]
>;

const older =
  "was started before it could take files. Restart this box once, after its agents are done.";

export function copyFailure(
  code: string | undefined,
  label: string,
  prefix: "Not sent" | "Couldn't start",
) {
  switch (code) {
    case "old_box":
      return `${prefix}: box ${label} ${older}`;
    case "no_room":
      return `${prefix}: there's no room in box ${label}.`;
    case "copy_timeout":
      return `${prefix}: copying the files took too long.`;
    case "copy_failed":
      return `${prefix}: the file couldn't be copied into box ${label}.`;
  }
}

/** Stopped boxes can hold drafts. Only an open router tells us about the
 * running program. Before a place is chosen the draft can go anywhere. */
function offer(m: HubStore, box: Box | undefined, kind: string | undefined) {
  const h = reportOf(m, kind);
  const limits = m.boxSupport?.attach;
  // Earlier hubs have no files report, and only take files on Host.
  const host = box
    ? box.kind === "host"
    : m.boxes.some((b) => b.kind === "host");
  const capable =
    h?.files ??
    (host && !m.boxSupport?.harnesses.some((r) => r.files !== undefined));
  const paperclip = !!limits && capable;
  const why = !limits
    ? "This hub doesn't take files"
    : !capable
      ? `${h?.name ?? "This agent"} can't take files here.`
      : box && !host && box.phase === "running" && !box.router && !box.filesIn
        ? `Box ${box.label} ${older}`
        : "";
  const where = box && !host ? `Copied into box ${box.label}. ` : "";
  const below =
    why ||
    `${where}Images up to ${limits!.imageBytes >> 20} MB, text files up to ${limits!.textBytes >> 20} MB`;
  return { paperclip, why, below };
}

export const agentFiles = (m: HubStore, a: Agent | undefined) =>
  offer(m, boxOf(m, a), a?.kind);
export const takesFiles = (m: HubStore, a: Agent | undefined) =>
  !!boxOf(m, a) && !agentFiles(m, a).why;

export function startFiles(m: HubStore) {
  const place = m.agentStart.place(m);
  return offer(
    m,
    m.boxes.find((b) => b.box === place?.box),
    m.agentStart.pick(m)?.harness,
  );
}
export const startTakesFiles = (m: HubStore) => !startFiles(m).why;

/** What's drawn as a picture. The hub says what it found in a file. */
export const isPicture = (media: string) =>
  /^image\/(png|jpeg|gif|webp)$/.test(media);

/** What was dropped or pasted. A folder comes as a file too, and only its entry tells. */
export function dropped(data: DataTransfer): Added[] {
  const folders = new Set(
    [...data.items].flatMap((item) => {
      const entry = item.webkitGetAsEntry?.();
      return entry?.isDirectory ? [entry.name] : [];
    }),
  );
  return [...data.files].map((file) =>
    folders.has(file.name) ? { folder: file.name } : file,
  );
}

export function pastesFiles(data: DataTransfer) {
  const files = [...data.files];
  if (!files.length) return false;
  // Copied cells come with a picture of themselves, and copied files with their paths.
  const text = data.getData("text/plain").trim();
  const paths = text
    .split(/\r?\n/)
    .every((line) =>
      files.some(
        (f) => line.endsWith(f.name) || line.endsWith(encodeURI(f.name)),
      ),
    );
  return !text || paths;
}

const endings: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
};

/** What stands under the field of an agent about the files in its draft, if anything.
 * `asked` is what's open: the message waits behind it, as a file can't be part of an answer. */
export function filesHint(
  m: HubStore,
  a: Agent,
  asked: "question" | "plan" | undefined,
) {
  const key = m.draftKey;
  const files = a.box ? m.boxFiles.of(key) : [];
  // A box's refusal has its own line even while the send hint is hidden.
  const notice =
    m.boxSupport?.attach && boxOf(m, a)?.kind === "host"
      ? m.boxFiles.notice(key)
      : "";
  if (notice) return notice;
  // A command goes without them, whatever they're at.
  if (!files.length || goesAlone(m.draft, m.commands.taken(m, a))) return;
  if (!takesFiles(m, a)) return agentFiles(m, a).why;
  const trouble = troubleHint(m, files);
  if (trouble) return trouble;
  const uploads = files.filter((f) => f.state !== "ready").length;
  if (uploads)
    return m.online
      ? `Waiting for ${uploads} upload${uploads === 1 ? "" : "s"}`
      : offlineHint;
  if (asked) return `With a file, it goes in once the ${asked} is answered`;
}

const offlineHint = "Offline. You can send files when you reconnect.";

/** More files than the hub takes with one message: "Edit" and "Start again…" put a message's
 * files beside those that are there. */
export const tooManyFiles = (m: HubStore, files: unknown[]) =>
  files.length > (m.boxSupport?.attach?.perMessage ?? Infinity);

/** What to do about a file that failed or can't be sent, or about too many. */
function troubleHint(m: HubStore, files: BoxFile[]) {
  const error = files.find((f) => f.error)?.error;
  if (error === "failed")
    return "Retry or remove the file that wasn't uploaded";
  if (error === "lost") return "Remove the file that wasn't uploaded";
  if (error === "total")
    return `Too much for one message · max ${(m.boxSupport?.attach?.messageBytes ?? 0) >> 20} MB`;
  if (error === "storage_full") return "No room left on the hub";
  if (error) return "Remove the file that can't be sent";
  if (tooManyFiles(m, files))
    return `Too many files · max ${m.boxSupport!.attach!.perMessage} per message`;
}

/** What stands above Start about the files on New agent, if anything (host-files-ux.md):
 * one line, the first that's true. */
export function startFilesHint(m: HubStore, text: string) {
  const notice = m.boxFiles.notice(newDraft);
  if (notice) return notice;
  const files = m.boxFiles.of(newDraft);
  if (!files.length) return;
  if (!startTakesFiles(m)) return startFiles(m).why;
  const trouble = troubleHint(m, files);
  if (trouble) return trouble;
  if (!m.online) return offlineHint;
  if (!text.trim()) return "Add a few words: they give the agent its name.";
  // `/model` alone opens the picker, and sends nothing.
  const harness = reportOf(m, m.agentStart.pick(m)?.harness);
  if (
    isCommand(text.trim(), named(harness?.commands)) &&
    !(harness?.models && asksPicker(text.trim()))
  )
    return "Files can't go with a command. Remove them.";
  const uploads = files.filter((f) => f.state !== "ready").length;
  if (uploads)
    return `Waiting for ${uploads} upload${uploads === 1 ? "" : "s"}`;
}

/** Errors that no retry changes. */
const final = new Set<FileError | undefined>([
  "too_large",
  "bad_type",
  "folder",
  "storage_full",
]);
/** How often an upload that got no answer is tried again while connected. */
const retries = 3;
/** How long a notice stays. */
const noticed = 4_000;

export class BoxFiles {
  private trays = new Signal.State<Record<string, BoxFile[]>>({});
  /** What the hub last said of each upload, above all where to get it; null: it has none. */
  private infos = new Signal.State(new Map<string, SentFile | null>());
  private notices = new Signal.State<Record<string, { text: string }>>({});
  private attempts = new Map<string, AbortController>();
  private tries = new Map<string, number>();
  /** The IDs of uploads that got no answer: the hub may have them. */
  private unanswered = new Map<string, string>();
  private timers = new Set<ReturnType<typeof setTimeout>>();
  /** The minute of the last pasted picture, and how many it has had. */
  private pasted = { minute: "", count: 0 };
  /** The files this tab has put in a tray and not yet seen stored, and those it has taken out:
   * what it knows better than the store, which other tabs write too. */
  private added = new Set<string>();
  /** Those that have gone with their draft to another key, and aren't yet stored there. */
  private moved = new Set<string>();
  private removed = new Set<string>();
  /** The last write of the trays, for a reload to wait for. */
  saved: Promise<unknown> = Promise.resolve();

  of(key: string) {
    return this.trays.get()[key] ?? [];
  }
  /** The drafts that have files. */
  get keys() {
    return Object.keys(this.trays.get());
  }
  notice(key: string) {
    return this.notices.get()[key]?.text ?? "";
  }
  info(blob: string) {
    return this.infos.get().get(blob) ?? undefined;
  }
  /** Where a file is now: as the hub last said, else at the address that came with it. */
  address(blob: string, url?: string) {
    const said = this.infos.get().get(blob);
    return said === undefined ? url : said?.url;
  }

  private set(key: string, files: BoxFile[]) {
    const { [key]: _, ...rest } = this.trays.get();
    this.trays.set(files.length ? { ...rest, [key]: files } : rest);
  }
  private find(key: string, id: string) {
    return this.of(key).find((f) => f.id === id);
  }
  private patch(key: string, id: string, changes: Partial<BoxFile>) {
    if (!this.find(key, id)) return;
    this.set(
      key,
      this.of(key).map((f) => (f.id === id ? { ...f, ...changes } : f)),
    );
  }
  /** Stores this tab's trays among the others': a file another tab has added stays, and one
   * that another has taken out stays out. */
  private save(model: HubStore) {
    const mine = Object.entries(this.trays.get()),
      added = [...this.added],
      moved = [...this.moved];
    // What the hub has is kept by its ID; what it doesn't have yet is kept whole.
    const row = (
      { state, progress, file, blob, ...kept }: BoxFile,
      whole: boolean,
    ) => ({
      ...kept,
      ...(blob
        ? { blob }
        : whole && file && !final.has(kept.error)
          ? { file }
          : {}),
    });
    const merged =
      (whole: boolean) =>
      (stored: SavedBoxFiles = {}): SavedBoxFiles => {
        const trays = new Map(mine);
        // A moved file goes under its new key, unless another tab has taken it out.
        const anywhere = new Set(
          Object.values(stored).flatMap((files) => files.map((f) => f.id)),
        );
        return Object.fromEntries(
          Object.keys({ ...stored, ...Object.fromEntries(mine) }).flatMap(
            (key) => {
              const theirs = stored[key] ?? [],
                ours = trays.get(key) ?? [];
              const files = [
                ...ours
                  .filter(
                    (f) =>
                      added.includes(f.id) ||
                      theirs.some((t) => t.id === f.id) ||
                      (moved.includes(f.id) && anywhere.has(f.id)),
                  )
                  .map((f) => row(f, whole)),
                ...theirs.filter(
                  (t) =>
                    !this.removed.has(t.id) &&
                    !moved.includes(t.id) &&
                    !ours.some((f) => f.id === t.id),
                ),
              ];
              return files.length ? [[key, files]] : [];
            },
          ),
        );
      };
    this.saved = model.storage
      .update("boxFiles", merged(true))
      // No room for the files themselves: the rest still gets written.
      .then((done) => done || model.storage.update("boxFiles", merged(false)))
      .then((done) => {
        if (!done) return;
        for (const id of added) this.added.delete(id);
        for (const id of moved) this.moved.delete(id);
      });
  }
  restore(saved: SavedBoxFiles | undefined) {
    this.trays.set(
      Object.fromEntries(
        Object.entries(saved ?? {}).map(([key, files]) => [
          key,
          files.map((f): BoxFile => {
            const error = final.has(f.error)
              ? f.error
              : f.blob || f.file
                ? undefined
                : "lost";
            return {
              ...f,
              error,
              state: error ? "error" : f.blob ? "ready" : "waiting",
              progress: !error && f.blob ? 100 : 0,
            };
          }),
        ]),
      ),
    );
  }

  /** Shows a draft only these of the files kept for it. The others stay kept. */
  only(key: string, ids: string[]) {
    this.set(
      key,
      this.of(key).filter((f) => ids.includes(f.id)),
    );
  }
  /** New agent's draft lists its files. */
  private listed(model: HubStore, key: string) {
    if (key === newDraft) model.agentStart.saveDraft(model);
  }
  /** A draft that goes on under another key. */
  move(model: HubStore, from: string, to: string) {
    const files = this.of(from);
    if (!files.length) return;
    for (const { id } of files) {
      this.abort(id);
      this.moved.add(id);
    }
    this.set(from, []);
    this.set(to, [
      ...this.of(to),
      ...files.map((f) =>
        f.state === "uploading" ? { ...f, state: "waiting" as const } : f,
      ),
    ]);
    this.fit(model, to);
  }
  add(model: HubStore, key: string, added: Added[]) {
    const limits = model.boxSupport?.attach;
    if (!limits || !added.length) return;
    const room = Math.max(0, limits.perMessage - this.of(key).length);
    if (added.length > room)
      this.say(
        key,
        `Only ${limits.perMessage} files per message. ${added.length - room} weren't added.`,
      );
    const files = added.slice(0, room).map((one): BoxFile => {
      const at = { id: uuid4(), progress: 0 };
      if (!(one instanceof File))
        return {
          ...at,
          name: one.folder,
          media: "",
          bytes: 0,
          state: "error",
          error: "folder",
        };
      // A file over the text's limit that isn't said to be text may be a picture: the hub,
      // which reads it, says.
      const big =
        one.size > limits.imageBytes ||
        (one.type.startsWith("text/") && one.size > limits.textBytes);
      return {
        ...at,
        name: one.name,
        media: one.type,
        bytes: one.size,
        file: one,
        ...(big
          ? { state: "error", error: "too_large" }
          : { state: "waiting" }),
      };
    });
    for (const f of files) this.added.add(f.id);
    this.set(key, [...this.of(key), ...files]);
    this.listed(model, key);
    this.fit(model, key);
  }
  /** A paste into the message field. False where the clipboard's text is what was meant. */
  paste(model: HubStore, key: string, data: DataTransfer) {
    if (!pastesFiles(data)) return false;
    this.add(
      model,
      key,
      dropped(data).map((one) => this.named(one)),
    );
    return true;
  }
  /** A picture from the clipboard has no name of its own: the browser calls each one image.png. */
  private named(one: Added) {
    if (!(one instanceof File) || !/^image\.\w+$/.test(one.name)) return one;
    const ending = endings[one.type];
    if (!ending) return one;
    const minute = new Date().toTimeString().slice(0, 5);
    const count = this.pasted.minute === minute ? this.pasted.count + 1 : 1;
    this.pasted = { minute, count };
    return new File(
      [one],
      `Pasted image ${minute}${count > 1 ? ` (${count})` : ""}.${ending}`,
      { type: one.type },
    );
  }
  /** A short word under a draft's field, about its files. */
  say(key: string, text: string) {
    const notice = { text };
    this.notices.set({ ...this.notices.get(), [key]: notice });
    this.later(text.endsWith(older) ? 10_000 : noticed, () => {
      const { [key]: current, ...rest } = this.notices.get();
      if (current === notice) this.notices.set(rest);
    });
  }
  private later(ms: number, then: () => void) {
    const timer = setTimeout(() => {
      this.timers.delete(timer);
      then();
    }, ms);
    this.timers.add(timer);
  }
  /** After any change of what's in a draft: marks what is too much for one message, in the
   * order added, lets back in what fits again, saves, and begins what waits. */
  private fit(model: HubStore, key: string) {
    const limit = model.boxSupport?.attach?.messageBytes ?? Infinity;
    let sum = 0;
    for (const f of this.of(key)) {
      if (final.has(f.error)) continue;
      sum += f.bytes;
      if (sum > limit && f.error !== "total") {
        this.abort(f.id);
        this.patch(key, f.id, { state: "error", error: "total" });
      } else if (sum <= limit && f.error === "total")
        this.patch(
          key,
          f.id,
          f.blob
            ? { state: "ready", error: undefined, progress: 100 }
            : f.file
              ? { state: "waiting", error: undefined }
              : { error: "lost" },
        );
    }
    this.save(model);
    this.start(model);
  }
  private abort(id: string) {
    this.attempts.get(id)?.abort();
    this.attempts.delete(id);
  }
  remove(model: HubStore, key: string, id: string) {
    model.storage.tellRemoved([id]);
    this.takeOut(model, key, [id]);
    this.listed(model, key);
  }
  /** Takes out what another tab's user has removed or sent. */
  removedElsewhere(model: HubStore, ids: string[]) {
    for (const [key, files] of Object.entries(this.trays.get())) {
      const gone = files.filter((f) => ids.includes(f.id));
      if (gone.length)
        this.takeOut(
          model,
          key,
          gone.map((f) => f.id),
        );
    }
  }
  private takeOut(model: HubStore, key: string, ids: string[]) {
    for (const id of ids) {
      this.abort(id);
      this.removed.add(id);
      this.tries.delete(id);
      this.unanswered.delete(id);
    }
    this.set(
      key,
      this.of(key).filter((f) => !ids.includes(f.id)),
    );
    this.fit(model, key);
  }
  retry(model: HubStore, key: string, id: string) {
    if (!this.find(key, id)?.file) return;
    this.tries.delete(id);
    this.patch(key, id, { state: "waiting", error: undefined });
    void this.upload(model, key, id);
  }
  /** Begins every upload that waits, if there's a connection. */
  private start(model: HubStore) {
    for (const [key, files] of Object.entries(this.trays.get()))
      for (const f of files)
        if (f.state === "waiting") void this.upload(model, key, f.id);
  }
  private async upload(model: HubStore, key: string, id: string) {
    const f = this.find(key, id);
    if (!f?.file || f.state !== "waiting" || this.attempts.has(id)) return;
    if (!model.online || !model.authenticated) return;
    const abort = new AbortController();
    this.attempts.set(id, abort);
    this.patch(key, id, { state: "uploading", progress: 0 });
    try {
      // The answer to the last try was lost: the hub may have the file already.
      const had = this.unanswered.get(id);
      let up: Uploaded | undefined;
      if (had) {
        await this.query(model, [had]);
        up = this.info(had);
        this.unanswered.delete(id);
      }
      up ??= await uploadFile(f.file, {
        request: (message) => model.askRequest(message),
        id: () => model.id(),
        signal: abort.signal,
        progress: (progress) => {
          if (!abort.signal.aborted) this.patch(key, id, { progress });
        },
      });
      if (abort.signal.aborted) return;
      this.tries.delete(id);
      this.patch(key, id, {
        state: "ready",
        progress: 100,
        blob: up.blob,
        media: up.media ?? f.media,
        bytes: up.bytes ?? f.bytes,
        width: up.width,
        height: up.height,
      });
      this.fit(model, key);
      void this.query(model, [up.blob]);
    } catch (error) {
      if (abort.signal.aborted) return;
      this.failed(
        model,
        key,
        id,
        error instanceof UploadError ? error : new UploadError("failed"),
      );
    } finally {
      if (this.attempts.get(id) === abort) this.attempts.delete(id);
    }
  }
  /** A broken connection or a restart of the hub is no failure: the upload starts again. */
  private failed(model: HubStore, key: string, id: string, error: UploadError) {
    if (error.lost) {
      if (error.blob) this.unanswered.set(id, error.blob);
      // With the connection gone, the next welcome starts it.
      if (!model.online) this.patch(key, id, { state: "waiting" });
      else {
        const tries = (this.tries.get(id) ?? 0) + 1;
        this.tries.set(id, tries);
        if (tries > retries)
          this.patch(key, id, { state: "error", error: "failed" });
        else {
          this.patch(key, id, { state: "waiting" });
          this.later(2_000 * tries, () => void this.upload(model, key, id));
        }
      }
    } else {
      const code = error.message;
      this.patch(key, id, {
        state: "error",
        error:
          code === "too_large" || code === "bad_type" || code === "storage_full"
            ? code
            : "failed",
      });
    }
    this.save(model);
  }

  /** A new connection: what waits is uploaded, and the hub is asked about what it had. */
  welcome(model: HubStore) {
    this.tries.clear();
    const had = [
      ...Object.values(this.trays.get()).flat(),
      ...model.boxSends.all.flatMap((m) => m.files ?? []),
    ].flatMap((f) => f.blob ?? []);
    void this.query(model, [...new Set(had)]);
    this.start(model);
  }
  /** A file's address ends within a day, and a page stays open for longer: asks for a new one,
   * which `address` then gives. False: no answer. */
  renew(model: HubStore, blob: string) {
    return this.query(model, [blob]);
  }
  /** Whether the hub answered for all of them. */
  private async query(model: HubStore, blobs: string[]) {
    let answered = true;
    for (let at = 0; at < blobs.length; at += 20) {
      const reply = await model.askRequest({
        t: "blob.query",
        id: model.id(),
        blobs: blobs.slice(at, at + 20),
      });
      if (reply?.t !== "blob.states") {
        answered = false;
        continue;
      }
      const infos = new Map(this.infos.get());
      for (const { state, ...said } of reply.blobs)
        if (state === "ready") {
          const { blob, name = "", media = "", bytes = 0, ...more } = said;
          infos.set(blob, { blob, name, media, bytes, ...more });
        } else {
          infos.set(said.blob, null);
          this.gone(said.blob);
        }
      this.infos.set(infos);
      this.save(model);
    }
    return answered;
  }
  private gone(blob: string) {
    for (const [key, files] of Object.entries(this.trays.get()))
      for (const f of files)
        if (f.blob === blob)
          this.patch(key, f.id, {
            state: "error",
            error: "lost",
            blob: undefined,
          });
  }

  /** The draft's files as a message has them. Undefined while one isn't ready. */
  ready(key: string): SentFile[] | undefined {
    const files = this.of(key);
    if (files.some((f) => f.state !== "ready")) return;
    return files.map(({ blob, name, media, bytes, width, height }) => ({
      blob: blob!,
      name,
      media,
      bytes,
      ...(width ? { width } : {}),
      ...(height ? { height } : {}),
    }));
  }
  /** The draft's files for the message that takes them. Undefined while one isn't ready. */
  take(model: HubStore, key: string): SentFile[] | undefined {
    const sent = this.ready(key);
    if (sent) this.went(model, key, sent);
    return sent;
  }
  /** Takes out of a draft what a message has gone with. Those a saved draft still names (`keep`)
   * stay stored for it. */
  went(model: HubStore, key: string, sent: SentFile[], keep: string[] = []) {
    const gone = new Set(sent.map((f) => f.blob));
    const taken = this.of(key).filter((f) => f.blob && gone.has(f.blob));
    const over = taken.map((f) => f.id).filter((id) => !keep.includes(id));
    for (const id of over) this.removed.add(id);
    model.storage.tellRemoved(over);
    this.set(
      key,
      this.of(key).filter((f) => !taken.includes(f)),
    );
    this.save(model);
  }
  /** A message's files back into a draft, ahead of what has been added since. */
  putBack(model: HubStore, key: string, files: SentFile[]) {
    const there = new Set(this.of(key).map((f) => f.blob));
    const back = files
      .filter((f) => !there.has(f.blob))
      .map(({ url, ...f }): BoxFile => {
        return { ...f, id: uuid4(), state: "ready", progress: 100 };
      });
    for (const f of back) this.added.add(f.id);
    this.set(key, [...back, ...this.of(key)]);
    this.fit(model, key);
    void this.query(
      model,
      files.map((f) => f.blob),
    );
  }

  /** The app is going: what's kept is the next run's. */
  stop() {
    for (const abort of this.attempts.values()) abort.abort();
    this.attempts.clear();
    this.timers.forEach(clearTimeout);
    this.timers.clear();
  }
  reset() {
    this.stop();
    this.tries.clear();
    this.unanswered.clear();
    this.added.clear();
    this.moved.clear();
    this.removed.clear();
    this.pasted = { minute: "", count: 0 };
    this.trays.set({});
    this.infos.set(new Map());
    this.notices.set({});
  }
}
