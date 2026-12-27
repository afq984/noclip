/** A host agent's pictures in its conversation (api.md §2.9): one that its answer names alone in
 * a paragraph, and one that a tool gave back. */
import { SignalWatcher } from "@lit-labs/signals";
import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ref } from "lit/directives/ref.js";
import { attachmentName } from "../shared/chat.ts";
import { boxMachine } from "../shared/box-address.ts";
import type { ImageStub, TextLink } from "../shared/protocol.ts";
import { fileSize } from "./attachments.ts";
import {
  busyTries,
  busyWait,
  choosePicture,
  fileDelay,
  openAgentFile,
  pictureFileName,
  PictureRetries,
  type Opened,
} from "./host-file.ts";
import type { HubStore } from "./model.ts";
import type { MediaSelection } from "./viewer.ts";

/** A few pictures are fetched at a time: the hub reads only so many files at once. */
const atOnce = 3;
/** One that neither comes nor fails gives up its turn, not to hold up the rest. */
const turnTime = 30_000;
let fetching = 0;
const queue: (() => void)[] = [];
/** Waits for a turn to fetch a picture. What it gives ends the turn. */
async function turn() {
  if (fetching >= atOnce) await new Promise<void>((next) => queue.push(next));
  else fetching++;
  let over = false;
  const done = () => {
    if (over) return;
    over = true;
    clearTimeout(timer);
    const next = queue.shift();
    if (next) next();
    else fetching--;
  };
  const timer = setTimeout(done, turnTime);
  return done;
}

/** Calls `near` once the element is within a screen or so of what its reader sees. */
function whenNear(element: Element, near: () => void) {
  const observer = new IntersectionObserver(
    (entries) => {
      if (!entries.some((entry) => entry.isIntersecting)) return;
      observer.disconnect();
      near();
    },
    {
      root: element.closest("[data-testid=transcript]"),
      rootMargin: "600px",
    },
  );
  observer.observe(element);
  return observer;
}

const least = { width: 224, height: 64 };
/** A picture taller than this, for its width, shows only its top. A phone's screen fits whole. */
const tallest = 2.4;

type Shape = { width?: number | undefined; height?: number | undefined };
const isTall = ({ width, height }: Shape) =>
  Math.max(height ?? 0, least.height) >
  Math.max(width ?? 0, least.width) * tallest;

/** A picture's box: of its shape if that's known, else of a file card's. `shown` is the shape of
 * what stands in it, where that may be another picture: only a tall one is cut. */
function frame(
  width: number | undefined,
  height: number | undefined,
  content: unknown,
  shown: Shape = { width, height },
) {
  const sized = !!width && !!height;
  // A tiny picture keeps a frame that words fit in; it stands in it at its own size.
  const w = Math.max(width ?? 0, least.width),
    h = Math.max(height ?? 0, least.height);
  const tall = sized && isTall({ width, height });
  const cut = tall && !!shown.width && isTall(shown);
  return html`<div
    class="picture-frame ${sized ? "" : "picture-frame--unsized"} ${cut ? "picture-frame--cut" : ""}"
    ${ref((element) => {
      if (!sized || !(element instanceof HTMLElement)) return;
      element.style.setProperty("--w", String(w));
      element.style.setProperty("--h", String(tall ? w * tallest : h));
    })}
  >
    ${content}
  </div>`;
}

/** A picture that an answer names, in a frame that has its shape before it comes, so that nothing
 * moves when it does. A tap opens the same picture. */
