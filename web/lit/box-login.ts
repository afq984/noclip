import { Signal } from "signal-polyfill";
import type { Box, LoginCopy } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

/** A copy this app asked for. `done` is unset while it is on its way. */
export type LoginAsk = { asked: string[]; done?: Record<string, LoginCopy> };

/** The hub has a box's logins to copy again: it says so, and the box is one of its own. */
export const copiesLogins = (model: HubStore, box: Box) =>
  !!model.boxSupport?.copyLogin &&
  !model.boxSupport.off &&
  !box.kind &&
  !box.deletion &&
  box.phase !== "deleting" &&
  box.harnesses.length > 0;

export const harnessName = (model: HubStore, kind: string) =>
  model.boxSupport?.harnesses.find((h) => h.kind === kind)?.name ?? kind;

/** The box is known to have had no copy of this login yet. */
export const neverCopied = (model: HubStore, box: Box, kind: string) =>
  !!box.noLogin?.[kind] || model.boxCreate.noLogin(box.box).includes(kind);

/** What's said of a copy that didn't happen. The box's and the harness's own words never are. */
export function loginTrouble(
  model: HubStore,
  box: Box,
  kind: string,
  result: LoginCopy,
) {
  const name = harnessName(model, kind);
  return {
    copied: "",
    none: `No ${name} login to copy. Log in to ${name} on Host first.`,
    failed: `Couldn't copy the ${name} login.${neverCopied(model, box, kind) ? "" : " The box still has the old one."}`,
    unknown: `Can't tell if the ${name} login was copied. Copy it again to be sure.`,
    // About the box, not one login: said once, however many were asked for.
    restart: `Nothing was copied. Box ${box.label} was started before noclip could do this. When its agents are done, stop the box, start it again and copy once more.`,
  }[result];
}

/** What running agents do with the new login. noclip doesn't stop them for it. */
export function rereads(model: HubStore, kind: string) {
  const does = model.boxSupport?.harnesses.find(
    (h) => h.kind === kind,
  )?.rereadsLogin;
  if (does) return "Agents in the box use it from their next message.";
  // An earlier hub doesn't say that a harness's agents don't.
  return does === false
    ? "Running agents keep the old login. Stop one and send it a message to use the new one."
    : "If an agent's login is still rejected, stop the agent and send a message.";
}

/** The copies of logins into boxes this app has asked for, which closing a sheet doesn't end.
 * Nothing is sent again or kept over a reload. */
export class BoxLogins {
  private list = new Signal.State(new Map<string, LoginAsk>());

  of(box: string) {
    return this.list.get().get(box);
  }
  clear(box: string) {
    if (!this.of(box)?.done) return;
    const next = new Map(this.list.get());
    next.delete(box);
    this.list.set(next);
  }
  /** Drops an answer that asked for a restart of the box, once it may have had one. */
  forgetRestart(box: string) {
    if (Object.values(this.of(box)?.done ?? {}).includes("restart"))
      this.clear(box);
  }
  reset() {
    this.list.set(new Map());
  }
  async copy(model: HubStore, box: Box, harnesses: string[]) {
    const id = box.box;
    const last = this.of(id);
    if (!model.online || !harnesses.length || (last && !last.done)) return;
    const mine: LoginAsk = { asked: harnesses };
    this.list.set(new Map(this.list.get()).set(id, mine));
    const reply = await model.askRequest({
      t: "box.copyLogin",
      id: model.id(),
      box: id,
      harnesses,
    });
    if (this.of(id) !== mine) return;
    // Only an error that says so means that nothing was sent to the box.
    const all: LoginCopy =
      reply?.t === "err" &&
      reply.code !== "outcome_unknown" &&
      reply.code !== "internal"
        ? "failed"
        : "unknown";
    const got = reply?.t === "ok" ? reply.logins : undefined;
    const done = Object.fromEntries(
      harnesses.map((kind) => [kind, got?.[kind] ?? all]),
    );
    this.list.set(new Map(this.list.get()).set(id, { asked: harnesses, done }));
    for (const kind of harnesses)
      if (done[kind] === "copied") model.boxCreate.copied(id, kind);
  }
}
