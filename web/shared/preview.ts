/**
 * The boxes preview: the app on the mock hub's simulated boxes, with no hub.
 * A URL asking for it (?scenario=boxes) is only a request. It runs only with
 * ?mock=1 and the preview server's opt-in, a meta tag that
 * `serve(dir, port, { preview: true })` adds and the hub never serves. Both
 * are decided before any app storage opens.
 */
const query =
  typeof location === "undefined"
    ? undefined
    : new URLSearchParams(location.search);
const requested = query?.get("scenario") === "boxes";
export const boxPreview =
  requested &&
  query?.get("mock") === "1" &&
  typeof document !== "undefined" &&
  document
    .querySelector('meta[name="noclip-preview"]')
    ?.getAttribute("content") === "boxes";
/** Asked for but not allowed here: the app must not start at all. */
export const boxPreviewRefused = requested && !boxPreview;
