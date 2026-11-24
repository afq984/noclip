import { attachmentName } from "../shared/chat.ts";
import { html, nothing } from "lit";
import { ref } from "lit/directives/ref.js";
import type { Agent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import type { UploadChip } from "./chat-model.ts";
import { fileSize } from "./chat-view.ts";
import { icon } from "./icons.ts";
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

export function attachmentTray(m: HubStore) {
  if (!m.chat.route || !m.chat.chips.length) return nothing;
  return html`<div class="att-tray" data-testid="chat-tray">
    ${m.chat.chips.map((chip) => {
      const unavailable =
        chip.error === "too_large" || chip.error === "bad_type";
      return html`<div
        class=${`att ${chip.state === "error" ? "att--error" : ""}`}
        data-testid="chat-chip"
      >
        ${
          chip.file.type.startsWith("image/")
            ? html`<canvas
                class="chip-thumb"
                width="32"
                height="32"
                ${ref((element) => preview(element, chip.file))}
              ></canvas>`
            : html`<span class="file-ext"
                >${chip.file.name.split(".").at(-1)?.slice(0, 4).toUpperCase()}</span
              >`
        }
        ${
          chip.state === "error" && !unavailable
            ? html`<button
                class="att-text"
                type="button"
                @click=${() => m.chat.retry(chip)}
              >
                <b>${attachmentName(chip.file.name)}</b
                ><small>${chipMeta(chip, m)}</small>
              </button>`
            : html`<span class="att-text"
                ><b>${attachmentName(chip.file.name)}</b
                ><small>${chipMeta(chip, m)}</small></span
              >`
        }
        <button
          type="button"
          class="icon-btn"
          aria-label=${`${chip.state === "uploading" ? "Cancel upload of" : "Remove"} ${attachmentName(chip.file.name)}`}
          @click=${() => m.chat.remove(chip)}
        >
          ${icon("close")}
        </button>
        ${chip.state === "uploading" ? html`<progress value=${chip.progress} max="100"></progress>` : nothing}
      </div>`;
    })}
  </div>`;
}

export function attachButton(m: HubStore) {
  if (!m.chat.route) return nothing;
  return html`<button
      type="button"
      class="icon-btn attach"
      data-testid="chat-attach"
      aria-label="Attach photos or files"
      title="Attach photos or files"
      @click=${(event: Event) =>
        (event.currentTarget as HTMLElement).nextElementSibling instanceof
          HTMLInputElement &&
        (
          (event.currentTarget as HTMLElement)
            .nextElementSibling as HTMLInputElement
        ).click()}
    >
      ${icon("attach")}
    </button>
    <input
      hidden
      type="file"
      multiple
      accept="image/*,text/*,.md,.json,.csv,.log,.diff,.patch,.har"
      @change=${(event: Event) => {
        const input = event.target as HTMLInputElement;
        m.chat.add([...(input.files ?? [])]);
        input.value = "";
      }}
    />`;
}

export function chatHint(m: HubStore, a: Agent, terminalHint: string) {
  const label = a.label || a.name;
  const machine = m.machines.find((machine) => machine.m === a.m)?.label ?? a.m;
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
    text: a.stale
      ? `${label} gets it when ${machine} is back`
      : a.status === "working" || a.status === "blocked"
        ? `${label} gets it when its turn ends`
        : a.chat?.idleWake === false
          ? `${label} gets it at its next turn`
          : `${label} gets it now`,
  };
}
