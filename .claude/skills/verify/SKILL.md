---
name: verify
description: Verify a hub, browser or harness change end to end with Bazel, a real browser and isolated agents.
---

# Verify a change end to end

Run `bazel test //web/verify:verify_test --test_output=errors` from the checkout.
See [the build guide](../../../docs/build.md) for Linux packages and kernel requirements.
Bazel supplies the browser, Claude Code, Codex and Antigravity. The test uses made-up
conversations, local substitutes for the model APIs and a stand-in for systemctl.
It needs no login. It exercises the built app and hub, including a 190 MiB conversation.
Real systemd units, logout, setup, upgrades and live APIs are outside its scope.

## Check one interaction

Pick a name from `web/verify/steps` without its extension, or a built-in step
from `steps.mjs`. Repeat the argument to run several in order after pairing.

```sh
bazel test //web/verify:verify_test --test_arg=--step=quote --test_output=errors
```

For a new interaction, write a self-contained module like this one in a folder
outside `/tmp`, which the test cannot see.

```js
export default async function check({ page }) {
  await page.getByRole("button", { name: /New agent/ }).first().click();
  await page.getByTestId("new-agent").waitFor();
}
```

Pass its absolute path and disable cached results so Bazel sees each edit.

```sh
bazel test //web/verify:verify_test --nocache_test_results \
  --test_arg=--step=/absolute/path/check.mjs --test_output=errors
```

Use Playwright locators and check the visible result of each action. See
`web/verify/inside.mjs` for the step context, including a second paired device
(`device`), simulated outages (`reach`) and the output folder (`out`).
The top of `standin.mjs` explains how to trigger tool calls and delays with
`@do`, `@slow` and `@wait`, and what `asked` and `codex` record. See `steps.mjs`
for `send`, `until` and `continueHere`.
To keep a step, put it in `web/verify/steps` and add its name to a shard in
`parts` in `inside.mjs`. Run the full target again. Inspect screenshots and logs
in the shard outputs under `bazel-testlogs/web/verify/verify_test/`.
