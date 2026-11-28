import { Signal } from "signal-polyfill";
import type { Agent, Ask } from "../shared/protocol.ts";
import type { PushOpen } from "../client/index.ts";

export function askBinding(ask?: Ask) {
  return ask?.source === "hook" ? ask.inputSha : ask?.hash;
}

/** A notification is a preview, never authority to deliver an answer. */
export class PushEntry {
  private state = new Signal.State<
    | {
        route: string;
        ask: Ask;
        key?: string;
        phase:
          | "checking"
          | "unconfirmed"
          | "changed"
          | "gone"
          | "live"
          | "new-session"
          | "ended";
      }
    | undefined
  >(undefined);
  private timer: ReturnType<typeof setTimeout> | undefined;
  get value() {
    return this.state.get();
  }
  get pending() {
    return (
      this.value?.phase === "checking" || this.value?.phase === "unconfirmed"
    );
  }
  get checking() {
    return this.value?.phase === "checking";
  }
  open(entry: PushOpen) {
    const value = entry.ask as Partial<Ask> | undefined;
    const url = new URL(entry.url, "https://hub.invalid");
    const route = url.pathname;
    const key = url.searchParams.get("s");
    if (
      !route.startsWith("/a/") ||
      !value ||
      typeof value.id !== "string" ||
      typeof value.hash !== "string" ||
      typeof value.title !== "string" ||
      !Array.isArray(value.options)
    )
      return;
    const options = value.options
      .filter(
        (o) => o && typeof o.n === "string" && typeof o.label === "string",
      )
      .map((o) => ({
        ...o,
        key: o.key ?? o.n,
        role: o.role ?? ("other" as const),
      }));
    const ask: Ask = {
      ...value,
      id: value.id,
      hash: value.hash,
      exact: value.exact ?? "",
      title: value.title,
      kind: value.kind ?? "unknown",
      parsed: options.length > 0,
      options,
      openedAt: value.openedAt ?? Date.now(),
      asOf: value.asOf ?? Date.now(),
    };
    this.state.set({ route, ask, ...(key ? { key } : {}), phase: "checking" });
    clearTimeout(this.timer);
    this.timer = setTimeout(() => {
      const current = this.value;
      if (current?.phase === "checking")
        this.state.set({ ...current, phase: "unconfirmed" });
    }, 3000);
  }
  reconcile(agents: Agent[]) {
    const current = this.value;
    if (!current) return;
    const a = agents.find((a) => `/a/${a.m}/${a.term}` === current.route);
    const binding = askBinding(current.ask);
    clearTimeout(this.timer);
    this.state.set({
      ...current,
      phase: !a
        ? "ended"
        : current.key && a.conv?.key !== current.key
          ? "new-session"
          : !a.ask ||
              a.conv?.liveness === "exited" ||
              a.conv?.liveness === "missing"
            ? "gone"
            : a.ask.id === current.ask.id &&
                binding &&
                askBinding(a.ask) === binding
              ? "live"
              : "changed",
    });
  }
  preview(route: string): Agent | undefined {
    const current = this.value;
    if (!current || current.route !== route || !this.pending) return;
    const [, , m = "", term = ""] = route.split("/");
    return {
      m,
      term,
      name: term,
      kind: "unknown",
      status: "blocked",
      ask: current.ask,
      since: current.ask.openedAt,
      completionSeq: 0,
      queued: 0,
      stale: true,
      asOf: current.ask.asOf,
    };
  }
  clear() {
    this.dispose();
    this.state.set(undefined);
  }
  dispose() {
    clearTimeout(this.timer);
  }
}
