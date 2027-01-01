import { Signal } from "signal-polyfill";
import { reportOf } from "./harness.ts";
import type { HubStore } from "./model.ts";

/** Asking harnesses for their models (api.md, "Asking a harness for its models"). What they tell
 * comes with the boxes: here is only how the asking goes. */
export class ModelLists {
  private states = new Signal.State<
    Record<string, "asking" | "failed" | undefined>
  >({});
  private answers = new Map<string, Promise<boolean>>();
  /** Whether a harness is being asked, or told none when it was asked last. */
  state(harness: string | undefined) {
    return harness ? this.states.get()[harness] : undefined;
  }
  /** Whether it has told its models. Whoever wants them while it's being asked waits for the same
   * answer. The hub knows when it's too soon to ask the harness again, and answers at once. */
  ask(model: HubStore, harness: string) {
    const asked =
      this.answers.get(harness) ??
      this.send(model, harness).finally(() => this.answers.delete(harness));
    this.answers.set(harness, asked);
    return asked;
  }
  private async send(model: HubStore, harness: string) {
    if (!model.online || !model.boxSupport?.askModels) return false;
    if (!reportOf(model, harness)?.models) return false;
    const now = (state?: "asking" | "failed") =>
      this.states.set({ ...this.states.get(), [harness]: state });
    now("asking");
    const reply = await model.askRequest({
      t: "models.ask",
      id: model.id(),
      harness,
    });
    now(reply?.t === "ok" ? undefined : "failed");
    return reply?.t === "ok";
  }
}
