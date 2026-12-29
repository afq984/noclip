/** The mock hub's folders of the host, for `folder.list` and `folder.create` (protocol.ts). */
import type { ErrorCode, FolderRow, HubMessage } from "./protocol.ts";

type Listed = Omit<Extract<HubMessage, { t: "folder.listed" }>, "t" | "re">;
type Why = NonNullable<NonNullable<Extract<HubMessage, { t: "err" }>["detail"]>["why"]>;
/** `later`: it's for the next request that asks for rows after some. */
export type FolderRefusal = { why: Why; folder: string; box?: string; boxFolder?: string; later?: true };
/** What the host has, as paths with the home as `~`. */
export type Folders = {
  folders: string[];
  files?: string[];
  links?: Record<string, string>;
  /** By folder: how many of its names a start can't take. */
  left?: Record<string, number>;
  /** Folders too large to list whole. */
  cut?: string[];
  /** Files whose size and time the filesystem doesn't answer with. */
  unread?: string[];
  /** Folders whose first page has no rows, and more after it. */
  slowStart?: string[];
  /** Folders whose pages have no rows and always the same `next`, as a broken hub's might. */
  stuck?: string[];
};
export const folderCode: Partial<Record<Why, ErrorCode>> = { busy: "busy" };

const sample: Folders = {
  folders: ["~", "~/blog", "~/d", "~/d/noclip", "~/d/noclip/web", "~/d/notes", "~/Documents",
    "~/.cache", "~/.config", "~/.ssh", "~/s", "~/src", "/", "/data", "/data/ref"],
  files: ["~/d/notes.md", "~/d/noclip/go.mod", "~/d/noclip/README.md"],
  links: { "~/ref": "/data/ref" },
};
const under = (folder: string, name: string) => (folder === "/" ? `/${name}` : `${folder}/${name}`);
/** The home as the mock host has it, and when each of its files was changed. */
export const mockHome = "/home/me";
const changed = Date.UTC(2026, 11, 28, 9, 54);

/** As the hub reads a folder that's asked for: one "~/" in front is the home. */
export const shownFolder = (asked: string) => {
  if (!asked || asked === "~" || asked === mockHome) return "~";
  if (asked.startsWith(`${mockHome}/`)) return `~${asked.slice(mockHome.length)}`;
  if (asked.startsWith("/")) return asked;
  return `~/${asked.startsWith("~/") ? asked.slice(2) : asked}`;
};

export class MockFolders {
  /** Whether the next welcome says that the hub lists and creates folders. */
  offered = true;
  /** And that it lists files too, to browse. */
  browses = true;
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
    const path = shownFolder(asked);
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
  /** A folder's rows with its files: folders and links to them first, then all else. */
  private all(folder: string) {
    const prefix = under(folder, "");
    const inside = (path: string) =>
      path.startsWith(prefix) && path.length > prefix.length && !path.slice(prefix.length).includes("/");
    const folders: FolderRow[] = this.names(folder).filter((row) => {
      const to = row.to;
      return to === undefined || this.has.folders.includes(to);
    });
    const file = (path: string) => ({
      file: true as const,
      ...(this.has.unread?.includes(path) ? {} : { size: path.length * 100, modified: changed }),
    });
    const rest: FolderRow[] = (this.has.files ?? []).filter(inside)
      .map((path) => ({ name: path.slice(prefix.length), ...file(path) }));
    for (const [path, to] of Object.entries(this.has.links ?? {}))
      if (inside(path) && !this.has.folders.includes(to))
        rest.push({ name: path.slice(prefix.length), ...(this.has.files?.includes(to) ? { to, ...file(to) } : { dead: true }) });
    rest.sort((a, b) => a.name.localeCompare(b.name, "en", { numeric: true }));
    return [...folders, ...rest];
  }
  private refused(after?: string) {
    const at = this.refusals.findIndex((r) => !r.later || after !== undefined);
    return at < 0 ? undefined : this.refusals.splice(at, 1)[0];
  }
  list(asked: string, hidden: boolean, after?: string, files = false): Listed | FolderRefusal {
    const refused = this.refused(after);
    if (refused) return refused;
    const real = this.real(asked);
    if ("why" in real) return real;
    const { folder } = real;
    if (this.has.stuck?.includes(folder))
      return { folder, rows: [], hidden: 0, left: 0, next: "\0stuck", ...(files ? { path: folder.replace(/^~/, mockHome) } : {}) };
    const all = files ? this.all(folder) : this.names(folder);
    const rows = hidden ? all : all.filter((row) => !row.name.startsWith("."));
    const slow = after === undefined && !!this.has.slowStart?.includes(folder);
    const gap = "\0first";
    const at = after === undefined || after === gap ? 0 : rows.findIndex((row) => row.name === after) + 1;
    const page = slow ? [] : rows.slice(at, at + this.page);
    const cut = this.has.cut?.includes(folder);
    return {
      folder,
      ...(folder === shownFolder(asked) ? {} : { from: shownFolder(asked) }),
      rows: page,
      ...(cut ? { cut: true as const } : { total: rows.length }),
      hidden: all.length - rows.length,
      left: this.has.left?.[folder] ?? 0,
      ...(slow ? { next: gap } : at + page.length < rows.length ? { next: page.at(-1)!.name } : {}),
      ...(files ? { path: folder.replace(/^~/, mockHome) } : {}),
    };
  }
  create(asked: string, name: string): { made: string } | FolderRefusal {
    const refused = this.refused();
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
