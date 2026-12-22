import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { PairingError } from "../client/index.ts";
import type { Connection } from "./connection.ts";

@customElement("hub-pairing")
export class HubPairing extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor connection!: Connection;
  @state() accessor code = "";
  @state() accessor name = /iPhone|iPad/.test(navigator.userAgent)
    ? "iPhone · Safari"
    : /Android/.test(navigator.userAgent)
      ? "Android phone"
      : "This browser";
  @state() accessor busy = false;
  @state() accessor error = "";
  private retryAt = 0;
  protected createRenderRoot() {
    return this;
  }
  protected firstUpdated() {
    void this.connection.foresee();
  }
  private async submit(event: SubmitEvent) {
    event.preventDefault();
    if (this.busy) return;
    if (Date.now() < this.retryAt) {
      this.error = "Too many pairing requests; wait before retrying.";
      return;
    }
    this.busy = true;
    this.error = "";
    try {
      await this.connection.pair(this.code, this.name);
    } catch (error) {
      this.error = error instanceof Error ? error.message : String(error);
      if (error instanceof PairingError) {
        if (error.triesLeft !== undefined)
          this.error += ` · ${error.triesLeft} tries left`;
        if (error.retryAfterMs !== undefined) {
          this.retryAt = Date.now() + error.retryAfterMs;
          this.error += ` · Try again in ${Math.ceil(error.retryAfterMs / 1000)} seconds`;
        }
        if (error.code === "unreachable")
          this.error += ". Check the URL and your network.";
      }
    } finally {
      this.busy = false;
    }
  }
  protected render() {
    const c = this.connection;
    return html`<section class="standard-page pairing" data-testid="pairing">
      <h1>${c.phase === "paired" ? "Paired." : "Pair this device"}</h1>
      ${c.reason ? html`<p role="alert">${c.reason}</p>` : nothing}
      ${
        c.phase === "paired"
          ? html`
              ${
                c.pushAvailable
                  ? html`<button
                      class="primary"
                      @click=${() => {
                        void c
                          .notificationsOn()
                          .then(() => c.connect())
                          .catch((e) => {
                            this.error = String(e);
                          });
                      }}
                    >
                      Turn on notifications
                    </button>`
                  : html`<p>Add to Home Screen to get notifications</p>`
              }
              <button
                @click=${() => {
                  void c.connect();
                }}
              >
                Continue
              </button>
            `
          : html`<p>
                Run <code>noclip pair</code> on the hub machine and type the
                code it prints.
              </p>
              <form @submit=${(e: SubmitEvent) => this.submit(e)}>
                <label for="pair-code">Code</label>
                <input
                  id="pair-code"
                  name="code"
                  placeholder="K7QF-3MZD"
                  .autocomplete=${"one-time-code"}
                  autocapitalize="characters"
                  spellcheck="false"
                  .value=${this.code}
                  @input=${(e: Event) => {
                    const input = e.target as HTMLInputElement;
                    const value = input.value
                      .toUpperCase()
                      .replace(/[^A-Z0-9]/g, "")
                      .slice(0, 8);
                    this.code =
                      value.length > 4
                        ? `${value.slice(0, 4)}-${value.slice(4)}`
                        : value;
                    input.value = this.code;
                    // Ask again just before Pair can be pressed: the hub may answer by now.
                    if (this.code.length === 9) void this.connection.foresee();
                  }}
                  required
                />
                <label for="pair-name">Device name</label>
                <input
                  id="pair-name"
                  name="name"
                  autocomplete="off"
                  maxlength="128"
                  .value=${this.name}
                  @input=${(e: Event) => {
                    this.name = (e.target as HTMLInputElement).value;
                  }}
                  required
                />
                ${c.loss ? html`<p role="status" data-testid="pairing-loss">${c.loss}</p>` : nothing}
                <button
                  class="primary"
                  type="submit"
                  ?disabled=${this.busy || this.code.replace(/-/g, "").length !== 8 || !this.name.trim()}
                >
                  ${this.busy ? "Pairing…" : "Pair"}
                </button>
              </form>`
      }
      ${this.error ? html`<p role="alert">${this.error}</p>` : nothing}
    </section>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-pairing": HubPairing;
  }
}
