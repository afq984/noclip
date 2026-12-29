import type { EventID } from "./protocol.ts";

export type ChatFilter = "all" | "chat" | "log";
export interface ChatSlot {
  key: string;
  event: EventID;
}
export interface ChannelCall {
  op: string;
  to?: string;
  owner: boolean;
}
export interface ChannelResult {
  msgs: { msg: string; by: "agent" | "owner"; owner?: boolean }[];
  refused?: string;
}
export type ChatDelivery =
  | "sending"
  | "held"
  | "queued"
  | "delivered"
  | "read"
  | "refused"
  | "failed"
  | "expired"
  | "cancelled";
export interface Attachment {
  id: string;
  name: string;
  media: string;
  bytes: number;
  kind: "image" | "text";
  url: string;
  width?: number;
  height?: number;
  frames?: number;
}
export interface ChatAnswer {
  to: string;
  picks: number[];
  labels: string[];
  text?: string;
  by: { device: string; name: string };
  at: number;
}
export interface FilePosition {
  line?: number;
  column?: number;
  endLine?: number;
  heading?: string;
}
/** A file as the file view is asked for it. `since`: when the text that names it was written. */
export interface FilePlace extends FilePosition {
  machine: string;
  path: string;
  since?: number;
  /** A tool's step names it, not a link in a text: `since` is that step's time. */
  step?: true;
  /** A comment's lines, not a link to them: the file is shown as it always is, scrolled there. */
  near?: true;
  /** The waiting comment to scroll to. */
  comment?: string;
  /** A picture as the agent saw it, for when the file has changed or gone. */
  seen?: {
    url: string;
    media: string;
    bytes: number;
    width?: number;
    height?: number;
  };
}
export interface FileLink extends FilePosition {
  occurrence: number;
  digest: string;
  machine: string;
  path: string;
}
export type FileContents =
  | { kind: "text" | "binary" | "large" | "unknown_large" | "image"; size: number; modified: number; data?: string; error?: never }
  | { error: "gone" | "folder" | "denied" | "offline" | "unreadable" | "busy" | "read_pending" | "box_offline" | "box_old" | "box_reply" | "special" | "timeout" | "changed"; reason?: string };

export interface ChatMessage {
  msg: string;
  thread: string;
  seq: number;
  version?: number;
  dir: "in" | "out";
  peer: { addr: string; label: string };
  createdAt: number;
  body?: string;
  attachments: Attachment[];
  fileLinks?: FileLink[];
  replyTo?: string;
  awaitsReply: boolean;
  autoReply: boolean;
  slot?: ChatSlot;
  conversation?: string;
  senderConv?: string;
  readConv?: string;
  deleted?: true;
  question?: {
    question: string;
    options?: { label: string; hint?: string }[];
    multiSelect?: boolean;
    allowText: boolean;
    state: "open" | "answered" | "closed" | "expired";
    closed?: string;
    answer?: ChatAnswer;
  };
  answer?: ChatAnswer;
  delivery: {
    state: ChatDelivery;
    rungAt?: number;
    readAt?: number;
    reason?: string;
    cancellable: boolean;
  };
}
export interface ChatWindow {
  conv: string;
  since?: number;
  start: number;
  end: number;
  fromStart: boolean;
}
export interface AttachLimits {
  imageBytes: number;
  textBytes: number;
  messageBytes: number;
  perMessage: number;
}
export interface ChatAgent {
  chat?: {
    state: "off" | "on" | "unavailable";
    reason?: "no_hooks" | "codex_daemon" | "agy_chat" | "headless" | "ended";
    since?: number;
    idleWake: boolean;
    unread?: number;
  };
  unreadChat?: number;
  chatQuestion?: { msg: string; text: string; at: number };
}
type AgentRef = { m: string; term: string };
export type ChatRequest =
  // fetch: a text too large to send in the reply is given as an address instead.
  | { t: "file.open"; id: string; m: string; path: string; fetch?: true }
  | { t: "file.ticket"; id: string; m: string; path: string; v?: string }
  | ({ t: "chat.set"; id: string; on: boolean } & AgentRef)
  | ({
      t: "chat.send";
      id: string;
      cid: string;
      body: string;
      attachments: string[];
      replyTo?: string;
    } & AgentRef)
  | {
      t: "chat.answer";
      id: string;
      cid: string;
      msg: string;
      picks: number[];
      text?: string;
    }
  | { t: "chat.cancel"; id: string; msg: string }
  | { t: "chat.delete"; id: string; msg?: string; thread?: string }
  | ({ t: "chat.seen"; upTo: string } & AgentRef)
  | ({
      t: "chat.history";
      id: string;
      conv?: string;
      before?: string;
      limit?: number;
      tail?: true;
      window?: ChatWindow;
      skipTails?: string[];
    } & AgentRef)
  | { t: "chat.get"; id: string; msgs: string[]; peer?: { m: string; key: string } }
  | {
      t: "blob.begin";
      id: string;
      name: string;
      media: string;
      bytes: number;
      sha256: string;
    }
  /** Whether the hub still has these uploads; at most 20. */
  | { t: "blob.query"; id: string; blobs: string[] };
export interface PeerMessage {
  dir: "in" | "out";
  from: string;
  to: string;
  state: "queued" | "claimed" | "read" | "expired" | "failed" | "cancelled";
  reason?: string;
  awaitsReply?: boolean;
  autoReply?: boolean;
  answered?: boolean;
  answerAutoReply?: boolean;
}

export type PeerChat = Record<string, PeerMessage>;

export type ChatReply =
  | { t: "file.content"; re: string; file: FileContents; content?: string; download?: string; downloadTTL?: number }
  | { t: "file.ticket"; re: string; download: string; downloadTTL: number }
  | { t: "chat.msg"; re?: string; version: number; msg: ChatMessage }
  | { t: "chat.page"; re: string; msgs: ChatMessage[]; more: boolean; bounded?: boolean; peerChat?: PeerChat }
  | { t: "chat.ready" | "chat.more"; since: number }
  | { t: "blob.ready"; re: string; blob: string; put: string }
  | {
      t: "blob.states";
      re: string;
      blobs: {
        blob: string;
        state: "ready" | "pending" | "gone";
        name?: string;
        media?: string;
        bytes?: number;
        width?: number;
        height?: number;
        url?: string;
      }[];
    };

// Match the hub's AskDisplay for locally staged and previously cached strings.
export function chatDisplay(text: string) {
  return text
    .replace(/\r\n?/g, "\n")
    .replace(
      /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g,
      (char) => {
        const code = char.charCodeAt(0);
        if (code < 0x20) return String.fromCharCode(0x2400 + code);
        if (code === 0x7f) return "␡";
        return "\\u" + code.toString(16).padStart(4, "0");
      },
    );
}

export function attachmentName(name: string) {
  return chatDisplay(name).replaceAll("\n", "␊").replaceAll("\t", "␉")
    .replace(/[\u2028\u2029]/g, (c) => "\\u" + c.charCodeAt(0).toString(16));
}
