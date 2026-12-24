import type { ClientMessage, HubMessage } from "../shared/protocol.ts";

/** Why an upload failed: the hub's code, or "failed". `lost` says that no answer came, so the
 * hub may have the file; `blob` is then the ID it would have it under. */
export class UploadError extends Error {
  readonly lost: boolean;
  readonly blob: string | undefined;
  constructor(code: string, lost = false, blob?: string) {
    super(code);
    this.lost = lost;
    this.blob = blob;
  }
}

/** What the hub says it kept: a picture's metadata is stripped, so this can differ from what was
 * sent. */
export type Uploaded = {
  blob: string;
  media?: string;
  bytes?: number;
  width?: number;
  height?: number;
};

/** Sends a file to the hub: `blob.begin`, then a PUT of its bytes. */
export async function uploadFile(
  file: File,
  {
    request,
    id,
    signal,
    progress,
  }: {
    request: (
      message: ClientMessage & { id: string },
    ) => Promise<HubMessage | undefined>;
    id: () => string;
    signal: AbortSignal;
    progress: (percent: number) => void;
  },
): Promise<Uploaded> {
  const sha256 = Array.from(
    new Uint8Array(
      await crypto.subtle.digest("SHA-256", await file.arrayBuffer()),
    ),
    (n) => n.toString(16).padStart(2, "0"),
  ).join("");
  if (signal.aborted) throw new UploadError("failed");
  const reply = await request({
    t: "blob.begin",
    id: id(),
    name: file.name,
    media: file.type,
    bytes: file.size,
    sha256,
  });
  if (signal.aborted) throw new UploadError("failed");
  if (reply?.t !== "blob.ready")
    throw new UploadError(reply?.t === "err" ? reply.code : "failed", !reply);
  if (!/^\/v1\/blob\/blb_[a-z2-7]{16}\?u=/.test(reply.put))
    throw new UploadError("failed");
  const { put: url, blob } = reply;
  return new Promise<Uploaded>((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    const stop = () => xhr.abort();
    signal.addEventListener("abort", stop, { once: true });
    xhr.open("PUT", url);
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable)
        progress(Math.round((ev.loaded / ev.total) * 100));
    };
    xhr.onload = () => {
      let said: Partial<Uploaded> & { code?: string } = {};
      try {
        said = JSON.parse(xhr.responseText) as typeof said;
      } catch {
        /* no body to read */
      }
      if (xhr.status === 201) resolve({ ...said, blob });
      else reject(new UploadError(said.code ?? "failed"));
    };
    xhr.onerror = xhr.onabort = () =>
      reject(new UploadError("failed", true, blob));
    xhr.onloadend = () => signal.removeEventListener("abort", stop);
    xhr.send(file);
  });
}
