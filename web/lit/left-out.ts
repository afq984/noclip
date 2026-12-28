import type { LocalData } from "./storage.ts";

const storageKey = "leftOut";

/** The conversation that first said of a folder that the agent doesn't use its settings, by the
 * folder. The line stays there, and later conversations on this device go without it. */
export class LeftOut {
  private said: Record<string, string> = {};

  restore(said: Record<string, string> | undefined) {
    this.said = said ?? {};
  }
  /** Whether the line stands in this conversation. */
  shows(folders: string[], conversation: string) {
    return folders.some(
      (folder) => (this.said[folder] ?? conversation) === conversation,
    );
  }
  shown(storage: LocalData, folders: string[], conversation: string) {
    const first = folders.filter((folder) => !this.said[folder]);
    if (!first.length) return;
    this.said = {
      ...this.said,
      ...Object.fromEntries(first.map((folder) => [folder, conversation])),
    };
    void storage.set(storageKey, this.said);
  }
}
