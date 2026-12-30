/** A Host agent in the signed connection tests, ready to receive messages. */
export function snapshot() {
  const now = Date.now();
  return {
    t: "agents.snapshot",
    epoch: "test",
    v: 1,
    machines: [],
    boxes: [
      {
        box: "host",
        kind: "host",
        label: "Host",
        phase: "running",
        harnesses: ["claude"],
      },
    ],
    agents: [
      {
        m: "box:host",
        term: "a-live",
        box: { box: "host", agent: "a-live" },
        kind: "claude",
        harnessName: "Claude",
        name: "Live",
        conv: { key: "claude/a-live", liveness: "live" },
        driver: { state: "live", run: "j-live" },
        turn: "t-live",
        status: "working",
        since: now,
        completionSeq: 0,
        queued: 0,
        stale: false,
        asOf: now,
      },
    ],
  };
}
