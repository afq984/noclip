import type {
  Agent,
  BackgroundTask,
  SubagentInfo,
} from "../shared/protocol.ts";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
import type { HubStore } from "./model.ts";

// A subagent's own conversation (api.md §2.9, "Conversations"): its file, read as an old
// conversation is, and opened over the one it was started from.

/** Where the hub reads the files of an agent's subagents, or nothing for a box's agent. */
const filesOf = (m: string | undefined) =>
  m === boxMachine("host") ? "local" : m && !isBoxTarget(m) ? m : undefined;

/** The conversation of a key, and the subagent of it if it's one's. */
const parts = (key = "") =>
  /^([^/]+\/[^/]+)(?:\/([^/]+))?$/.exec(key)?.slice(1) ?? [];

export type Subagent = {
  /** The agent it belongs to, while that is listed. */
  agent: Agent | undefined;
  /** What the hub lists of it while it runs. */
  task: BackgroundTask | undefined;
  /** What it was started as, once its page is here. */
  info: SubagentInfo | undefined;
  /** Where × leads if it wasn't opened from another conversation. */
  home: string;
};

/** The subagent whose conversation is on screen. */
export function subagentOf(model: HubStore): Subagent | undefined {
  if (!model.route.startsWith("/c/")) return;
  const [session, id] = parts(model.key);
  if (!id) return;
  const m = model.machine,
    agent = model.agents.find(
      (a) => a.conv?.key === session && filesOf(a.m) === m,
    );
  return {
    agent,
    task: agent?.background?.tasks?.find((task) => task.id === id),
    info: model.page?.subagent,
    home: agent ? `/a/${agent.m}/${agent.term}` : `/c/${m}/${session}`,
  };
}

/** Opens a subagent of the conversation on screen, or nothing where that can't be read. */
export function openSubagent(model: HubStore, id: string | undefined) {
  const m = filesOf(model.machine),
    [session] = parts(model.key);
  if (!m || !session || !id) return;
  return () => openOver(model, `/c/${m}/${session}/${id}`);
}

/** Opens a conversation over the one on screen: its × and Escape lead back there, as Back does. */
export function openOver(model: HubStore, path: string) {
  model.navigate(path);
  history.replaceState({ ...history.state, over: true }, "", location.href);
}

/** The ID of the subagent that a step started, as soon as anything tells it. */
export function startedBy(model: HubStore, call: string, result?: string) {
  return (
    result ??
    model.page?.agents?.[call]?.agentId ??
    model.agent?.background?.tasks?.find((task) => task.call === call)?.id
  );
}

export const subagentName = ({ task, info }: Subagent) =>
  info?.desc || task?.description || info?.type || task?.type || "Subagent";

/** Whether it's over, as far as the app can know: it's in no list of the hub's, and would be. */
export function subagentEnded({ agent, task, info }: Subagent) {
  const {
    agents = 0,
    commands = 0,
    tasks = [],
    unlisted,
  } = agent?.background ?? {};
  return (
    !task &&
    !!info &&
    // What a subagent waits for itself is never listed.
    !info.nested &&
    // Another program in the session can have started it, and only of a live agent does the
    // hub know that there is one.
    agent?.driver?.state === "live" &&
    agent.elsewhere?.state !== "open" &&
    !agent.stale &&
    agent.status !== "unknown" &&
    !unlisted &&
    agents + commands === tasks.length
  );
}
