# Collie screen captures

Copied from https://github.com/AltanS/collie at 77666e4a56b6ca72b168f69984f990990ee3fe9b.
Copyright (c) 2026 Altan Sarisin, MIT. See LICENSE. The ANSI captures in
`claude/empty.txt` and `claude/submit.txt` anonymize the greeting, and
`claude/empty.txt` also anonymizes the session path.
Our `.analysis.json` goldens and synthetic profile tests are original.

- `claude/permission-bash.txt`: `web/src/fixtures/panes/claude-lab--permission-bash--w82.txt`
- `claude/permission-edit.txt`: `web/src/fixtures/panes/claude-lab--permission-edit--w82.txt`
- `claude/permission-write.txt`: `web/src/fixtures/panes/claude-lab--permission-write--w82.txt`
- `claude/permission-webfetch.txt`: `web/src/fixtures/panes/claude-lab--permission-webfetch-v2291--w82.txt`
- `claude/permission-wrapped.txt`: `web/src/fixtures/panes/claude-lab--permission-edit--w40.txt`
- `claude/plan.txt`: `web/src/fixtures/panes/claude-lab--plan-approval--w82.txt`
- `claude/trust.txt`: `web/src/fixtures/panes/claude-lab--trust-prompt--w82.txt`
- `claude/question.txt`: `web/src/fixtures/panes/claude--v2283-ask-two-line-question.txt`
- `claude/wizard.txt`: `web/src/fixtures/panes/claude--v2283-wizard-two-line-question.txt`
- `claude/multi.txt`: `web/src/fixtures/panes/claude--v2299-ask-field-multi-ticked-empty.txt`
- `claude/paste.txt`: `web/src/fixtures/panes/claude-lab--draft-paste-placeholder--w82.txt`
- `claude/paste-fragment.txt`: `web/src/fixtures/panes/claude-lab--draft-paste-plus-text--w82.txt`
- `codex/exec.txt`: `web/src/fixtures/panes/codex--approval-exec.txt`
- `codex/exec-two.txt`: `web/src/fixtures/panes/codex--v0156-approval-exec-2opt.txt`
- `codex/exec-wrapped.txt`: `web/src/fixtures/panes/codex--v0156-approval-exec-wrapped-50.txt`
- `codex/patch.txt`: `web/src/fixtures/panes/codex--v0156-approval-patch.txt`
- `codex/paste.txt`: `web/src/fixtures/panes/codex--v0156-paste-placeholder.txt`
- `codex/empty.txt`: `web/src/fixtures/panes/codex--v0165-ultra-empty--w120.txt`
- `codex/draft.txt`: `web/src/fixtures/panes/codex--v0166-art-typed--w120.txt`
- `claude/empty.txt`: `web/src/fixtures/panes/claude--fresh-idle.txt`
- `claude/draft.txt`: `bridge/surface/fixtures/claude--v2316-two-paragraphs-typed--w100.txt`
- `claude/submit.txt`: `web/src/fixtures/panes/claude--wizard-submit.txt`
- `codex/question.txt`: `web/src/fixtures/panes/codex--ask-fruit.txt`
- `codex/notes.txt`: `web/src/fixtures/panes/codex--ask-notes-focused.txt`
- `codex/wizard.txt`: `web/src/fixtures/panes/codex--ask-wizard-q2.txt`

`claude/answer/claude--v2299-ask-field-*.txt`: unmodified ANSI field-state captures
from Collie `web/src/fixtures/panes/` at 9eeedd89b380ac19005da6aa0f72f09a1df2df9c.
MIT, Copyright (c) 2026 Altan Sarisin (LICENSE). Mechanics follow upstream
Collie ADR 0113 and ASK_FIELD_NOTES.md:
single question, wrapped values, wizard focus/clear/revisit/review states.
