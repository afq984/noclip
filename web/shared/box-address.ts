import type { BoxMachine } from "./protocol.ts";

/** A box agent's `m` (api.md §2.9). `:` can't occur in a machine's ID. */
export const boxMachine = (box: string): BoxMachine => `box:${box}`;
export const isBoxTarget = (m: string): m is BoxMachine => m.startsWith("box:");
/** A box send's `rid`: `b` and 64 random hex digits, which no terminal's can be. */
export const boxRid = () =>
  "b" + Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) => b.toString(16).padStart(2, "0")).join("");
export const isBoxRid = (rid: string) => /^b[0-9a-f]{64}$/.test(rid);
