/** The commands an agent's harness takes, and the menu of them that "/" opens (api.md §2.9,
 * "Commands"). */
import { html } from "lit";
import { ref } from "lit/directives/ref.js";
import { Signal } from "signal-polyfill";
import type {
  Agent,
  AgentCommand,
  BoxHarness,
  BoxRef,
} from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { clears } from "./clear.ts";
import { reportOf } from "./harness.ts";
/** Left out of the menu, as none does anything for an agent without a terminal. Typed, each still
 * goes. */
const useless = new Set([
  "fast",
  "focus",
  "color",
  "agents",
  "heapdump",
  "__remote-workflow",
  "workflow-launch-exec",
]);
const none: AgentCommand[] = [];

const namesOf = (c: AgentCommand) => [c.name, ...(c.aliases ?? [])];
/** The commands that the hub reports of a harness, while an agent has listed none. */
export const reported = (
  report: Pick<BoxHarness, "commands" | "bare" | "alone"> | undefined,
): AgentCommand[] =>
  report?.commands?.map((name) => ({
    name,
    ...(report.bare?.includes(name) && { bare: true }),
    ...(report.alone?.includes(name) && { alone: true }),
  })) ?? none;

/** A message that would be a command, as "/compact", and no path, as "/home/jo". */
export const slashWord = (text: string) =>
  /^\/[A-Za-z][\w:-]*(\s|$)/.test(text);

/** The command that a message begins with, if the agent takes one of that name. */
export function commandOf(
  text: string,
  list: AgentCommand[],
): AgentCommand | undefined {
  const rest = /^\/(?=\S)([^]*)/.exec(text)?.[1];
  if (rest === undefined) return;
  // A name can have a space, so each is looked for whole. Of two that are there, the longer one
  // is meant.
  let found: AgentCommand | undefined,
    length = 0;
  for (const command of list)
    for (const name of namesOf(command))
      if (
        name.length > length &&
        rest.startsWith(name) &&
        /^(\s|$)/.test(rest.slice(name.length))
      )
        [found, length] = [command, name.length];
  return found;
}
/** A command is never the answer to a question. */
export const isCommand = (text: string, list: AgentCommand[]) =>
  !!commandOf(text, list);
/** A command of the harness's takes only words, so the draft's files and comments wait for the
 * next message. One of the user's own may be made to take them. */
export const goesAlone = (text: string, list: AgentCommand[]) => {
  const command = commandOf(text, list);
  return !!command && !command.own && !command.files;
};
/** The word that a message begins with as a command does, as "status" for "/status now". */
const firstWord = (text: string) => /^\/([^\s/]+)(\s|$)/.exec(text)?.[1];

/** What to say of a message that names a command which can't run. `off`: it can only be meant as
 * the command, so it isn't sent and the text stays. */
export function cannotRun(
  text: string,
  list: AgentCommand[],
  terminalOnly: readonly string[] | undefined,
  harness: string,
  /** It would be a new agent's first message. */
  starts = false,
): { hint: string; off: boolean } | undefined {
  const word = firstWord(text);
  if (!word) return;
  const alone = !text.slice(word.length + 1).trim();
  const command = commandOf(text, list);
  if (command?.gone)
    return { hint: `${harness} no longer has the skill /${word}.`, off: true };
  if (command?.bare && !alone)
    return {
      hint: `${harness}'s /${word} takes no words. Remove them to ${word}.`,
      off: true,
    };
  if (command || !terminalOnly?.includes(word)) return;
  if (!alone)
    return {
      hint: `This goes as a message: ${harness}'s /${word} doesn't work in noclip.`,
      off: false,
    };
  return {
    hint:
      clears(text) && !starts
        ? `${harness}'s /${word} doesn't work in noclip yet. Start a new agent instead.`
        : `${harness}'s /${word} doesn't work in noclip.`,
    off: true,
  };
}
/** Why the hub didn't take a message that began with a command, or nothing if it was something else. */
export function commandRefused(
  reason: string | undefined,
  text: string,
  harness: string,
) {
  const word = firstWord(text);
  if (reason === "skill_gone")
    return `Not sent: ${harness} no longer has the skill /${word}.`;
  if (reason === "takes_no_words")
    return `Not sent: ${harness}'s /${word} takes no words.`;
}
/** What may follow the command, while only its name is in the field. */
export const commandHint = (draft: string, list: AgentCommand[]) => {
  const typed = draft.trimEnd();
  const command = typed === draft ? undefined : commandOf(draft, list);
  return command && namesOf(command).includes(typed.slice(1))
    ? command.hint
    : undefined;
};

