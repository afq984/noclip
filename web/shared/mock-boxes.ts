import type { Agent, Box, Page, TranscriptEvent } from "./protocol.ts";
import type { Fixtures, MockHub } from "./mockhub.ts";

// The boxes preview (/?mock=1&scenario=boxes): simulated boxes on the hub's
// host, in the states M2-2's design shows, beside one terminal on a machine.
const now = 1794016800000,
  min = 60_000;
// Permanent box IDs in the hub's shape (b- and 16 random bytes in lowercase
// unpadded base32); labels are what the user sees.
export const boxIDs = {
  api: "b-opoy7w7my53xhaw2syyc7tmdpe", web: "b-ugo4wlyyojgsif4jz7r3diqkta",
  data: "b-7ns7m45hxwo2mke7apkioeapbe", infra: "b-gdqt3gihy53fg4ex24ziio5djm",
  sandbox: "b-p4a2sflvu5dwr74n73xnofnvie",
} as const;
const boxes: Box[] = [
  { box: boxIDs.api, label: "api", harnesses: ["claude", "codex"], phase: "running" },
  { box: boxIDs.web, label: "web", harnesses: ["claude", "codex"], phase: "running" },
  { box: boxIDs.data, label: "data", harnesses: ["claude", "codex"], phase: "running", router: "recovering" },
  { box: boxIDs.infra, label: "infra", harnesses: ["claude", "codex"], phase: "running", router: "restart" },
  { box: boxIDs.sandbox, label: "sandbox", harnesses: ["claude", "codex"], phase: "starting" },
];
type Line = [kind: "user" | "text" | "edit", text: string];
const sites = [["Astro", "Islands, Markdown and MDX"], ["Hugo", "One binary, fast builds"]] as const;

export function boxFixtures(f: Fixtures): Pick<Fixtures, "agents" | "pages"> {
  const find = (term: string) => f.agents.agents.find((a) => a.term === term)!;
  const claude = find("claude"),
    codex = find("codex"),
    ask = find("question").ask!;
  const pages: Page[] = [];
  let serial = 0;
  const agent = (box: keyof typeof boxIDs, name: string, harness: Agent, status: Agent["status"],
    line2: string, lines: Line[], extra: Partial<Agent> = {}): Agent => {
    const term = `${box}-${name}`,
      key = `${harness.kind}/${term}`;
    const events = lines.map(([kind, text], i): TranscriptEvent => {
      const id = `${(i + 1) * 10}:0` as const;
      return kind === "user" ? { id, kind, source: "prompt", text }
        : kind === "edit" ? { id, kind: "call", callId: `${term}-${i}`, tool: "edit", name: "Edit", title: text, path: text }
        : { id, kind, text };
    });
    pages.push({ ...f.claude, m: "local", key, stream: { ...f.claude.stream, key }, events });
    return {
      ...harness, m: "local", term, name, box: { box: boxIDs[box], agent: `a-${++serial}` }, status, since: now - 3 * min,
      cwd: `~/src/${box}`, conv: { key, liveness: "live" }, sessionId: term,
      line2: { src: status === "working" ? "step" : "reply", text: line2 }, ...extra,
    };
  };
  // Out of contact: the last-known turn began before the last contact.
  const stale = (minutes: number) => {
    const since = now - (minutes + 3) * min;
    return { stale: true, asOf: now - minutes * min, since, turnStartedAt: since };
  };
  const question = "Which site generator should the docs use?";
  const agents = [
    agent("api", "claude", claude, "blocked", question,
      [["user", "Set up a docs site for the API reference."], ["text", "I'll put it under docs/. One choice first."]],
      { ask: { ...ask, id: "dlg_api_docs", question, title: question, source: "hook", state: "pending",
        inputSha: "c".repeat(64), tool: { name: "AskUserQuestion", kind: "question" }, input: {}, options: [],
        questions: [{ question, multiSelect: false, options: sites.map(([label, description]) => ({ label, description })) }] } }),
    agent("api", "review", codex, "working", "Reading handlers/auth.go",
      [["user", "Review the auth handlers for missing checks."], ["text", "Reading the handlers now."]],
      { managed: { by: { m: "local", term: "api-claude" } } }),
    agent("web", "claude", claude, "idle", "Done: the header collapses below 600 px.",
      [["user", "Make the site header collapse on phones."], ["text", "Done: the header collapses below 600 px, and the menu opens from a button."]]),
    agent("web", "docs", claude, "idle", "Last seen: Edit docs/getting-started.md",
      [["user", "Write a getting-started page."], ["text", "Writing the page now."], ["edit", "docs/getting-started.md"]],
      { outcome: "unknown", since: now - 6 * min, driver: { state: "stopped", run: "j-web-docs", resume: true } }),
    agent("data", "etl", codex, "working", "Running make import",
      [["user", "Import last night's export."], ["text", "Running the import."]], stale(4)),
    agent("infra", "plan", claude, "idle", "Plan: 3 to add, 0 to change.",
      [["user", "Plan the staging network change."], ["text", "Plan: 3 to add, 0 to change."]], stale(20)),
    { ...claude, name: "notes" },
  ];
  const local = f.agents.machines.find((m) => m.m === "local")!;
  return { agents: { ...f.agents, machines: [local], boxes, agents }, pages };
}

/** Box agents answer after a simulated delay that says nothing about real latency. */
export function simulateBoxes(hub: MockHub) {
  const later = (ms: number, step: () => void) =>
    setTimeout(() => {
      hub.tick(ms);
      step();
    }, ms);
  hub.afterDelivery = (a, q) => {
    if (!a.box || !a.conv) return;
    const { m, term } = a,
      key = a.conv.key;
    if (!q) {
      hub.patchAgent(m, term, { since: hub.now(), line2: { src: "reply", text: "Resumed. The earlier turn's outcome stays unknown." } });
      return;
    }
    const sent = q.kind === "text" ? q.payload.text.split("\n")[0]!.slice(0, 60) : "";
    const answer = q.kind === "ask" ? q.payload.answers?.[0] : undefined;
    const pick = answer?.text ?? sites[answer?.picks[0] ?? -1]?.[0] ?? "your answer";
    const text = q.kind === "ask" ? `Going with ${pick}. (Simulated reply.)`
      : q.kind === "text" ? `(Simulated reply to “${sent}”.)` : "";
    if (!text) return;
    const reply = () => {
      hub.say(m, key, text);
      hub.patchAgent(m, term, { line2: { src: "reply", text } });
      hub.setStatus(m, term, "idle");
    };
    if (q.kind === "ask") later(2400, reply);
    else later(600, () => {
      hub.setStatus(m, term, "working");
      later(1800, reply);
    });
  };
}
