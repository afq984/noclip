# Generated fixtures

Regenerate from the repository root: `bazel run //tools/fixturegen`.
`bazel test //tools/fixturegen:fixturegen_test` checks the committed JSON.
Do not edit the JSON by hand. There is no clock, randomness or local transcript input.

Conversation events are output from the real Go Claude/Codex parsers, with their
normal clipping and fixed synthetic stream generation. Claude combines checked-in
cases (basic, tools, async subagent, results, system commands, summary, images).
The cases' reused `c1` tool IDs are namespaced in source rows before parsing so
unrelated calls do not pair. The long fixture repeats the basic source rows before
parsing, yielding exactly 2,000 events with unique source positions. Codex uses
the existing synthetic code-mode case. `hostile.json` parses the checked-in synthetic
Claude markup case for text-insertion and unsafe-link acceptance checks. `fetch.json` retains parser output behind
clipped handles. The mock has its own opaque resume cursors.

Agent state, Ask dialogs and terminal styled runs are synthetic protocol examples,
not transcript events (those do not encode terminal screens or agent status).
Screen and dialog hashes use the first 16 bytes of SHA-256 over deterministic JSON.

Source cases under internal/transcript/testdata/collie are rebuilt from collie
(https://github.com/AltanS/collie), commit 9eeedd89b380ac19005da6aa0f72f09a1df2df9c,
MIT, Copyright (c) 2026 Altan Sarisin. See the accompanying COLLIE-LICENSE.
No fixture contains a real user's transcript.
