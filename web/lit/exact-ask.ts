import { stepIcon } from "./icons.ts";
import { html, nothing } from "lit";
import { guard } from "lit/directives/guard.js";
import { digitsOf, fitted, hung, shownText } from "./code-lines.ts";
import type { Ask, AskDetail, FileDiff } from "../shared/protocol.ts";
import { lineCount, shownFile } from "./presentation.ts";

function urlHost(url: string) {
  try {
    return new URL(url).hostname;
  } catch {
    return url;
  }
}

function counts(file: FileDiff) {
  return `+${file.added} −${file.removed}`;
}

/** A text as it's approved: what would hide or reorder it is written out, so a copy or a
 * quotation of what's shown has what's written out too. */
export function exactText(text = "") {
  return text
    .replace(/\r\n?/g, "\n")
    .replace(
      /[\x00-\x08\x0b-\x1f\x7f-\x9f\u061c\u200e-\u200f\u202a-\u202e\u2066-\u2069]/g,
      (char) => {
        const code = char.charCodeAt(0);
        if (code < 32) return String.fromCharCode(0x2400 + code);
        if (code === 127) return "␡";
        return "\\u" + code.toString(16).padStart(4, "0");
      },
    );
}

function firstLine(command?: string) {
  return (
    exactText(command)
      .split("\n")
      .find((line) => line.trim()) ?? ""
  );
}

export function exactTitle(ask: Ask) {
  const input = ask.input;
  const tool = ask.tool?.kind;
  switch (tool) {
    case "bash":
      return input?.description || firstLine(input?.command);
    case "codex_exec":
      return firstLine(input?.command);
    case "edit":
      return `Edit ${input?.path ?? ""}${input?.diff ? " · " + counts(input.diff) : ""}`;
    case "multiedit":
      return `${input?.edits ?? 0} edits · ${input?.path ?? ""}`;
    case "write":
      return `${input?.exists ? "Replace" : "Create"} ${input?.path ?? ""}`;
    case "webfetch":
      return "Fetch " + urlHost(input?.url ?? "");
    case "mcp":
      return `${input?.server ?? ""} › ${input?.tool ?? ""}`;
    case "codex_patch": {
      const files = input?.files ?? [];
      const added = files.reduce((n, file) => n + file.added, 0);
      const removed = files.reduce((n, file) => n + file.removed, 0);
      if (!files.length) return "Apply this patch?";
      return `Patch ${files.length} files · +${added} −${removed}`;
    }
    case "question": {
      const questions = ask.questions ?? [];
      const first = questions[0]?.question ?? ask.question ?? ask.title;
      return questions.length > 1
        ? `${questions.length} questions · ${first}`
        : first;
    }
    default:
      return ask.tool?.name ?? ask.title;
  }
}

export function exactQuestion(ask: Ask) {
  const i = ask.input;
  switch (ask.tool?.kind) {
    case "bash":
      return i?.description || "Run this command?";
    case "codex_exec":
      return i?.reason || "Run this command?";
    case "edit":
      return html`Make this edit to <code>${i?.path}</code>?`;
    case "multiedit":
      return html`Make ${i?.edits} edits to <code>${i?.path}</code>?`;
    case "write":
      return html`${i?.exists ? "Replace" : "Create"} <code>${i?.path}</code>?`;
    case "webfetch":
      return html`Fetch from <code>${urlHost(i?.url ?? "")}</code>?`;
    case "mcp":
      return html`Use <code>${i?.server} › ${i?.tool}</code>?`;
    case "codex_patch":
      return i?.files?.length
        ? `Apply these changes to ${i.files.length} files?`
        : "Apply this patch?";
    default:
      return `Use ${ask.tool?.name ?? "this tool"}?`;
  }
}

function logicalLines(text: string) {
  return text ? text.replace(/\n$/, "").split("\n").length : 0;
}

function jsonCode(text: string) {
  return text
    .split(/("(?:\\.|[^"\\])*"|[{}\[\],:])/g)
    .map((token, index, tokens) => {
      if (index % 2 === 0 || !token) return token;
      if (token.startsWith('"')) {
        return tokens[index + 2] === ":"
          ? html`<span class="k">${token}</span>`
          : token;
      }
      return html`<span class="p">${token}</span>`;
    });
}

function fileDiff(
  file: FileDiff,
  clip: string,
  replaceAll = false,
  multiEdit = false,
  bare = false,
) {
  return html`<div
    class=${`diff ${clip} ${bare ? "clip--bare" : ""}`}
    ${fitted(digitsOf(file.hunks ?? []))}
  >
    ${
      bare
        ? nothing
        : html`<div class="diff-file">
            <span class="path">${shownFile(file)}</span
            ><span class="chip"
              ><span class="add">+${file.added}</span>
              <span class="del">−${file.removed}</span
              >${replaceAll ? " · every match" : ""}</span
            >
          </div>`
    }
    ${(file.hunks ?? []).map((hunk, index) => {
      let old = hunk.old[0],
        next = hunk.new[0];
      return html`${multiEdit ? html`<div class="diff-gap">Edit ${index + 1} of ${file.hunks?.length}${old > 0 ? ` · line ${old}` : ""}</div>` : nothing}
      ${guard([hunk], () =>
        hunk.lines.map((line) => {
          const sign = line[0] ?? " ",
            text = line.slice(1);
          const before = sign === "+" || old <= 0 ? "" : old++;
          const after = sign === "-" || next <= 0 ? "" : next++;
          return html`<div
            class=${`dl ${sign === "+" ? "a" : sign === "-" ? "d" : "c"}`}
          >
            <span class="n">${before}</span><span class="n">${after}</span
            ><span class="s">${sign === "-" ? "−" : sign}</span
            ><span class="dl-text" ${hung(text)}>${shownText(text)}</span>
          </div>`;
        }),
      )}`;
    })}
  </div>`;
}

