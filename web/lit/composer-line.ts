import type { Agent } from "../shared/protocol.ts";
import { takesAgents } from "./agent-start.ts";
import { messagesWait } from "./agent-stop.ts";
import { filesHint } from "./box-files.ts";
import { boxOf, boxOffer, talksTo } from "./boxes.ts";
import {
  cannotRun,
  commandHint,
  commandOf,
  goesAlone,
  slashWord,
} from "./commands.ts";
import { commentCount, commentsHint, commentsOf } from "./comments.ts";
import { heldHint } from "./catch-up.ts";
import { changesNextTurn, goesInMidTurn, reportOf } from "./harness.ts";
import { clears } from "./clear.ts";
import { endedAsking } from "./driver-word.ts";
import type { HubStore } from "./model.ts";

/** Live chat's line, as chat-controls.ts words it. */
export type ChatLine = { word: string; text: string; attention: boolean };

/**
 * The turn Stop is for, where it takes Send's place: a live agent's open turn, with nothing typed
 * and nothing holding the composer. A suspended or stopping agent keeps its turn, but takes no
 * Interrupt (api.md §2.9).
 */
export function turnToStop(model: HubStore, a: Agent, held: string) {
  return takesStop(a, held) &&
    !model.draft.trim() &&
    !model.boxFiles.of(model.draftKey).length &&
    !commentsOf(model, a).length
    ? a.turn
    : undefined;
}
/** Typed alone, this asks for the model picker and is no message. */
export const asksPicker = (text: string) => /^\/(model|effort)\s*$/.test(text);

/** Whether the agent's model can be changed: the hub names it for one that runs and can be
 * asked. Where a change waits for the next turn it needn't know which one is in use. */
export const takesModel = (model: HubStore, a: Agent) =>
  !!a.box &&
  a.driver?.state === "live" &&
  (!!a.model || (!a.driver.reason && changesNextTurn(model, a)));

/** The same, whatever is typed: the user can get at Stop. */
export const takesStop = (a: Agent, held: string) =>
  !!a.box &&
  !!a.turn &&
  a.driver?.state === "live" &&
  !a.driver.reason &&
  !held;

/** Why what's typed can't run as the command it names, unless it answers a question. */
export const commandTrouble = (model: HubStore, a: Agent, text: string) =>
  a.box
    ? cannotRun(
        text,
        model.commands.taken(model, a),
        reportOf(model, a.kind)?.terminalOnly,
        a.harnessName ?? "The agent",
      )
    : undefined;

const midTurn = "goes in at a safe point, without interrupting",
  afterTurn = "goes in after this turn";
/** Whether a line only says when the message goes in, as most do: the narrowest phone may leave it
 * out. Any other tells of something else that happens. */
export const saysOnlyWhen = (line: string) =>
  line === midTurn || line === afterTurn;

/** What Send does while a box agent's question is open (BoxAnswers.mode). */
type Mode = "answer" | "message" | "wait" | undefined;

/** What a command leaves waiting, said before Send. */
function staysHint(model: HubStore, a: Agent) {
  if (!a.box || !goesAlone(model.draft, model.commands.taken(model, a))) return;
  if (asksPicker(model.draft) && takesModel(model, a)) return;
  const files = model.boxFiles.of(model.draftKey).length,
    comments = commentsOf(model, a).length;
  if (files && comments) return "Comments and files stay for your next message";
  if (comments)
    return `${commentCount(comments)} ${comments === 1 ? "stays" : "stay"} for your next message`;
  if (files)
    return `${files} ${files === 1 ? "file stays" : "files stay"} for your next message`;
}

/** composerLine's `hint`: why nothing can be sent, what the draft's files or the comments are
 * at, what a command leaves behind, or how Send will go. `behind`: another program in the session holds messages back. `whole`: a sentence
 * that mustn't be cut. */
