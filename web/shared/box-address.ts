import type { BoxMachine } from "./protocol.ts";

/** A box agent's `m` (api.md §2.9). `:` can't occur in a machine's ID. */
export const boxMachine = (box: string): BoxMachine => `box:${box}`;
export const isBoxTarget = (m: string): m is BoxMachine => m.startsWith("box:");