export function exactSubject(
  ask: Ask,
  detail: AskDetail | undefined,
  expanded: boolean,
  overflow: boolean,
  loading: boolean,
  toggle: () => void,
) {
  const i = detail?.input ?? ask.input ?? {};
  if (!ask.tool) return nothing;
  const clip = expanded ? "" : "clip";
  let count = 0;
  let body: unknown = nothing;
  let tags: unknown = nothing;
  switch (ask.tool.kind) {
    case "bash":
    case "codex_exec":
      count = logicalLines(exactText(i.command));
      body = html`<pre
        class="xs-code"
      ><span class=${clip}>${exactText(i.command)}</span></pre>`;
      tags =
        i.cwd || i.timeoutMs || i.background
          ? html`<span class="xs-tags"
              >${i.cwd ? html`in <code>${i.cwd}</code>` : nothing}${i.timeoutMs ? ` · timeout ${i.timeoutMs / 60_000} min` : ""}${i.background ? " · background" : ""}</span
            >`
          : nothing;
      break;
    case "edit":
    case "multiedit":
      if (!i.diff) break;
      count = i.diff.hunks?.reduce((n, hunk) => n + hunk.lines.length, 0) ?? 0;
      body = fileDiff(
        i.diff,
        clip,
        i.replaceAll,
        ask.tool.kind === "multiedit",
      );
      break;
    case "write": {
      const text = exactText(i.content?.text);
      count = logicalLines(text);
      body = html`<div class=${`diff ${clip}`} ${fitted(String(count).length)}>
        <div class="diff-file">
          <span class="path">${i.path}</span
          ><span class="chip"
            >${i.exists ? "Replaces the file" : "New file"} ·
            ${lineCount(ask.lines ?? count)}</span
          >
        </div>
        ${guard([text], () =>
          (text ? text.replace(/\n$/, "").split("\n") : []).map(
            (line, index) =>
              html`<div class="dl dl--code c">
                <span class="n">${index + 1}</span
                ><span class="dl-text" ${hung(line)}>${line}</span>
              </div>`,
          ),
        )}
      </div>`;
      break;
    }
    case "webfetch": {
      const url = i.url ?? "";
      const host = urlHost(url);
      const at = url
        .toLowerCase()
        .indexOf(
          host.toLowerCase(),
          url.includes("://") ? url.indexOf("://") + 3 : 0,
        );
      body = html`<div class="xs-url">
          ${
            host && at >= 0
              ? html`${url.slice(0, at)}<b>${url.slice(at, at + host.length)}</b>${url.slice(at + host.length)}`
              : url
          }
        </div>
        <span class="xs-label">Prompt</span>
        <div class="xs-quote">${i.prompt}</div>`;
      break;
    }
    case "codex_patch": {
      const files = i.files ?? ask.input?.files ?? [];
      if (!files.length) {
        const patch = exactText(i.patch);
        count = logicalLines(patch);
        body = html`<span class="xs-label">Couldn't parse this patch</span>
          <pre
            class="xs-code xs-code--data"
          ><span class=${clip}>${patch}</span></pre>`;
        break;
      }
      count = files.reduce(
        (n, file) =>
          n +
          (file.hunks?.reduce((lines, hunk) => lines + hunk.lines.length, 0) ??
            0),
        0,
      );
      body = html`<div class="steps">
        ${files.map(
          (file, index) =>
            html` <details ?open=${index === 0}>
              <summary class="step">
                ${stepIcon(file.moveTo ? "move" : file.op === "delete" ? "delete" : "edit")}<span
                  class="tool"
                  >${file.moveTo ? "Move" : file.op === "add" ? "Add" : file.op === "delete" ? "Delete" : "Update"}</span
                ><span class="target">${shownFile(file)}</span
                ><span class="chip">${counts(file)}</span>
                <span class="chev" aria-hidden="true"></span>
              </summary>
              ${fileDiff(file, clip, false, false, true)}
            </details>`,
        )}
      </div>`;
      break;
    }
    case "mcp":
    case "notebookedit":
    case "other": {
      const text = exactText(i.json ?? "");
      count = logicalLines(text);
      body = html`${ask.tool.kind === "mcp" ? html`<span class="xs-tags">Server <code>${i.server}</code> · Tool <code>${i.tool}</code></span>` : nothing}
        <pre
          class="xs-code xs-code--data"
        ><span class=${clip}>${jsonCode(text)}</span></pre>`;
      break;
    }
  }
  return html`<div class="xs">
    ${body}
    ${
      overflow || ask.more || expanded || tags !== nothing
        ? html`<div class="xs-more">
            ${overflow || ask.more || expanded ? html`<button type="button" class="btn-quiet" data-testid="ask-show-all" aria-busy=${loading} ?disabled=${loading} @click=${toggle}>${loading ? "Loading…" : expanded ? "Show less" : `Show all · ${ask.lines ?? count} lines`}</button>` : nothing}
            ${detail?.truncated?.shownBytes !== undefined ? `Showing ${Math.ceil(detail.truncated.shownBytes / 1024)} KB of ${Math.ceil(detail.truncated.bytes / 1024)} KB · check Screen` : tags}
          </div>`
        : nothing
    }
  </div>`;
}
