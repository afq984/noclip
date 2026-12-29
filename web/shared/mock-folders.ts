/** The mock hub's folders of the host, for `folder.list` and `folder.create` (protocol.ts). */
import type { ErrorCode, FolderRow, HubMessage } from "./protocol.ts";

type Listed = Omit<Extract<HubMessage, { t: "folder.listed" }>, "t" | "re">;
type Why = NonNullable<NonNullable<Extract<HubMessage, { t: "err" }>["detail"]>["why"]>;
export type FolderRefusal = { why: Why; folder: string; box?: string; boxFolder?: string };
/** What the host has, as paths with the home as `~`. */
export type Folders = {
  folders: string[];
  files?: string[];
  links?: Record<string, string>;
  /** By folder: how many of its names a start can't take. */
  left?: Record<string, number>;
  /** Folders too large to list whole. */
  cut?: string[];
};
export const folderCode: Partial<Record<Why, ErrorCode>> = { busy: "busy" };

const sample: Folders = {
  folders: ["~", "~/blog", "~/d", "~/d/noclip", "~/d/noclip/web", "~/d/notes", "~/Documents",
    "~/.cache", "~/.config", "~/.ssh", "~/s", "~/src", "/", "/data", "/data/ref"],
  files: ["~/d/notes.md"],
  links: { "~/ref": "/data/ref" },
};
const under = (folder: string, name: string) => (folder === "/" ? `/${name}` : `${folder}/${name}`);
/** As the hub reads a folder that's asked for: one "~/" in front is the home. */
const shown = (asked: string) => {
  if (!asked || asked === "~") return "~";
  if (asked.startsWith("/")) return asked;
  return `~/${asked.startsWith("~/") ? asked.slice(2) : asked}`;
};

export class MockFolders {
  /** Whether the next welcome says that the hub lists and creates folders. */
  offered = true;
  /** Rows to a page. */
  page = 200;
  private has: Folders = structuredClone(sample);
  /** Refusals that the next requests get, in order. */
  private refusals: FolderRefusal[] = [];
  set(has: Folders) {
    this.has = structuredClone(has);
  }
  refuse(refusal: FolderRefusal) {
    this.refusals.push(refusal);
  }
  /** The real folder, following links, or why there's none. */
  private real(asked: string): { folder: string } | FolderRefusal {
    const path = shown(asked);
    let folder = path.startsWith("/") ? "/" : "~";
    for (const part of path.slice(1).split("/").filter(Boolean)) {
      const next = under(folder, part);
      folder = this.has.links?.[next] ?? next;
      if (this.has.files?.includes(folder)) return { why: "not_folder", folder: path };
      if (!this.has.folders.includes(folder)) return { why: "missing", folder: path };
    }
    return { folder };
  }
  private names(folder: string) {
    const prefix = under(folder, "");
    const inside = (path: string) =>
      path.startsWith(prefix) && path.length > prefix.length && !path.slice(prefix.length).includes("/");
    const rows: FolderRow[] = this.has.folders.filter(inside).map((path) => ({ name: path.slice(prefix.length) }));
    for (const [path, to] of Object.entries(this.has.links ?? {}))
      if (inside(path)) rows.push({ name: path.slice(prefix.length), to });
    return rows.sort((a, b) => a.name.localeCompare(b.name, "en", { numeric: true }));
  }
  list(asked: string, hidden: boolean, after?: string): Listed | FolderRefusal {
    const refused = this.refusals.shift();
    if (refused) return refused;
    const real = this.real(asked);
    if ("why" in real) return real;
    const { folder } = real;
    const all = this.names(folder);
    const rows = hidden ? all : all.filter((row) => !row.name.startsWith("."));
    const at = after === undefined ? 0 : rows.findIndex((row) => row.name === after) + 1;
    const page = rows.slice(at, at + this.page);
    const cut = this.has.cut?.includes(folder);
    return {
      folder,
      ...(folder === shown(asked) ? {} : { from: shown(asked) }),
      rows: page,
      ...(cut ? { cut: true as const } : { total: rows.length }),
      hidden: all.length - rows.length,
      left: this.has.left?.[folder] ?? 0,
      ...(at + page.length < rows.length ? { next: page.at(-1)!.name } : {}),
    };
  }
  create(asked: string, name: string): { made: string } | FolderRefusal {
    const refused = this.refusals.shift();
    if (refused) return refused;
    const real = this.real(asked);
    if ("why" in real) return real;
    const made = under(real.folder, name);
    if (!name || name === "." || name === ".." || /[/\p{Cc}]/u.test(name) || new TextEncoder().encode(name).length > 255)
      return { why: "bad_name", folder: real.folder };
    if (this.has.folders.includes(made) || this.has.files?.includes(made) || this.has.links?.[made])
      return { why: "exists", folder: made };
    this.has.folders.push(made);
    return { made };
  }
}