export function sendHint(
  model: HubStore,
  a: Agent,
  {
    held,
    mode,
    planOpen,
    behind,
  }: { held: string; mode: Mode; planOpen: boolean; behind: boolean },
): { hint: string; whole?: boolean } {
  if (held)
    return {
      hint:
        !talksTo(a) && messagesWait(model, a)
          ? `${held}. What's waiting goes out after an update.`
          : held,
    };
  if (!model.key)
    return {
      hint:
        a.transcript === false
          ? ""
          : "Can't send yet: waiting for the agent's session",
    };
  const written =
    !!model.draft ||
    (!!a.box &&
      (model.boxFiles.of(model.draftKey).length > 0 ||
        commentsOf(model, a).length > 0));
  if (behind && !written) return { hint: "" };
  // Before what would stay for the next message: this one doesn't go.
  const trouble =
    mode === "answer" ? undefined : commandTrouble(model, a, model.draft);
  if (
    trouble?.off ||
    (trouble && !behind && !mode && model.sendLabel !== "Hold")
  )
    return { hint: trouble.hint, whole: true };
  // What the draft's files and the comments have to say stands in place of how Send will go.
  const asked = mode && (planOpen ? "plan" : "question");
  // Why nothing can be sent yet goes before what would stay.
  const stays = behind || mode === "wait" ? undefined : staysHint(model, a);
  const said =
    filesHint(model, a, asked) ??
    stays ??
    (a.box ? commentsHint(model, a, asked) : undefined);
  if (said) return { hint: said, whole: true };
  // A command of the harness's that noclip can't run goes as any message, which is said.
  if (
    !(asksPicker(model.draft) && takesModel(model, a)) &&
    !behind &&
    !mode &&
    model.sendLabel !== "Hold" &&
    a.box &&
    !model.commands.taken(model, a).length &&
    slashWord(model.draft)
  )
    return {
      hint: `noclip can't run ${a.harnessName ?? "the agent"}'s commands yet. This goes as a message.`,
      whole: true,
    };
  return {
    hint: behind ? heldHint(a) : howItGoes(model, a, mode, planOpen, written),
  };
}

function howItGoes(
  model: HubStore,
  a: Agent,
  mode: Mode,
  planOpen: boolean,
  written: boolean,
) {
  // Send opens the picker: nothing goes.
  if (asksPicker(model.draft) && takesModel(model, a)) return "";
  if (mode === "answer") {
    if (!model.draft) return "";
    if (!model.online) return "Offline. You can send this when you reconnect.";
    return planOpen
      ? "Asks for changes to the plan"
      : "Answers the question, instead of the options";
  }
  if (model.sendLabel === "Hold") return "offline; sends when you reconnect";
  if (mode) {
    if (!written) return "";
    if (mode === "wait") return "Waits until you press Stop";
    return planOpen
      ? "Goes in once the plan is answered"
      : "Goes in once the question is answered";
  }
  const list = model.commands.taken(model, a);
  const command = commandOf(model.draft, list);
  const follows = commandHint(model.draft, list);
  if (follows) return follows;
  if (model.sendLabel === "Type") return "types straight into the terminal";
  if (model.sendLabel !== "Queue")
    return endedAsking(a) && model.draft ? "Answers the question" : "";
  if (!a.box)
    return a.ask
      ? "sends after you answer the prompt"
      : "sends when the turn ends";
  // A box agent takes a message at the earliest point its harness allows without interrupting;
  // noclip holds it until then. For some that's the end of the turn.
  if (a.ask) return "goes in once the question is answered";
  return a.driver?.state === "starting" || a.driver?.state === "initializing"
    ? "goes in when the agent is ready"
    : clears(model.draft) && command && !command.own
      ? "clears after this turn"
      : goesInMidTurn(model, a) &&
          !command?.alone &&
          !model.boxSends.aloneWaits(model, a)
        ? midTurn
        : afterTurn;
}

/** Whether an ended box or host agent can be resumed now. */
export function resumeOffered(model: HubStore, a: Agent) {
  const box = boxOf(model, a);
  return (
    !!a.driver?.resume &&
    takesAgents(model, box) &&
    !(box && model.boxAsks.pending(box) === "delete")
  );
}