@customElement("hub-picture")
export class HubPicture extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor link!: TextLink;
  @property() accessor machine: string = boxMachine("host");
  @property({ type: Boolean }) accessor step = false;
  /** What the text calls it. */
  @property() accessor words = "";
  /** When the text was written. */
  @property({ attribute: false }) accessor since: number | undefined;
  @state() private accessor near = false;
  /** What the hub said of the file. */
  @state() private accessor answer: Opened | undefined;
  @state() private accessor broken: ReadonlySet<string> = new Set();
  /** The loaded picture's own size, for one the hub couldn't measure: its box was stopped. */
  @state() private accessor natural: Shape | undefined;
  private observer: IntersectionObserver | undefined;
  private retries = new PictureRetries();
  /** What the answer is of. */
  private asked = "";
  private asking = false;
  private done: (() => void) | undefined;
  private away = false;

  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    if (!this.near)
      // Once it's in the document: the transcript around it is found from there.
      queueMicrotask(() => {
        if (this.isConnected && !this.near)
          this.observer = whenNear(this, () => (this.near = true));
      });
  }
  disconnectedCallback() {
    this.observer?.disconnect();
    this.done?.();
    super.disconnectedCallback();
  }
  private get identity() {
    return `${this.machine}\n${this.link.path}\n${this.since ?? ""}`;
  }
  protected willUpdate(changed: PropertyValues<this>) {
    if (fileDelay(this.model, this.machine) && this.asked) this.again();
    // Back online, what gave no picture is worth another try.
    if (!this.model.online) this.away = true;
    else if (this.away) {
      this.away = false;
      if (this.broken.size) this.again();
    }
    if (
      !changed.has("link") &&
      !changed.has("since") &&
      !changed.has("machine")
    )
      return;
    if (this.asked && this.asked !== this.identity) this.again();
  }
  protected updated() {
    if (
      this.near &&
      !this.answer &&
      !this.asking &&
      this.model.online &&
      !fileDelay(this.model, this.machine)
    )
      void this.ask();
    // Nothing to load: the turn is over.
    if (this.answer && !this.querySelector("img")) this.done?.();
  }
  private again() {
    this.done?.();
    this.asked = "";
    this.answer = undefined;
    this.broken = new Set();
  }
  private async ask() {
    this.asking = true;
    const machine = this.machine;
    const identity = (this.asked = this.identity);
    const done = await turn();
    const still = () =>
      this.isConnected &&
      this.asked === identity &&
      this.identity === identity &&
      this.model.online;
    let answer: Opened | undefined;
    for (let tries = 0; still(); tries++) {
      const reply = await this.model.chat.request(
        {
          t: "file.open",
          id: this.model.id(),
          m: machine,
          path: this.link.path,
          // A file that's no picture is shown as its name: its text isn't wanted.
          fetch: true,
        },
        true,
      );
      // No reply: the connection is gone, and it's asked again when it's back.
      if (!reply) break;
      answer =
        reply.t === "file.content" ? reply : { file: { error: "unreadable" } };
      const { error } = answer.file;
      if ((error !== "busy" && error !== "read_pending") || tries >= busyTries)
        break;
      answer = undefined;
      await new Promise((next) => setTimeout(next, busyWait));
    }
    this.asking = false;
    if (answer && still()) {
      this.done = done;
      this.answer = answer;
    } else {
      done();
      // What it was asked about has changed meanwhile.
      if (this.isConnected && this.asked !== identity) this.requestUpdate();
    }
  }
  private async failed(url: string) {
    this.done?.();
    // Without a connection it says nothing of the picture: all is asked again.
    if (!this.model.online) return this.again();
    const answer = this.answer;
    if (url === answer?.download) {
      const retry = await this.retries.retry(this.machine, url);
      if (answer !== this.answer || !this.isConnected) return;
      if (retry) return this.again();
    }
    this.broken = new Set(this.broken).add(url);
    if (url === this.link.seen?.url) this.model.renewPictures();
  }
  private get name() {
    return attachmentName(
      this.link.path.slice(this.link.path.lastIndexOf("/") + 1),
    );
  }
  private tap(event: Event) {
    const { target: _, width, height, seen, ...place } = this.link;
    openAgentFile(
      this,
      this.machine,
      {
        ...place,
        ...(this.step ? { step: true } : {}),
        ...(this.since === undefined ? {} : { since: this.since }),
        ...(seen ? { seen } : {}),
      },
      event.currentTarget as HTMLElement,
    );
  }
  /** Takes a loaded picture's size. A card that begins above what the reader sees grows out of
   * their way: the transcript goes down by as much, so the text they read stays. */
  private async measured({
    naturalWidth: width,
    naturalHeight: height,
  }: HTMLImageElement) {
    const log = this.closest<HTMLElement>("[data-testid=transcript]");
    // What holds the card: two that stand side by side grow it only once.
    const holder = this.parentElement!;
    const before = holder.getBoundingClientRect().height;
    const above =
      !!log &&
      this.getBoundingClientRect().top < log.getBoundingClientRect().top;
    this.natural = { width, height };
    if (!above) return;
    await this.updateComplete;
    const grown = holder.getBoundingClientRect().height - before;
    if (grown) this.closest("hub-transcript")?.scrollAt(log.scrollTop + grown);
  }
  /** The same box whatever stands in it, so that its size is the same. */
  private frame(content: unknown, shown?: Shape) {
    const { width, height } = this.link.width
      ? this.link
      : this.link.seen?.width
        ? this.link.seen
        : (this.natural ?? {});
    return frame(width, height, content, shown);
  }
  protected render() {
    // Read here, so that it's drawn again when the hub is back.
    void this.model.online;
    const words = this.words || this.name;
    const answer = this.answer;
    const delay = fileDelay(this.model, this.machine, answer?.file);
    if (delay)
      return this.frame(
        html`<span class="picture-said"
          ><bdi>${this.name}</bdi> ·
          ${delay.frame}${
            delay.retry
              ? html` ·
                  <button
                    type="button"
                    class="text-button"
                    @click=${this.again}
                  >
                    Try again
                  </button>`
              : nothing
          }</span
        >`,
      );
    if (answer?.file.error === "box_old")
      return this.frame(
        html`<button type="button" class="btn btn-quiet" @click=${this.tap}>
          ${this.name}
        </button>`,
      );
    if (!answer) return this.frame(nothing);
    const choice = choosePicture(
      answer,
      this.since,
      this.link.seen,
      this.broken,
    );
    if (choice.show !== "none")
      return this.frame(
        html`<button
            type="button"
            class="picture-open"
            aria-label=${`Open image: ${words}`}
            @click=${this.tap}
          >
            <img
              src=${choice.url}
              alt=${words}
              @load=${(event: Event) => {
                void this.measured(event.target as HTMLImageElement);
                this.done?.();
              }}
              @error=${() => this.failed(choice.url)}
            /></button
          >${
            choice.show === "changed"
              ? html`<span class="picture-note"
                  >Changed<span>
                    since this ${this.step ? "step" : "message"}</span
                  ></span
                >`
              : nothing
          }`,
        choice.show === "seen" ? this.link.seen : undefined,
      );
    const { file, download } = answer;
    if (file.error === "gone")
      return this.frame(
        html`<span class="picture-said"
          ><bdi>${this.name}</bdi> · not there anymore</span
        >`,
      );
    // Too large to show, or no picture after all: the file view says which.
    if (!file.error && !(download && this.broken.has(download)))
      return this.frame(
        html`<button type="button" class="btn btn-quiet" @click=${this.tap}>
          ${this.name} · ${fileSize(file.size)}
        </button>`,
      );
    return this.frame(
      html`<span class="picture-said"
        ><bdi>${this.name}</bdi> · couldn't be loaded ·
        <button type="button" class="text-button" @click=${this.again}>
          Retry
        </button></span
      >`,
    );
  }
}

