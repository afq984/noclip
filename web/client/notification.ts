export interface PushPayload {
  v: 1;
  type: "needs_you" | "reminder" | "finished" | "error" | "unreachable" | "summary" | "chat" | "chat_question";
  tag: string;
  title: string;
  body: string;
  url: string;
  badge?: number;
  resolved?: string[];
  agent?: { m: string; term: string; key?: string };
  ask?: unknown;
  ts?: number;
}
/** Notification links must stay inside this hub, including after URL normalization. */
export function clickURL(value: string, origin: string): string {
  try {
    const url = new URL(value, origin);
    if (url.origin === origin && !url.username && !url.password) return url.href;
  } catch { /* Invalid notifications open Agents. */ }
  return new URL("/", origin).href;
}
export function pushPayload(value: unknown): PushPayload | undefined {
  if (!value || typeof value !== "object") return;
  const p = value as Partial<PushPayload>;
  if (p.v !== 1 || !["needs_you", "reminder", "finished", "error", "unreachable", "summary", "chat", "chat_question"].includes(p.type ?? "") ||
      typeof p.title !== "string" || typeof p.body !== "string" || typeof p.tag !== "string" || typeof p.url !== "string") return;
  return { ...p, resolved: Array.isArray(p.resolved) ? p.resolved.filter(x => typeof x === "string").slice(0, 20) : [] } as PushPayload;
}
