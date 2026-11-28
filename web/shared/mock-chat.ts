import type { ChatMessage, ChatMeta } from "./chat.ts";
import type { Agent, Page, TranscriptEvent } from "./protocol.ts";

const sent = "msg_aaaaaaaaaaaaaaaa";
const read = "msg_bbbbbbbbbbbbbbbb";
const replied = "msg_cccccccccccccccc";
const pending = "msg_dddddddddddddddd";
const question = "msg_eeeeeeeeeeeeeeee";

export function chatFixture(page: Page, now: number, harness: Pick<Agent, "kind" | "harnessName" | "capabilities">) {
  const builder: Agent = {
    ...harness,
    m: "local",
    term: "builder",
    name: "builder",
    status: "working",
    since: now - 32_000,
    turnStartedAt: now - 32_000,
    completionSeq: 0,
    queued: 0,
    stale: false,
    asOf: now,
    conv: { key: "claude/builder", liveness: "live" },
    chat: { state: "on", since: now - 90_000, idleWake: true, unread: 1 },
    unreadChat: 2,
    chatPending: [pending],
    line2: { src: "step", text: "gh pr create --draft" },
  };
  const peer = { addr: "local/builder", label: "builder" };
  const common = {
    thread: "thr_aaaaaaaaaaaaaaaa",
    peer,
    createdAt: now,
    attachments: [],
    awaitsReply: false,
    autoReply: false,
    delivery: { state: "read", readAt: now, cancellable: false },
  } satisfies Partial<ChatMessage>;
  const messages: ChatMessage[] = [
    {
      ...common,
      msg: sent,
      seq: 1,
      dir: "in",
      senderConv: "claude/builder",
      body: "Starting on the flaky test now. I'll report back here.",
    },
    {
      ...common,
      msg: read,
      seq: 2,
      dir: "out",
      readConv: "claude/builder",
      body: "Also check what users see when the refresh fails.",
      attachments: [
        {
          id: "blb_aaaaaaaaaaaaaaaa",
          name: "Sign-in.png",
          media: "image/png",
          kind: "image",
          bytes: 67,
          width: 1,
          height: 1,
          url: "/v1/blob/blb_aaaaaaaaaaaaaaaa?t=fixture",
        },
        {
          id: "blb_bbbbbbbbbbbbbbbb",
          name: "Expired.png",
          media: "image/png",
          kind: "image",
          bytes: 67,
          width: 1,
          height: 1,
          url: "/v1/blob/blb_bbbbbbbbbbbbbbbb?t=fixture",
        },
      ],
    },
    {
      ...common,
      msg: replied,
      seq: 3,
      dir: "in",
      senderConv: "claude/builder",
      replyTo: read,
      autoReply: true,
      slot: { key: "claude/builder", event: "70:0" },
      body: "**Fixed.** The test passes 20 of 20 runs with the 60 ms delay.",
    },
    {
      ...common,
      msg: question,
      seq: 4,
      dir: "in",
      senderConv: "claude/builder",
      awaitsReply: true,
      body: "Open the draft now?",
      question: {
        question: "Open the draft now?",
        options: [{ label: "Open it now" }, { label: "Wait" }],
        allowText: true,
        state: "open",
      },
    },
    {
      ...common,
      msg: pending,
      seq: 5,
      dir: "out",
      body: "Open the PR as a draft and paste the run log into its description.",
      delivery: { state: "queued", cancellable: true },
    },
  ];
  const run = (off: number, op: string, owner: boolean, command: string) =>
    ({
      kind: "call",
      id: `${off}:0`,
      callId: String(off),
      tool: "exec",
      name: "Bash",
      title: command,
      command: { text: command },
      channel: { op, owner },
    }) as const;
  const result = (
    off: number,
    call: number,
    msg: string,
    by: "agent" | "owner",
  ): TranscriptEvent => ({
    kind: "result",
    id: `${off}:0`,
    callId: String(call),
    status: "ok",
    text: "Channel tool output",
    lines: 1,
    channel: { msgs: [{ msg, by, owner: true }] },
  });
  const chatPage: Page = {
    ...page,
    m: builder.m,
    key: builder.conv!.key,
    stream: { ...page.stream, key: builder.conv!.key },
    previousPrompt: undefined,
    events: [
      {
        kind: "user",
        source: "prompt",
        id: "5:0",
        ts: new Date(now - 60_000).toISOString(),
        text: "Fix the flaky test in auth_test.go. It fails about one run in ten on CI and never locally.",
      },
      run(10, "send", true, "noclip msg send --to owner -"),
      result(20, 10, sent, "agent"),
      {
        kind: "text",
        id: "30:0",
        text: "Running the auth tests first to see the failure.",
      },
      {
        kind: "call",
        id: "40:0",
        callId: "test",
        tool: "exec",
        name: "Bash",
        title: "go test -count=20 ./auth/...",
        command: { text: "go test -count=20 ./auth/..." },
      },
      run(50, "inbox", false, "noclip msg inbox"),
      result(60, 50, read, "owner"),
      { kind: "text", id: "70:0", text: messages[2]!.body! },
      run(
        80,
        "ask",
        true,
        "noclip msg ask --option A --option B 'Open the draft now?'",
      ),
      result(90, 80, question, "agent"),
    ],
    chat: messages.filter((m) => m.msg !== pending).map(chatMeta),
  };
  builder.chatQuestion = {
    msg: question,
    at: now,
    text: "Open the draft now?",
  };
  return { builder, chatPage, messages };
}

export function chatMeta(m: ChatMessage): ChatMeta {
  return {
    msg: m.msg,
    at: m.createdAt,
    dir: m.dir,
    state: m.delivery.state,
    ...(m.slot ? { slot: m.slot } : {}),
    ...(m.senderConv ? { senderConv: m.senderConv } : {}),
    ...(m.autoReply ? { autoReply: true } : {}),
    ...(m.replyTo ? { replyTo: m.replyTo } : {}),
    ...(m.deleted ? { deleted: true } : {}),
    attachments: m.attachments,
  };
}