/** The list as the app takes it. A control character would go into the field with a name. A name
 * can have a space, as an MCP server's "server:prompt (MCP)" has, but no line break or tab. */
export function usable(list: AgentCommand[]): AgentCommand[] {
  /** The name as it's listed, or nothing where no message could begin with it. */
  const good = (name: string) => {
    const bare = name.replace(/\p{Cc}/gu, "");
    return /[^\S ]/.test(name) || bare !== bare.trim() ? "" : bare;
  };
  const line = (text: string) => text.replace(/\p{Cc}+/gu, " ").trim();
  // The mark is kept by name, so a second of one name is left out.
  const listed = new Set<string>();
  return list.flatMap(({ name: given, hint, description, aliases, ...is }) => {
    const name = good(given);
    if (!name || listed.has(name)) return [];
    listed.add(name);
    return {
      name,
      ...(hint && { hint: line(hint) }),
      ...(description && { description: line(description) }),
      ...(aliases && {
        aliases: aliases.map(good).filter(Boolean),
      }),
      ...is,
    };
  });
}

/** A command in the menu; `also` is the other name it was found by. */
export type MenuRow = { command: AgentCommand; also?: string | undefined };

/** What the menu shows for what's in the field. With nothing to show, it's closed. */
export function menuRows(list: AgentCommand[], draft: string): MenuRow[] {
  const typed = /^\/(\S*)$/.exec(draft)?.[1]?.toLowerCase();
  if (typed === undefined) return [];
  const begins: MenuRow[] = [],
    contains: MenuRow[] = [];
  for (const command of list) {
    if (command.gone || (!command.own && useless.has(command.name))) continue;
    const names = namesOf(command);
    const first = names.find((n) => n.toLowerCase().startsWith(typed));
    const by = first ?? names.find((n) => n.toLowerCase().includes(typed));
    if (by === undefined) continue;
    (first === undefined ? contains : begins).push({
      command,
      also: by === command.name ? undefined : by,
    });
  }
  const rows = [...begins, ...contains];
  // With nothing but "/", the user's own stand together, under a heading.
  if (!typed) rows.sort((a, b) => +!!b.command.own - +!!a.command.own);
  return rows;
}

function description(c: AgentCommand, kept: boolean) {
  // Said in our words: it's the one whose doing the app shows.
  if (c.name === "clear" && !c.own)
    return `Start an empty conversation.${kept ? " This one is kept." : ""}`;
  // Older versions of a harness say whose it is at the end.
  return c.own
    ? c.description?.replace(/ \((user|project)\)$/, "")
    : c.description;
}

/** A long name gives way in its middle: where a command comes from can be at either end, as in
 * "plugin:name" and "server:prompt (MCP)". It's drawn in two parts, and read as one. */
function commandName(name: string) {
  return name.length <= 28
    ? html`<b>/${name}</b>`
    : html`<span class="sr-only">/${name}</span
        ><b class="command-long" aria-hidden="true"
          ><span>/${name.slice(0, -10)}</span><span>${name.slice(-10)}</span></b
        >`;
}

/** Marks the menu while more lies below what it shows, which fades it out there (style.css). */
const fade = (menu: Element) =>
  menu.classList.toggle(
    "command-menu--more",
    menu.scrollTop + menu.clientHeight < menu.scrollHeight - 1,
  );