/**
 * The one line under the composer's field, and its button if it has one. Several can be true at
 * once; the first of these is shown:
 *
 * 1. The hub refused what was just sent: its sentence, as an alert. "Stop agent" under way, or
 *    why it was refused, comes next.
 * 2. Stop: "Stopping…", or why it failed (`stop`). Where Stop stands (`turn`, from turnToStop) and
 *    has nothing to say, there is no line at all: it never meets 3 or 4.
 * 3. **Resume**, for an ended box or host agent the hub offers it for, where the box takes work (so
 *    never while the agent is stopping). Beside it: what became of the last tap, or else `hint`.
 *    A refusal of the hub's stands above the field instead (`above`).
 * 4. **Start box…**, for an agent whose box is stopped and can be started. Beside it: `hint`.
 * 5. Live chat's line.
 * 6. `hint`: why nothing can be sent (`held`, in the order boxHold has), or how Send will go.
 *    Where what's typed waits behind a plan or the like (`waitStop`), Stop is beside it.
 */
export function composerLine(
  model: HubStore,
  a: Agent,
  {
    hint,
    held,
    turn,
    stop,
    waitStop,
    whole,
    chat,
  }: {
    hint: string;
    held: string;
    turn?: string | undefined;
    stop?: string | undefined;
    waitStop?: string | undefined;
    /** The hint is a sentence that mustn't be cut. */
    whole?: boolean;
    chat?: ChatLine;
  },
) {
  if (model.sendNote) return { show: "refused", text: model.sendNote } as const;
  // Ending the whole agent goes before anything of its turns.
  const ending = model.agentStops.of(a);
  const state = a.driver?.state;
  if (ending?.trouble && state !== "stopping" && state !== "stopped")
    return { show: "refused", text: ending.trouble.text } as const;
  if (model.agentStops.underWay(a))
    return { show: "hint", text: "Stopping…", whole: true } as const;
  if (stop) return { show: "hint", text: stop, whole: true } as const;
  // How Send will go is no news while the button is Stop.
  if (turn) return;
  const box = boxOf(model, a);
  // The header already says Deleting… and the box takes no more actions.
  if (box && model.boxAsks.pending(box) === "delete") return;
  if (resumeOffered(model, a)) {
    const resume = model.boxResumes.of(a);
    const trouble = resume?.trouble;
    // While it's under way the button says so, and the line doesn't ask for what was just pressed.
    if (resume?.waiting) hint = "";
    // A refusal is long: it stands above the field, and the line keeps to what's short. "Resume
    // anyway" has nothing to say beside it.
    if (trouble?.code)
      return {
        show: "resume",
        text: trouble.code === "scan_incomplete" ? "" : hint,
        above: trouble.text,
        resume,
      } as const;
    return {
      show: "resume",
      text: resume?.waiting ? "" : (trouble?.text ?? hint),
      resume,
    } as const;
  }
  // The host starts itself; a box is the user's to start, in its sheet.
  const off = !!model.boxSupport?.off;
  const offer =
    box && !model.boxAsks.stopped(box) ? boxOffer(box, off)?.button : undefined;
  if (box && box.kind !== "host" && offer === "Start")
    return { show: "start-box", text: hint, box: box.box } as const;
  // A box or the host that's stuck is stopped from here too, in the same sheet. One that still
  // takes messages keeps the line for how Send will go.
  if (box && offer === "Stop…" && !takesAgents(model, box)) {
    const stopping = model.online && model.boxAsks.pending(box) === "stop";
    const text = stopping ? "Stopping…" : model.boxAsks.failure(box) || held;
    const host = box.kind === "host";
    return { show: "stop-box", text, box: box.box, host, stopping } as const;
  }
  if (chat) return { show: "chat", chat } as const;
  if (waitStop && hint) return { show: "wait", text: hint } as const;
  if (hint)
    return { show: "hint", text: hint, whole: !!held || !!whole } as const;
  return;
}
