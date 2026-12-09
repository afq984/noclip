import type { Agent, AgentRef } from "./protocol.ts";

export function agentKey(ref: AgentRef) {
  return `${ref.m}/${ref.term}`;
}

export function isQuiet(agent: Pick<Agent, "managed">) {
  return !!agent.managed && !agent.managed.away;
}

export function managerChainIncludes(
  agents: ReadonlyMap<string, Agent>,
  start: AgentRef,
  target: AgentRef,
) {
  const targetKey = agentKey(target);
  const seen = new Set<string>();
  let current: AgentRef | undefined = start;
  while (current) {
    const key = agentKey(current);
    if (key === targetKey) return true;
    if (seen.has(key)) return false;
    seen.add(key);
    current = agents.get(key)?.managed?.by;
  }
  return false;
}
