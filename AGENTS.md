# prboard

Go TUI for triaging GitHub PRs within one organization. Monitoring is read-only.

- `cmd/prboard`: CLI entry point.
- `internal/board`: Pure classification and required-CI summaries.
- `internal/github`: Read-only `gh api` subprocesses, pagination, and check rules.
- `internal/tui`: Bubble Tea v2 board and details.
- `internal/config`: TOML configuration and flag validation.
- `internal/demo`: Synthetic data; do not put private PR data in fixtures.
- `internal/app`: Cached startup and progressive background refresh.
- `internal/storage`: Private, atomic cache and remembered organization.
- `internal/dispatch`: Explicit user-prompt handoff to OpenCode through Herdr/HWT.

Use `mise install` for pinned Go, gh, hk, and Betterleaks tools.
Run `mise run check` after changes; use `mise run fmt` to format.
hk checks staged Go formatting and secrets before commit, and full checks before push.
Use `go get` / `go mod tidy` for dependencies; do not edit go.sum by hand.

Never add write actions or read credentials without explicit user approval.
Agent dispatch is approved only when the user submits the prompt editor.
Do not interrupt unrelated/busy agents, reset worktrees, or focus new tabs.
Keep organization scoping mandatory. API failures must never look like passing
checks or a complete successful refresh. Treat remote text as untrusted, strip
terminal control sequences, and never interpolate it into shell commands.