/** One for every menu, made with the first: there is none where there is no screen. */
let resized: ResizeObserver | undefined;
/** After each draw, once the rows are laid out, and as the screen gives it more or less room. */
const measured = (menu: Element | undefined) => {
  if (!menu) return;
  resized ??= new ResizeObserver((menus) =>
    menus.forEach(({ target }) => fade(target)),
  );
  resized.observe(menu);
  queueMicrotask(() => fade(menu));
};

export function commandMenu(
  rows: MenuRow[],
  {
    draft,
    marked,
    harness,
    kept,
    pick,
  }: {
    draft: string;
    marked: number;
    /** What the harness's own are headed with. */
    harness: string;
    /** Whether the conversation left behind by `/clear` can be read. */
    kept: boolean;
    pick: (row: MenuRow) => void;
  },
) {
  const headed = draft === "/" && !!rows[0]?.command.own;
  const heading = (row: MenuRow, i: number) =>
    headed && (!i || !row.command.own !== !rows[i - 1]!.command.own)
      ? html`<div class="command-head" role="presentation">
          ${row.command.own ? "Your commands" : harness}
        </div>`
      : "";
  return html`<div
    class="command-menu"
    id="command-menu"
    role="listbox"
    aria-label="Commands"
    @mousedown=${(e: Event) => e.preventDefault()}
    @scroll=${(e: Event) => fade(e.currentTarget as Element)}
    ${ref((menu) => measured(menu))}
  >
    ${rows.map(
      (row, i) =>
        html`${heading(row, i)}<button
            type="button"
            class="command-row"
            role="option"
            id=${`command-${i}`}
            tabindex="-1"
            aria-selected=${i === marked}
            @click=${() => pick(row)}
          >
            <span class="command-name"
              >${commandName(row.command.name)}${
                row.also
                  ? ` · also /${row.also}`
                  : row.command.hint
                    ? ` ${row.command.hint}`
                    : ""
              }</span
            >
            <small>${description(row.command, kept) ?? ""}</small>
          </button>`,
    )}
  </div>`;
}

/** What the hub last listed for each box agent. */
export class Commands {
  private lists = new Signal.State<Record<string, AgentCommand[]>>({});
  /** The agent asked about since its field last began with "/". */
  private asked = "";

  of(a: Agent | undefined) {
    return (a?.box && this.lists.get()[id(a.box)]) || none;
  }
  /** What a message to the agent is taken as a command by: what it has listed, and until it has,
   * the names that the hub reports for its harness. */
  taken(model: HubStore, a: Agent | undefined) {
    const listed = this.of(a);
    return listed.length || !a?.box
      ? listed
      : reported(reportOf(model, a.kind));
  }
  /** Asks for the agent's list each time "/" is typed first, and shows the last one meanwhile. A
   * message that waits and begins so is another reason: what is said of it depends on the command.
   * Called as the app has drawn. */
  look(model: HubStore, a: Agent | undefined) {
    const typed = model.draft.startsWith("/");
    if (
      !a?.box ||
      !model.online ||
      !(typed || model.boxSends.waits(a, (m) => m.text.startsWith("/")))
    ) {
      this.asked = "";
      return;
    }
    const asks = `${id(a.box)} ${typed}`;
    if (this.asked === asks) return;
    this.asked = asks;
    void this.ask(model, a.box);
  }
  private async ask(model: HubStore, box: BoxRef) {
    const reply = await model.askRequest({
      t: "agent.commands",
      id: model.id(),
      box,
    });
    // A hub from before the list refuses: there's no menu then.
    if (reply?.t === "ok" && reply.commands)
      this.lists.set({
        ...this.lists.get(),
        [id(box)]: usable(reply.commands),
      });
  }
  reset() {
    this.lists.set({});
    this.asked = "";
  }
}
const id = (box: BoxRef) => `${box.box}/${box.agent}`;
