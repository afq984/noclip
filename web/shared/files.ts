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
export type FileContents =
  | { kind: "text" | "binary" | "large" | "unknown_large" | "image"; size: number; modified: number; data?: string; error?: never }
  | { error: "gone" | "folder" | "denied" | "offline" | "unreadable" | "busy" | "read_pending" | "box_offline" | "box_old" | "box_reply" | "special" | "timeout" | "changed"; reason?: string };

export interface AttachLimits {
  imageBytes: number;
  textBytes: number;
  messageBytes: number;
  perMessage: number;
}
export type FileRequest =
  // fetch: a text too large to send in the reply is given as an address instead.
  | { t: "file.open"; id: string; m: string; path: string; fetch?: true }
  | { t: "file.ticket"; id: string; m: string; path: string; v?: string }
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
export type FileReply =
  | { t: "file.content"; re: string; file: FileContents; content?: string; download?: string; downloadTTL?: number }
  | { t: "file.ticket"; re: string; download: string; downloadTTL: number }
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
export function displayText(text: string) {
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
  return displayText(name).replaceAll("\n", "␊").replaceAll("\t", "␉")
    .replace(/[\u2028\u2029]/g, (c) => "\\u" + c.charCodeAt(0).toString(16));
}
