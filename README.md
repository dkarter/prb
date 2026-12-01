# prboard

A kanban board for your GitHub pull requests. Keep it open in a
terminal workspace to see what can move forward.

Built with Go, Bubble Tea, Bubbles, and Lip Gloss.

## Run

Install the release binary globally with Mise on macOS or Linux (arm64 or
x86-64). The private repository requires GitHub credentials with read access.
If your Git credential helper has access, let Mise use it and query GitHub
directly.

```sh
MISE_USE_VERSIONS_HOST=false MISE_GITHUB_USE_GIT_CREDENTIALS=true \
  mise use --global --fuzzy --tool-option minimum_release_age=0s github:dkarter/prb@latest
prb
```

Running prboard requires an authenticated [GitHub CLI](https://cli.github.com/).
To run from source, use Go 1.27+.

```sh
go run ./cmd/prb
```

Or install the binary from this checkout:

```sh
go install ./cmd/prb
prb
```

Try the UI without GitHub:

```sh
go run ./cmd/prb --demo
```

Choose an organization in the TUI on first launch. Press `O` to change it.
Your selection is remembered; `--org` remains an optional override.
Personal and archived repositories are excluded. The author defaults to the
user logged into `gh`; override it with `--author`. Targets GitHub.com.

## Board

| Column | Rule |
| --- | --- |
| Ready to merge | At least two active approvals, including a human; no conflicts; required CI passes or is not required; GitHub reports a clean merge state and no remaining review requirement |
| Human review | CodeRabbit approved, no human approval yet, no conflicts; includes drafts and PRs with failing CI |
| Changes requested | CodeRabbit or a human has an active changes-requested review |
| Blocked | Conflicts, unknown mergeability, required-CI problems, or enough approvals but GitHub still blocks merging |
| Awaiting review | Other non-draft PRs needing review |
| Draft · recent | Draft updated within the last 14 days |
| Draft · old | Draft with no updates for more than 14 days |

Human-review work takes precedence over draft status. Other drafts remain in
the draft columns. CodeRabbit feedback, approval counts, and required CI remain
visible on every card. Age uses GitHub's `updatedAt`,
which includes comments and bot activity, not just code changes.

Reviews use GitHub's latest **opinionated** review per reviewer. A later
comment-only review does not erase an approval or changes request.
Dismissed reviews do not count.

### Required CI only

Optional checks are excluded. GitHub's required-check flags are combined with
legacy branch protection and branch rules so expected checks that have not
reported can appear as **missing**, rather than silently passing.
Checks use the test merge commit when it has results, otherwise the PR head
commit. Required-app constraints are preserved, and queued reruns supersede
older completed checks.

Cards distinguish passing, failing, pending, missing, unknown, and no required
checks. Details list the required checks individually. Unknown or inaccessible
rules never turn green. Required workflow rules that cannot be fully
represented as named checks are marked unknown.

The board is a triage aid, not authorization to merge. GitHub remains the
authority for review requirements, merge queues, and repository rules.

## Keyboard

| Key | Action |
| --- | --- |
| `h/l`, left/right, Tab/Shift-Tab | Change column |
| `1`–`7` | Jump to column |
| `j/k`, down/up | Select card |
| `g/G`, Home/End | First/last card |
| Ctrl-D/U, Page Down/Up | Move one page |
| Enter | Open PR details |
| `o` | Open PR in browser |
| `O` | Choose organization; remember the selection |
| `a` | Write a multiline instruction for an OpenCode agent |
| Ctrl-S | Send the instruction from the editor |
| `/` | Filter title, repository, or number |
| Escape | Clear filter or close details |
| `r` | Refresh now |
| `?` | Help |
| `q`, Ctrl-C | Quit (`q` closes details first) |

Columns scroll horizontally as focus moves on narrow terminals. Each column
scrolls vertically. Refresh preserves the selected PR, even if it changes
columns. Fetches run in the background and never overlap.

## Send work to OpenCode

Run `prb` inside Herdr. Select a card and press `a`, write your instruction,
then press Ctrl-S. Enter inserts a newline. Escape keeps the draft in memory
without sending it.

The handoff uses the PR's existing open Herdr worktree. Otherwise it runs
`hwt checkout --reuse` with the canonical PR URL. Existing changes are
preserved; a new checkout runs your configured HWT setup and hooks.

A dedicated OpenCode tab is created without changing focus. Follow-up
instructions reuse that card's named agent only when it is idle. Busy and
unrelated agents are never interrupted. The repository and branch are checked
before sending. Failed handoffs keep your prompt. Fork PR dispatch currently
requires manual worktree verification and is not automated.
The checkout must share the PR head's commit history. Divergent checkouts
require manual verification; prboard does not reset or rebase them.

Repositories are found through Herdr and `~/dev/<repo>`, with identity verified
through `gh`. For other locations, add a mapping:

```toml
[repo_paths]
"pdq/houston" = "~/code/houston"
```

## Configuration

Copy `config.example.toml` to `~/.config/prboard/config.toml`, or to
`$XDG_CONFIG_HOME/prboard/config.toml` when `XDG_CONFIG_HOME` is set:

```toml
# org = "pdq" # Optional override; otherwise use the remembered TUI choice.
# author = "dkarter"
interval = "60s"
stale_days = 14
workers = 4
```

Flags override the file. Use `--config PATH` to select another file.
Refresh intervals must be between 15 seconds and 24 hours.

```sh
prb --org pdq --interval 2m --stale-days 21
prb --org pdq --json
```

`--json` fetches once and emits the same classified snapshot used by the TUI.
Per-PR API failures appear as unknown states in that snapshot. Discovery
failures exit nonzero instead of returning an incomplete list. Searches are
paginated; more than GitHub's 1,000-result search limit is an explicit error.
The snapshot's `problems` count identifies PRs with unavailable review or
required-CI data.

## Monitoring

Saved cards appear immediately with a **CACHED** label. Discovery then publishes
the current PR list, followed by per-card updates as requests finish. The header
shows elapsed time and progress; `↻` marks cards awaiting refresh. Cached data is
last-known state, not a live merge-readiness guarantee.

Polling defaults to 60 seconds with four concurrent per-PR workers. Branch rules
are shared per target branch. Requests are bounded to 15 seconds, and each
refresh to 90 seconds. It backs off after failed refreshes, retains available
cards, and shows a stale-data warning.
Partial refreshes also show a warning and back off. The next poll is scheduled
after a refresh completes; a manual refresh resets that schedule.

Preferences live in `$XDG_STATE_HOME/prboard/settings.json` (default
`~/.local/state/prboard`). Snapshots live in `$XDG_CACHE_HOME/prboard` (default
`~/.cache/prboard`), separately for each organization and PR author. Files are
private and replaced atomically. Corrupt caches are ignored with a warning.
Archived cards are removed by discovery and are never retained when known to
be archived.

No daemon or database is needed. Monitoring is read-only. Agent handoff is the
explicit action that can create a checkout and start work. Authentication stays
in `gh`; prboard does not read or store tokens.

## Development

Mise pins Go, gh, hk, Betterleaks, jactionlint, and ShellCheck.

```sh
mise trust
mise install
hk install --mise
mise run check
```

`mise run check` checks Go formatting, runs vet and race tests, lints GitHub
Actions workflows, and scans project files with Betterleaks.
hk checks staged formatting and secrets before commit,
then runs the full check task before push. Secret scans redact matches and do
not validate them against live APIs.

Use `mise run fmt` to format and `mise run build` to compile all packages.
