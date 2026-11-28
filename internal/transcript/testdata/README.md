# Transcript fixtures

`collie/codex/rewind/` holds files copied unchanged from collie
`bridge/journal/fixtures/codex-rewind/2026/10/19/`.
Cases under `collie/claude/`, `collie/codex/parse-*`, and `collie/codex/steer` are adapted from Collie:
rebuilt from collie `bridge/journal/*.test.ts`, commit
`9eeedd89b380ac19005da6aa0f72f09a1df2df9c`, https://github.com/AltanS/collie,
MIT License, Copyright (c) 2026 Altan Sarisin. Full licence: `COLLIE-LICENSE`.
All other fixtures are synthetic. None come from a real transcript.
`*.events.json` contains the flat wire JSON, one event per line; regenerate with
`bazel run //internal/transcript:transcript_test -- -test.run=^TestGoldensAndSuffixP2$ -update`.