/** A picture that a tool gave back, in its opened step. */
@customElement("hub-step-picture")
export class HubStepPicture extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor picture!: ImageStub;
  /** When the tool gave it. */
  @property({ attribute: false }) accessor at: number | undefined;
  @state() private accessor near = false;
  @state() private accessor failedUrl: string | undefined;
  private observer: IntersectionObserver | undefined;
  /** The address it has its turn to load. */
  @state() private accessor allowed: string | undefined;
  private done: (() => void) | undefined;
  private waiting = false;
  private away = false;

  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    if (!this.near)
      queueMicrotask(() => {
        if (this.isConnected && !this.near)
          this.observer = whenNear(this, () => (this.near = true));
      });
  }
  disconnectedCallback() {
    this.observer?.disconnect();
    this.done?.();
    super.disconnectedCallback();
  }
  protected willUpdate() {
    if (!this.model.online) this.away = true;
    else if (this.away) {
      this.away = false;
      this.failedUrl = undefined;
    }
  }
  protected updated() {
    const url = this.picture.url;
    if (!url || !this.near || this.waiting || this.allowed === url) return;
    if (!this.model.online) return;
    this.waiting = true;
    void turn().then((done) => {
      this.waiting = false;
      if (!this.isConnected) return done();
      this.done?.();
      this.done = done;
      this.allowed = this.picture.url;
    });
  }
  private failed(url: string) {
    this.done?.();
    if (!this.model.online) {
      this.allowed = undefined;
      return;
    }
    this.failedUrl = url;
    this.model.renewPictures();
  }
  private open(event: Event, url: string) {
    const { media, bytes, width, height } = this.picture;
    this.dispatchEvent(
      new CustomEvent<MediaSelection>("chat-media", {
        bubbles: true,
        detail: {
          images: [
            {
              name: pictureFileName("picture", media),
              bytes,
              url,
              width,
              height,
            },
          ],
          from: "the agent",
          at: this.at,
          index: 0,
          trigger: event.currentTarget as HTMLElement,
        },
      }),
    );
  }
  protected render() {
    // Read here, so that it's drawn again when the hub is back.
    void this.model.online;
    const { url, width, height, bytes } = this.picture;
    if (!url) return nothing;
    if (this.failedUrl === url)
      return html`<span class="image-stub"
        >Picture · ${fileSize(bytes)} · not available</span
      >`;
    return frame(
      width,
      height,
      html`<button
        type="button"
        class="picture-open"
        aria-label="Open image"
        @click=${(event: Event) => this.open(event, url)}
      >
        ${
          this.allowed === url
            ? html`<img
                src=${url}
                alt="Picture"
                @load=${() => this.done?.()}
                @error=${() => this.failed(url)}
              />`
            : nothing
        }
      </button>`,
    );
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-picture": HubPicture;
    "hub-step-picture": HubStepPicture;
  }
}
