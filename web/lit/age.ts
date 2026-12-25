import { LitElement, html, nothing } from "lit";
import type { PropertyValues } from "lit";
import { customElement, property } from "lit/decorators.js";
import { SignalWatcher, signal } from "@lit-labs/signals";

const tick = signal(Date.now());
let viewers = 0;
let timer: ReturnType<typeof setInterval> | undefined;

/** One shared clock; only visible age labels subscribe, never the app/store. */
@customElement("hub-age")
export class HubAge extends SignalWatcher(LitElement) {
  @property({ type: Number }) accessor since = 0;
  @property({ type: Number }) accessor now = Date.now();
  @property({ type: Boolean }) accessor precise = false;
  private mounted = Date.now();
  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    this.mounted = Date.now();
    if (viewers++ === 0) timer = setInterval(() => tick.set(Date.now()), 1000);
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    if (--viewers === 0) clearInterval(timer);
  }
  protected willUpdate(changes: PropertyValues<this>) {
    if (changes.has("now")) this.mounted = Date.now();
  }
  protected render() {
    const seconds = Math.max(
      0,
      Math.floor(
        (this.now + Math.max(0, tick.get() - this.mounted) - this.since) / 1000,
      ),
    );
    return html`${span(seconds, this.precise)}`;
  }
}
/** A length of time in seconds, minutes or hours; `precise`ly, minutes with their seconds. */
export function span(seconds: number, precise = false) {
  if (precise && seconds >= 60 && seconds < 3600)
    return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
  return seconds < 60
    ? `${seconds}s`
    : seconds < 3600
      ? `${Math.floor(seconds / 60)}m`
      : `${Math.floor(seconds / 3600)}h`;
}
/** The age of something since then; none of 0, a time that isn't known. */
export const age = (since: number, now: number) =>
  since ? html`<hub-age .since=${since} .now=${now}></hub-age>` : nothing;
declare global {
  interface HTMLElementTagNameMap {
    "hub-age": HubAge;
  }
}
