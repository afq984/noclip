/**
 * The mock hub's files with host agents' messages. In the preview the bytes are sent to the
 * preview server (scripts/server.mjs), which also says what it made of them; without one, as in
 * the unit tests, an upload counts as done once it's begun. What a reload of the page would lose,
 * the uploads and the messages that took them, is kept in the tab's storage.
 */
import type { AttachLimits, ChatReply } from "./chat.ts";
import type { SentFile, TranscriptEvent } from "./protocol.ts";

const offered: AttachLimits = { imageBytes: 10 << 20, textBytes: 1 << 20, messageBytes: 20 << 20, perMessage: 10 };

type Kept = { name: string; media: string; bytes: number; width?: number; height?: number };
type Sent = { m: string; key: string; event: Extract<TranscriptEvent, { kind: "user" }> };
type Saved = { blobs: Record<string, Kept>; sent: Sent[] };
type State = Extract<ChatReply, { t: "blob.states" }>["blobs"][number];

const inPage = typeof document !== "undefined";
const stored = "noclip-mock-files";

export class MockFiles {
  /** What welcome offers. Null is a hub that takes no files. */
  limits: AttachLimits | null = offered;
  private saved: Saved = { blobs: {}, sent: [] };
  /** Each address is a new one, as a signature made again is. */
  private turn = 0;
  constructor() {
    if (inPage) this.saved = JSON.parse(sessionStorage.getItem(stored) ?? "null") ?? this.saved;
  }
  private save() {
    if (inPage) sessionStorage.setItem(stored, JSON.stringify(this.saved));
  }
  offer(limits: Partial<AttachLimits> | false) {
    this.limits = limits ? { ...offered, ...limits } : null;
  }
  /** Takes a `blob.begin`: the ID it's to be kept under. */
  begin({ name, media, bytes }: Kept) {
    const letters = "abcdefghijklmnopqrstuvwxyz234567";
    const blob = "blb_" + Array.from(crypto.getRandomValues(new Uint8Array(16)), (n) => letters[n % 32]).join("");
    this.saved.blobs[blob] = { name, media, bytes };
    this.save();
    return blob;
  }
  /** Every upload is gone, as when the hub has removed what was never sent. */
  lose() {
    this.saved.blobs = {};
    this.save();
  }
  private url(blob: string) {
    return `/v1/blob/${blob}?t=${++this.turn}-${Date.now()}`;
  }
  /** Whether the preview server has the bytes, and what it made of them. */
  private async arrived(blob: string) {
    if (!inPage) return true;
    const head = await fetch(`/v1/blob/${blob}`, { method: "HEAD" });
    if (!head.headers.has("x-blob")) return false;
    const kept = this.saved.blobs[blob]!;
    kept.media = head.headers.get("content-type")!;
    const width = Number(head.headers.get("x-width")), height = Number(head.headers.get("x-height"));
    if (width && height) Object.assign(kept, { width, height });
    this.save();
    return true;
  }
  query(blobs: string[]): Promise<State[]> {
    return Promise.all(blobs.map(async (blob): Promise<State> => {
      const kept = this.saved.blobs[blob];
      if (!kept) return { blob, state: "gone" };
      return (await this.arrived(blob))
        ? { blob, state: "ready", ...kept, url: this.url(blob) }
        : { blob, state: "pending" };
    }));
  }
  /** A message's blocks: its files, or why it's refused. */
  take(blocks: { blob: string }[]): SentFile[] | "file_gone" | "too_large" {
    // As the hub does, before it looks for any of them.
    if (blocks.length > (this.limits?.perMessage ?? 0)) return "too_large";
    const files: SentFile[] = [];
    for (const { blob } of blocks) {
      const kept = this.saved.blobs[blob];
      if (!kept) return "file_gone";
      files.push({ blob, ...kept });
    }
    if (files.reduce((n, f) => n + f.bytes, 0) > (this.limits?.messageBytes ?? 0)) return "too_large";
    return files.map((f) => ({ ...f, url: this.url(f.blob) }));
  }
  record(sent: Sent) {
    this.saved.sent.push(sent);
    this.save();
  }
  /** The messages of before a reload, with new addresses. */
  sent(): Sent[] {
    return this.saved.sent.map(({ m, key, event }) => ({
      m,
      key,
      // A message may have comments alone.
      event: { ...event, ...(event.files ? { files: event.files.map((f) => ({ ...f, url: this.url(f.blob) })) } : {}) },
    }));
  }
}
