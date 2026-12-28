import { commentChip } from "./comment-list.ts";
import { commentsOf } from "./comments.ts";
import { attachmentName } from "../shared/chat.ts";
import { html, nothing } from "lit";
import { ref } from "lit/directives/ref.js";
import { ifDefined } from "lit/directives/if-defined.js";
import type { Agent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { chatDeliveryHint } from "./chat-model.ts";
import type { UploadChip } from "./chat-model.ts";
import { fileSize } from "./attachments.ts";
import { newDraft } from "./agent-start.ts";
import {
  isPicture,
  startFiles,
  agentFiles,
  type BoxFile,
  type FileError,
} from "./box-files.ts";
import { icon } from "./icons.ts";
import { atDesk, cameByItself } from "./enter.ts";
import { time } from "./presentation.ts";

export function chatSwitch(m: HubStore) {
  const a = m.agent;
  if (!a?.chat || a.chat.reason === "ended") return nothing;
  const switching = m.chat.switching;
  const pending = switching?.target;
  const busy = pending !== undefined && !switching?.acknowledged;
  const on = pending ?? m.chat.on;
  const disabled =
    a.chat.state === "unavailable" || !m.online || pending !== undefined;
  const name = a.label || a.name;
  const machine = m.machines.find((machine) => machine.m === a.m)?.label ?? a.m;
  const error = switching?.error;
  const status = !m.online
    ? "Offline · needs the hub"
    : pending !== undefined
      ? busy
        ? html`<span class="spinner"></span>Turning ${pending ? "on" : "off"}…`
        : ""
      : error
        ? `Couldn't turn chat ${on ? "off" : "on"}: ${error}. Try again.`
        : a.chat.reason === "no_hooks"
          ? html`Needs the hub hooks: run
              <code>noclip integrations install</code> on ${machine}. Codex
              agents connect after their first turn.`
          : a.chat.reason === "codex_daemon"
            ? html`Not available for Codex in daemon mode: start it with
                <code>codex --no-daemon</code>.`
            : a.chat.reason === "agy_chat"
              ? "Not available for Antigravity agents yet."
              : on && a.chat.since
                ? `On since ${time(a.chat.since)} · ${a.chat.unread ? `${a.chat.unread} unread` : `${name} has read every message`}`
                : "";
  return html`<button
    class="switch-row"
    type="button"
    role="switch"
    aria-checked=${on}
    aria-disabled=${disabled}
    aria-busy=${busy}
    data-testid="chat-switch"
    @click=${() => {
      if (!disabled) void m.chat.setOn(!on);
    }}
  >
    <span class="switch-label">Chat with ${name}</span
    ><span class="switch-track" aria-hidden="true"></span>
    <span class="switch-copy"
      >${name} reads your messages between turns and can message you back. To
      type into the terminal, pick Log or use Screen.</span
    >
    ${status ? html`<span class=${`switch-status ${error ? "switch-error" : ""}`} role=${error ? "alert" : "status"}>${status}</span>` : nothing}
  </button>`;
}

function chipMeta(chip: UploadChip, m: HubStore) {
  if (chip.state === "ready") return fileSize(chip.file.size);
  if (chip.state === "uploading") return `Uploading ${chip.progress}%`;
  if (chip.error === "too_large") {
    const limit = chip.file.type.startsWith("text/")
      ? m.chat.limits.textBytes
      : m.chat.limits.imageBytes;
    return `Too large · max ${limit >> 20} MB`;
  }
  if (chip.error === "bad_type")
    return `Can't send .${chip.file.name.split(".").at(-1) ?? ""} files`;
  return "Upload failed · tap to retry";
}

const previewed = new WeakMap<HTMLCanvasElement, File>();
function preview(canvas: Element | undefined, file: File) {
  if (!(canvas instanceof HTMLCanvasElement) || previewed.get(canvas) === file)
    return;
  previewed.set(canvas, file);
  void createImageBitmap(file)
    .then((bitmap) => {
      const scale = Math.max(32 / bitmap.width, 32 / bitmap.height);
      const w = bitmap.width * scale,
        h = bitmap.height * scale;
      canvas
        .getContext("2d")
        ?.drawImage(bitmap, (32 - w) / 2, (32 - h) / 2, w, h);
      bitmap.close();
    })
    .catch(() => {});
}

/** A file in a draft, as its chip shows it: chat's and a host agent's look alike. */
type Chip = {
  name: string;
  image: boolean;
  /** For the thumbnail: the file, else where the hub serves it. */
  file?: File | undefined;
  url?: string | undefined;
  said: string;
  failed: boolean;
  uploading?: number | undefined;
  retry?: (() => void) | undefined;
  remove: () => void;
  /** A start under way has the file: it can't be taken out meanwhile. */
  held?: boolean;
};

/** A chip's ✕ takes the focus off itself: the next chip moves under it, and a second Enter
 * would remove that one too. */
function leave(event: MouseEvent) {
  const button = event.currentTarget as HTMLElement;
  const field = button.closest(".dock-inner")?.querySelector("textarea");
  // On a phone a tap mustn't raise the keyboard.
  if (field && (event.detail === 0 || atDesk())) {
    // Nor may that Enter send what is in the field.
    cameByItself(field);
    field.focus();
  } else button.blur();
}

/** A file that can't be sent comes into view in its row, once for each thing said of it: the
 * words under the field ask to remove it. */
function inView(chip: Element | undefined, said: string) {
  if (!(chip instanceof HTMLElement)) return;
  if (!said) return void delete chip.dataset.refused;
  if (chip.dataset.refused === said) return;
  chip.dataset.refused = said;
  // Once it's in the page and laid out. Only the row moves.
  queueMicrotask(() => {
    const row = chip.parentElement;
    if (!row) return;
    const own = chip.getBoundingClientRect(),
      seen = row.getBoundingClientRect();
    if (own.right > seen.right)
      row.scrollLeft += Math.min(own.right - seen.right, own.left - seen.left);
    else if (own.left < seen.left) row.scrollLeft -= seen.left - own.left;
  });
}

function tray(
  chips: Chip[],
  testid: string,
  extra = "",
  first: unknown = nothing,
) {
  return html`<div class=${`att-tray ${extra}`} data-testid=${`${testid}-tray`}>
    ${first}${chips.map((chip) => {
      const name = attachmentName(chip.name);
      return html`<div
        class=${`att ${chip.failed ? "att--error" : ""}`}
        data-testid=${`${testid}-chip`}
        ${ref((element) =>
          inView(element, chip.failed ? `${chip.name} ${chip.said}` : ""),
        )}
      >
        ${
          chip.image && chip.file
            ? html`<canvas
                class="chip-thumb"
                width="32"
                height="32"
                ${ref((element) => preview(element, chip.file!))}
              ></canvas>`
            : chip.image && chip.url
              ? html`<img class="chip-thumb" src=${chip.url} alt="" />`
              : html`<span class="file-ext"
                  >${chip.name.split(".").at(-1)?.slice(0, 4).toUpperCase()}</span
                >`
        }
        ${
          chip.retry
            ? html`<button class="att-text" type="button" @click=${chip.retry}>
                <b>${name}</b><small>${chip.said}</small>
              </button>`
            : html`<span class="att-text"
                ><b>${name}</b><small>${chip.said}</small></span
              >`
        }
        <button
          type="button"
          class="icon-btn"
          aria-label=${`${chip.uploading === undefined ? "Remove" : "Cancel upload of"} ${name}`}
          ?disabled=${chip.held}
          @click=${(event: MouseEvent) => {
            leave(event);
            chip.remove();
          }}
        >
          ${icon("close")}
        </button>
        ${chip.uploading === undefined ? nothing : html`<progress value=${chip.uploading} max="100"></progress>`}
      </div>`;
    })}
  </div>`;
}

function hostChip(m: HubStore, key: string, f: BoxFile): Chip {
  const files = m.boxFiles;
  const limits = m.boxSupport?.attach;
  const ending = /\.([^./]+)$/.exec(f.name)?.[1];
  const errors: Record<FileError, string> = {
    failed: "Upload failed · Retry",
    lost: "Not uploaded · attach it again",
    too_large: `Too large · max ${(isPicture(f.media) ? (limits?.imageBytes ?? 0) : (limits?.textBytes ?? 0)) >> 20} MB`,
    total: `Too much for one message · max ${(limits?.messageBytes ?? 0) >> 20} MB`,
    bad_type: ending
      ? `Can't send .${ending} files`
      : "Can't send this kind of file",
    folder: "Can't send folders",
    storage_full: "No room left on the hub",
  };
  return {
    name: f.name,
    image: isPicture(f.media),
    file: f.file,
    url: f.blob ? files.info(f.blob)?.url : undefined,
    said: f.error
      ? errors[f.error]
      : f.state === "ready"
        ? fileSize(f.bytes)
        : f.state === "waiting" && !m.online
          ? "Uploads when you reconnect"
          : `Uploading ${f.progress}%`,
    failed: f.state === "error",
    uploading: f.state === "uploading" ? f.progress : undefined,
    retry:
      f.error === "failed" && f.file
        ? () => files.retry(m, key, f.id)
        : undefined,
    remove: () => files.remove(m, key, f.id),
  };
}

export function attachmentTray(
  m: HubStore,
  openComments: (trigger: HTMLElement) => void,
) {
  if (m.chat.route) {
    if (!m.chat.chips.length) return nothing;
    return tray(
      m.chat.chips.map((chip) => {
        const unavailable =
          chip.error === "too_large" || chip.error === "bad_type";
        return {
          name: chip.file.name,
          image: chip.file.type.startsWith("image/"),
          file: chip.file,
          said: chipMeta(chip, m),
          failed: chip.state === "error",
          uploading: chip.state === "uploading" ? chip.progress : undefined,
          retry:
            chip.state === "error" && !unavailable
              ? () => m.chat.retry(chip)
              : undefined,
          remove: () => m.chat.remove(chip),
        };
      }),
      "chat",
    );
  }
  const key = m.draftKey;
  const files = m.agent?.box ? m.boxFiles.of(key) : [];
  const comments = m.agent?.box ? commentsOf(m, m.agent) : [];
  if (!files.length && !comments.length) return nothing;
  return tray(
    files.map((f) => hostChip(m, key, f)),
    "file",
    "att-tray--files",
    comments.length ? commentChip(m, comments, openComments) : nothing,
  );
}

type Add = (files: File[]) => void;
/** Where each open picker's files go. */
const picking = new WeakMap<HTMLInputElement, Add>();
/** The paperclip and the input it opens. A phone's keyboard stays as it was.
 * `into` is asked at the press: the screen can be another agent's by the time the picker
 * closes, and the files are for the one it was opened on. */
function paperclip(
  testid: string,
  accept: string | undefined,
  into: () => Add,
  disabled = false,
  refuse?: () => void,
) {
  const typing = (input: HTMLInputElement) => {
    const button = input.previousElementSibling as HTMLElement;
    if (button.dataset.typing !== undefined)
      button.closest("form")?.querySelector<HTMLElement>("textarea")?.focus();
  };
  return html`<button
      type="button"
      class="icon-btn attach"
      data-testid=${testid}
      ?disabled=${disabled}
      aria-label="Attach photos or files"
      title="Attach photos or files"
      @pointerdown=${(event: Event) => {
        const button = event.currentTarget as HTMLElement;
        const field = button
          .closest("form")
          ?.querySelector<HTMLElement>("textarea");
        if (field && document.activeElement === field)
          button.dataset.typing = "";
        else delete button.dataset.typing;
      }}
      @click=${(event: Event) => {
        if (refuse) return refuse();
        const input = (event.currentTarget as HTMLElement)
          .nextElementSibling as HTMLInputElement;
        picking.set(input, into());
        input.addEventListener("cancel", () => typing(input), { once: true });
        input.click();
      }}
    >
      ${icon("attach")}
    </button>
    <input
      hidden
      type="file"
      multiple
      accept=${ifDefined(accept)}
      @change=${(event: Event) => {
        const input = event.target as HTMLInputElement;
        // Without a press, as when a test fills the input, they're for what's on screen.
        (picking.get(input) ?? into())([...(input.files ?? [])]);
        picking.delete(input);
        input.value = "";
        typing(input);
      }}
    />`;
}

export function attachButton(m: HubStore) {
  if (m.chat.route)
    return paperclip(
      "chat-attach",
      "image/*,text/*,.md,.json,.csv,.log,.diff,.patch,.har",
      () => (files) => m.chat.add(files),
    );
  const offer = agentFiles(m, m.agent);
  if (!m.agent?.box || !offer.paperclip) return nothing;
  // Any file can be picked: the hub tells the kind by what's in it, and browsers don't.
  return paperclip(
    "attach",
    undefined,
    () => {
      const key = m.draftKey;
      return (files) => m.boxFiles.add(m, key, files);
    },
    false,
    offer.why ? () => m.boxFiles.say(m.draftKey, offer.why) : undefined,
  );
}

/** The paperclip and the chips of New agent. `held` while a start is under way. */
export function startAttach(m: HubStore, held: boolean) {
  const offer = startFiles(m);
  if (!offer.paperclip) return nothing;
  return paperclip(
    "attach",
    undefined,
    () => (files) => m.boxFiles.add(m, newDraft, files),
    held,
    offer.why ? () => m.boxFiles.say(newDraft, offer.why) : undefined,
  );
}
export function startTray(m: HubStore, held: boolean) {
  const files = m.boxFiles.of(newDraft);
  if (!files.length) return nothing;
  return tray(
    files.map((f) => ({
      ...hostChip(m, newDraft, f),
      ...(held ? { held, retry: undefined } : {}),
    })),
    "file",
    "att-tray--files",
  );
}

/** What covers a page while files are dragged over it. */
export function dropOverlay(on: boolean, title: unknown, below: string) {
  return html`<div class=${`drop ${on ? "" : "drop--off"}`}>
    <div class="drop-box">
      <b>${title}</b>
      <span>${below}</span>
    </div>
  </div>`;
}

export function chatHint(m: HubStore, a: Agent, terminalHint: string) {
  const label = a.label || a.name;
  const uploading = m.chat.chips.filter(
    (chip) => chip.state === "uploading",
  ).length;
  if (!m.chat.route)
    return {
      word: m.sendLabel === "Send" ? "Terminal" : m.sendLabel,
      text:
        m.sendLabel === "Send"
          ? `typed into ${label}'s terminal, not chat`
          : m.sendLabel === "Queue" && !a.ask
            ? "types into the terminal when the turn ends"
            : terminalHint,
      attention: false,
    };
  if (!m.online)
    return {
      word: "Hold",
      text: "offline; sends when you reconnect",
      attention: false,
    };
  if (m.chat.notice)
    return { word: "Chat", text: m.chat.notice, attention: true };
  if (m.chat.chips.some((chip) => chip.state === "error"))
    return {
      word: "Chat",
      text: "remove the file that can't be sent",
      attention: true,
    };
  if (uploading)
    return {
      word: "Chat",
      text: `waiting for ${uploading} upload${uploading === 1 ? "" : "s"}`,
      attention: false,
    };
  if (m.draft.startsWith("/"))
    return {
      word: "Chat",
      text: "slash commands need the terminal: pick Log",
      attention: true,
    };
  return {
    word: "Chat",
    attention: false,
    text: chatDeliveryHint(m, a, label),
  };
}
