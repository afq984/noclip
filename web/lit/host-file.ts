/** Files of the computer's own, as a host agent's conversation names them. */
import type { FileContents, FilePlace } from "../shared/chat.ts";
import { boxMachine } from "../shared/box-address.ts";
import { atDesk } from "./enter.ts";
import type { FileSelection } from "./file-view.ts";

/** What the hub said of a file that was asked for. */
export type Opened = {
  file: FileContents;
  /** Where a text's bytes are to be had, when the answer leaves them out. */
  content?: string;
  download?: string;
  downloadTTL?: number;
};

const extensions: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
};

/** A name to save a picture as: what was read may not be of the type its path says. */
export function pictureFileName(name: string, media: string) {
  const extension = extensions[media];
  const was = /\.([^.]*)$/.exec(name)?.[1]?.toLowerCase();
  if (
    !extension ||
    was === extension ||
    (was === "jpeg" && extension === "jpg")
  )
    return name;
  return `${was === undefined ? name : name.slice(0, -was.length - 1)}.${extension}`;
}

/** Which picture of a path to show, given the file as it is now and the picture as the agent saw
 * it: the file if it hasn't changed since the text, else what the agent saw, else the file
 * after all. `broken` is the addresses that gave no picture. */
export function choosePicture(
  { file, download }: Opened,
  since: number | undefined,
  seen: FilePlace["seen"],
  broken: ReadonlySet<string> = new Set(),
) {
  const image =
    !file.error &&
    file.kind === "image" &&
    download &&
    !broken.has(download) &&
    download;
  const changed = !!since && !file.error && file.modified > since;
  if (image && !changed) return { show: "file", url: image } as const;
  if (seen && !broken.has(seen.url))
    return { show: "seen", url: seen.url } as const;
  if (image) return { show: "changed", url: image } as const;
  return { show: "none" } as const;
}

/** Has the file view show a file. Only this computer's are listed, a subagent's page included. */
export function openHostFile(
  from: Element,
  file: Omit<FilePlace, "machine">,
  trigger: HTMLElement,
) {
  // At a desk, typing goes on where it was. A phone's keyboard would come up over the text.
  const at = document.activeElement;
  from.dispatchEvent(
    new CustomEvent<FileSelection>("chat-file", {
      bubbles: true,
      detail: {
        link: { ...file, machine: boxMachine("host") },
        trigger: atDesk() && at instanceof HTMLTextAreaElement ? at : trigger,
      },
    }),
  );
}
