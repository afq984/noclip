import { LitElement, html, nothing } from "lit";
import { icon } from "./icons.ts";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import type { HubStore } from "./model.ts";
import type { Connection } from "./connection.ts";
import { atDesk } from "./enter.ts";
@customElement("hub-settings")
export class HubSettings extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor connection!: Connection;
  @property({ attribute: false }) accessor showHealth = () => {};
  /** Reloads the app; answers with why it didn't. */
  @property({ attribute: false }) accessor reload = async (): Promise<
    string | undefined
  > => undefined;
  @state() private accessor reloadFailed = "";
  protected createRenderRoot() {
    return this;
  }
  protected render() {
    const m = this.model;
    // This computer's is its link to herdr: said by the list's rule, so not to someone who
    // doesn't use it. Other computers were added by the user.
    const machines = m.machines.filter(
      (machine) =>
        machine.m !== "local" ||
        machine.state === "up" ||
        machine.state === "incompatible" ||
        m.agents.some((a) => a.m === "local"),
    );
    // What only concerns agents in a terminal is left out while there's no machine for them:
    // chat with them, word of a machine that's gone, and held approvals. Host agents have none.
    const terminals = machines.length > 0;
    const drafts = new Set([
        ...Object.keys(m.drafts).filter((key) => m.drafts[key]),
        ...m.boxFiles.keys,
      ]).size,
      held =
        m.pending.filter((p) => p.state === "held" && !p.dismissed).length +
        m.boxSends.unsent;
    return html`<div class="settings">
      <h2 class="section-heading">Notifications</h2>
      <div class="set-group">
        ${
          this.connection.mock
            ? html`<p class="muted">
                Notifications are unavailable in this mock preview.
              </p>`
            : !this.connection.pushAvailable
              ? html`<p>Add to Home Screen to get notifications</p>`
              : Notification.permission === "denied"
                ? html`<p>Blocked in the system settings for this app</p>`
                : html`<button
                    ?disabled=${!m.online}
                    @click=${() => {
                      void (
                        this.connection.notifications
                          ? this.connection.notificationsOff()
                          : this.connection.notificationsOn()
                      ).catch((e) => {
                        m.error = String(e);
                      });
                    }}
                  >
                    ${this.connection.notifications ? "Turn off notifications" : "Turn on notifications"}
                  </button>`
        }${(
          [
            ["needsYou", "Needs you"],
            ["finished", "Finished"],
            ["chat", "Chat messages"],
            ["showText", "Show message text"],
            ["unreachable", "Machine not connected"],
          ] as const
        )
          .filter(
            ([key]) => terminals || (key !== "chat" && key !== "unreachable"),
          )
          .map(
            ([key, label]) =>
              html`<label class="setting-row"
                ><span>${label}</span
                ><span class="switch-box"
                  ><input
                    type="checkbox"
                    .checked=${m.rules?.[key] ?? key === "chat"}
                    ?disabled=${!m.online || !m.rules}
                    @change=${(e: Event) => m.setRules({ [key]: (e.target as HTMLInputElement).checked })} /><span
                    class="switch"
                    aria-hidden="true"
                  ></span></span
              ></label>`,
          )}
      </div>
      ${
        terminals
          ? html`<h2 class="section-heading">Approvals</h2>
              <p class="muted">
                Held command approvals wait up to 10 minutes for your devices.
                An agent's own switch, in its
                <span class="drawn">${icon("more")}</span
                ><span class="sr-only">More</span> sheet, overrides this.
              </p>
              <div class="set-group">
                ${m.approvalDefaults.map(
                  (approval) =>
                    html`<label class="setting-row"
                        ><span>Hold ${approval.name} approvals</span
                        ><span class="switch-box"
                          ><input
                            type="checkbox"
                            .checked=${approval.hold}
                            ?disabled=${!m.online}
                            @change=${(event: Event) => {
                              const input = event.target as HTMLInputElement;
                              const hold = input.checked;
                              input.checked = approval.hold;
                              m.send({
                                t: "approvals.default.set",
                                id: m.id(),
                                kind: approval.kind,
                                hold,
                              });
                            }} /><span
                            class="switch"
                            aria-hidden="true"
                          ></span></span
                      ></label>
                      ${
                        approval.holdShowsDialog
                          ? html`<p class="muted">
                              ${approval.name} may show a dialog during the
                              hold.
                            </p>`
                          : nothing
                      }`,
                )}
              </div>`
          : nothing
      }
      <h2 class="section-heading">Display on this device</h2>
      <div class="set-group">
        <div class="setting-row">
          <span>Theme</span><span class="muted">Follows your system</span>
        </div>
        <label class="setting-row"
          ><span>Hide thinking</span
          ><span class="switch-box"
            ><input
              type="checkbox"
              .checked=${m.thinkingHidden}
              @change=${(e: Event) => m.setThinking((e.target as HTMLInputElement).checked)} /><span
              class="switch"
              aria-hidden="true"
            ></span></span
        ></label>
        <label class="setting-row"
          ><span>Show unsupported records</span
          ><span class="switch-box"
            ><input
              type="checkbox"
              .checked=${m.recordsShown}
              @change=${(e: Event) => m.setRecords((e.target as HTMLInputElement).checked)} /><span
              class="switch"
              aria-hidden="true"
            ></span></span
        ></label>
        <p class="muted">Entries in a conversation that noclip doesn't know.</p>
      </div>
      <p class="muted">
        ${
          atDesk()
            ? "Enter sends. Shift + Enter starts a new line."
            : "Ctrl / ⌘ + Enter sends. Enter starts a new line."
        }
      </p>
      ${
        drafts || held
          ? html`<h2 class="section-heading">Saved on this device</h2>
              <p>
                ${drafts} ${drafts === 1 ? "draft" : "drafts"} · ${held} held
                ${held === 1 ? "message" : "messages"}
              </p>`
          : nothing
      }
      ${
        machines.length
          ? html`<h2 class="section-heading">Machines</h2>
              <div class="set-group">
                ${machines.map(
                  (machine) =>
                    html`<div class="setting-row">
                      <span>${machine.label}</span
                      ><span
                        >${machine.state === "up" ? "✓ Connected" : "Not connected"}</span
                      >
                    </div>`,
                )}
              </div>`
          : nothing
      }
      <h2 class="section-heading">Devices</h2>
      <div class="set-group">
        ${m.devices.map(
          (d) =>
            html`<div class="setting-row">
              <span>${d.name}${d.current ? " · this device" : ""}</span>${
                !d.current
                  ? html`<button
                      ?disabled=${!m.online}
                      @click=${() => {
                        if (
                          confirm(
                            `Revoke ${d.name}? It loses access until paired again.`,
                          )
                        )
                          m.send({
                            t: "devices.revoke",
                            id: m.id(),
                            device: d.id,
                          });
                      }}
                    >
                      Revoke
                    </button>`
                  : nothing
              }
            </div>`,
        )}
      </div>
      <div class="set-acts">
        <button
          type="button"
          data-once
          aria-busy=${this.connection.reloading}
          @click=${async () => {
            if (this.connection.reloading) return;
            this.reloadFailed = "";
            const said = await this.reload();
            // Settings left meanwhile, also if opened again: the app's line for errors says it.
            if (this.isConnected) this.reloadFailed = said ?? "";
            else if (said) this.model.error = said;
          }}
        >
          ${this.connection.reloading ? html`<span class="spinner"></span>Reloading…` : "Reload noclip"}</button
        >${
          !this.connection.mock
            ? html`<button
                @click=${() => {
                  if (
                    confirm(
                      "Unpair? This deletes drafts, held messages and the cache on this device.",
                    )
                  )
                    void this.connection.unpair().catch((e) => {
                      m.error = String(e);
                    });
                }}
              >
                Unpair this device
              </button>`
            : nothing
        }<button
          class="text-button"
          @click=${() => {
            this.showHealth();
          }}
        >
          Connection details
        </button>
      </div>
      ${this.reloadFailed ? html`<p role="alert">${this.reloadFailed}</p>` : nothing}
      <p class="license-note">
        Markdown parser © 2026 Altan Sarisin ·
        <a href="/COLLIE-LICENSE">MIT license</a><br />
        Design tokens after T3 Code © 2026 T3 Tools Inc. ·
        <a href="/T3CODE-LICENSE">MIT license</a><br />
        Palette from Tailwind CSS © Tailwind Labs, Inc. ·
        <a href="/TAILWIND-LICENSE">MIT license</a><br />
        Inter © 2016 The Inter Project Authors ·
        <a href="/INTER-LICENSE">SIL Open Font License</a>
      </p>
    </div>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-settings": HubSettings;
  }
}
