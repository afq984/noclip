# Frontend contract

The Lit app uses `web/package.json` and its pinned lockfile. Source entry: `lit/main.ts`; HTML:
`lit/index.html` with `<!-- APP -->` for the esbuild output tags. Import CSS from
TypeScript. `lit/tsconfig.json` extends `../tsconfig.json`. The shared TS7 typecheck covers
the app, shared types, and tests. `bazel test //web:typecheck_test` enforces `strict:true`
and also runs strict lit-analyzer and the formatting check.
App unit tests are erasable TypeScript `.test.ts` or `.test.mjs` files. Run
`bazel test //web:unit_test //web/lit:unit_test` to cover shared, client and Lit code.
Static PWA assets in `<app>/public/` are copied to dist after bundling.

## Transport and deterministic controls

With `?mock=1`, call `createMockTransport()` from `shared/mockhub.ts`; otherwise
supply a real `Transport` with exactly the same message subscription/send path.
Subscribe before `connect()`. Use `Session` with `mockAuth` for the mock and `realAuth` over `RealTransport` otherwise;
Session owns hello/auth and welcome/resume. Open conversations with `conv.open`. The mock skips
signature verification; the app uses its usual connection and send stores.
See `web/shared/mockhub.ts` for the controls on `window.__mockHub`. Tests drive the mock through these controls and assert on the rendered app.

## Boxes

Messages and states: [api.md §2.9](api.md#29-boxes). Show a box's status and its sentence from `boxStatus` in
`shared/box-status.ts`. Apply `boxUpsert` from each delta by box ID, a new box last. Offer box actions only when
`welcome.boxes` is present, and harnesses only from its list.

An agent’s `m` is `box:<box ID>`. The client stores the following on this device.


- box prompts until started, cancelled or dismissed, each saved whole before it is posted, the box message cursor,
  saved creation and start keys, and cached box agents and pages;
- each scoped to the hub's ID and the paired device. After pairing again, never resend a creation or start saved for
  another device: it would make a second box or agent.
- Without `welcome.boxes`, keep them and send nothing.

`?mock=1&scenario=box-<name>` adds one box in the state `<name>` of `boxScenarios` (`shared/mock-box-hub.ts`); an
`agent-` name adds an agent in that state too. `box-old-hub` is a hub without boxes, `box-off` one with them off. `failNextBox(failure)` on
`window.__mockHub` makes the next box request end as an incomplete or pending creation, a failed or unconfirmed
start or stop, missing logins, or a refused resume. `restartHub()` restarts the mock hub and `recoverBoxes()` ends
the recovery that follows. The mock runs nothing: its transitions are immediate.

### What the mock doesn't model

The app can't be proven against these on the mock. Each names the hub part whose tests must cover it.

| Not modelled | Hub part that tests it |
|---|---|
| Requests for one box running in turn, and a Stop cancelling a start that waits or runs | box lifecycle |
| A check finding a running box's process gone, and starting it again | box lifecycle |
| New protected paths taken at the next start; moved hub folders failing `setup` | box lifecycle |
| A Resume without `key` and `run` is refused. The mock takes one with neither, as the preview app still sends it | box lifecycle |
| A queued send expiring, the rate limit, a revoked device's holds, the limit on encoded input | box sends |
| Which folders a box can use: `failNextBox("folder")` stages the refusal | start admission |
| Pages of boxes and agents, deltas held behind a snapshot's pages, a delta split in several | hub API publisher |
| Hard limits on records other than questions, and the outbound queue's size | hub API publisher |
| `since` moving with each change of status | box observations |
| The bound on send versions, a store already past it, and a hub reporting less than the app's cursor | store |


Use `data-testid` below exactly. IDs are repeatable where rows are repeated.
All must be discoverable with Playwright locators (open shadow roots are fine).
Agent/event text is rendered via text bindings, never HTML insertion.

| Test ID | Element / required attributes and behavior |
|---|---|
| app-ready | Visible after transport and route setup (including direct URLs) |
| agents-list | Root of list route `/` |
| needs-you | Rows needing attention, separate from the box groups |
| agent-row | Clickable, with `data-agent=m/term` |
| conversation | Root; `data-agent=m/term` |
| back-agents | Returns to `/?mock=1`, including from direct notification URLs |
| transcript | Scroll container, `role=log`, `data-event-count` counts loaded events, including virtualized ones |
| event | Displayed record; `data-event-id`, `data-kind`; append-only ID order |
| tool-toggle | Disclosure button inside its call event; `aria-expanded=true/false` |
| tool-body | In the same call event; visible only when expanded |
| diff, subagent, thinking | Rendered surfaces for those fields/types; may be collapsed |
| jump-latest | Visible when >48px from end; click jumps within 48px and follows |
| composer-input | Textarea, always rendered for a live agent; send clears only after local outbox accepts text |
| composer-send | Send or queue the message |
| pending-message | Retained text, `data-rid`, `data-state=held/sending/queued/done`; echo reconciles to one event |
| ask-card | Current question or plan |
| connection-state | Includes Offline while disconnected |
| ask-toggle | 44 px Ask head row, aria-expanded; toggles expanded/collapsed |
| stop | Interrupt the open turn |

See [answering questions](ux.md#6-answering-questions) for selection, press and focus rules.
Exercise these with a question already open when the agent is opened, and with a
question that arrives during typing or a pointer press.

## Running acceptance tests

`bazel test //web:acceptance_test` builds the Lit app and runs the whole suite with
the pinned Chromium. The static server uses an ephemeral loopback port and provides SPA fallback.
