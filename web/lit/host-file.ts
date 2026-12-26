/** Files named in an agent’s conversation. */
import type { FileContents, FilePlace } from "../shared/chat.ts";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
import { boxStatus } from "../shared/box-status.ts";
import type { Box } from "../shared/protocol.ts";
import { boxName, boxOffer, boxNote, stoppedNote } from "./boxes.ts";
import type { HubStore } from "./model.ts";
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

export const inBox = (machine: string) =>
  isBoxTarget(machine) && machine !== boxMachine("host");

/** What stands in a picture and a viewer until the box can answer. */
export function fileDelay(
  model: HubStore,
  machine: string,
):
  | {
      frame: string;
      words: string;
      start?: Box;
      heading?: string;
    }
  | undefined {
  if (!inBox(machine)) return;
  const box = model.boxes.find((b) => boxMachine(b.box) === machine);
  const name = box ? boxName(box) : "Box";
  const frame = name + " isn't ready yet";
  if (model.boxSupport?.off)
    return { frame, words: "Boxes are off: " + model.boxSupport.off };
  const status = box && boxStatus(box).status;
  if (status === "running") return;
  if (box && boxOffer(box)?.press === "start")
    return {
      frame: name + " is stopped",
      words: name + " " + stoppedNote(box),
      start: box,
    };
  if (!box || status === "starting" || status === "recovering")
    return { frame, words: frame + ". The file opens when it is." };
  return { frame, heading: name + ".", words: boxNote(box) };
}

export function openAgentFile(
  from: Element,
  machine: string,
  file: Omit<FilePlace, "machine">,
  trigger: HTMLElement,
) {
  // At a desk, typing goes on where it was. A phone's keyboard would come up over the text.
  const at = document.activeElement;
  from.dispatchEvent(
    new CustomEvent<FileSelection>("chat-file", {
      bubbles: true,
      detail: {
        link: { ...file, machine },
        trigger: atDesk() && at instanceof HTMLTextAreaElement ? at : trigger,
      },
    }),
  );
}
