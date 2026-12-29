---
name: verify
description: Check a change to noclip end to end before calling it done - the hub and web app built from this checkout, a real Claude Code, a real browser and a conversation as long as the owner's. Use after any change to the hub, the web app or the harness adapters, besides the Bazel tests.
---

# Verify a change end to end

The Bazel tests use small made-up data and stand-ins for most parts. This runs the whole of it at
realistic size. It doesn't replace them.

`bazel test //web/verify:verify_test`, part of `bazel test //...`, runs the built-in steps of
`steps.mjs` and the steps in `web/verify/steps` on this computer, shut off from its user services
and network. To try some alone, after pairing, by name or as a file of your own:

```sh
bazel test --nocache_test_results //web/verify:verify_test --test_arg=--step=quote --test_arg=--step=/path/to/own.mjs
```

Without `--nocache_test_results`, Bazel says "(cached) PASSED" after you've edited a file of your
own, which it doesn't know of.

Screenshots and the hub's log are in `bazel-testlogs/web/verify/verify_test/`, under
`test.outputs` of each shard (of the first one with `--step`). A file of your own has to be
outside `/tmp`, which the test doesn't see.

The command below runs the built-in steps on the test account, with real user units; it also
takes `--step`.

```sh
node .claude/skills/verify/verify.mjs
```

About a minute once Bazel has built; a step has two minutes, and the account ends a run after
20 minutes whatever happens. It ends `PASSED` or `FAILED: n`, with a line for each
step and a screenshot after each in the folder it names (`account.log` there is the hub's log).
Read the screenshots of what you changed: a step that passes says nothing about how it looks.

## What it does

- Builds `//cmd/noclip`, `//web/lit:dist` and the pinned Claude Code and Chromium.
- Runs the hub and the host agents on the test account, in a new folder and units made for the run,
  against a stand-in for Claude's API and Codex's (`standin.mjs`). No login and no real key. The Bazel test
  has Antigravity too.
  Settings and a proxy point both at the stand-in; the network itself isn't cut off.
- Makes a 190 MiB conversation as a terminal would have left it (`conversation.mjs`; `--mib N` for
  another size), and a 3 MiB one.
- In the browser, at a desk's size: pairs, goes on with the long conversation ("Continue here"),
  sends, loads earlier messages, reloads, goes back to the first message of the short one while the
  agent writes, starts a new agent, has a Codex agent and a Claude Code agent start each other (with
  the `codex` that's installed here; without one the run says `skip`), has one run subagents and a command in the
  background and opens the subagents' conversations (running, ended and interrupted), uses the app's
  own Reload (also without the hub, and into a newer build), and looks at the long conversation at a
  phone's width.

## Check your own change

The built-in steps don't know what you changed. Write a step that does it and checks the result,
and pass it (it runs after the others, in the same browser):

```js
// /some/temporary/folder/rename.mjs
export default async ({ page, url, sessions, out }) => {
  await page.goto(url);
  await page.getByRole("button", { name: "More" }).first().click();
  // … do it, and throw if it went wrong.
};
```

```sh
node .claude/skills/verify/verify.mjs --step /some/temporary/folder/rename.mjs
```

A step gets `page` (Playwright's, at a desk's size), `url` (the hub), `sessions.big` and
`sessions.small` (the made-up conversations), `questions.big` and `questions.small` (the number of
each one's last question), `out` (the folder for your own screenshots), and:

- `asked`: the model and the effort of each request that the agents made of the stand-in, in order.
  `codex`: the same of Codex, with what was `said`, and `cut` on one that broke off.
- `stage`, what the hub runs from (`noclip` and `web`), and `account`, to replace the hub as an
  update does.
- `reach(false)` takes the hub out of the browser's reach, `reach(true)` brings it back.
- `continueHere(page, url, sessions.small)` goes on with a made-up conversation, or, once a step
  has, goes back to its agent. Its History page is `${url}/c/local/claude/<session>`; its agent's
  address begins `${url}/a/` (`page.url()` once there).
- `send(page, "words")` sends a message and waits for the answer, `Done: words`.
- `until("what went wrong", async () => …)` waits for something to be so.

A step has two minutes, or as many as it exports: `export const minutes = 5`. One that needs real
boxes exports `boxes = true`: the hub then listens on a socket, and boxes are units of the run, with
no agent started in them (none could reach the stand-in).

`--step .claude/skills/verify/box-delete.mjs` creates boxes with real systemd and deletes them from
the app, once with the hub killed in the middle. Run it after changing how a box is deleted.

`--step .claude/skills/verify/bind-mounts.mjs` bind-mounts folders into a real box with a real
Claude Code, at a phone's and a desk's size, and checks from inside what the box can read and write
before and after a restart, against what the app says. Run it after changing bind mounts.

A message with `@do [["Bash",{"command":"…"}]]` makes the agent run that tool (Codex's is
`["exec_command",{"cmd":"…"}]`); `@slow 20` keeps it working for 20 s; a line `@wait 8` holds its
answer back 8 s and leaves the words. A step that's worth keeping goes into `steps.mjs`.

## The test account

It needs `ssh wh-test-linger@localhost` to work without a password (another account:
`NOCLIP_VERIFY_ACCOUNT`), with Linger on and `node` there, and `node` and `bazel` here.

A run leaves the account as it found it: what it makes is removed when it ends, also when it's
killed, and the next run removes what a lost connection or a reboot left. It refuses to start while
noclip runs there, or another run does. It never touches your own hub, settings or conversations.
Don't add a way to point it at them, and don't put anybody's real conversation into it.

The hub listens on the loopback address, which every account on the computer can reach, and pairing
needs a code only the run has.
