# AGENTS.md

## Purpose

`crawlkit` is the shared Go library for the crawl app family. It owns reusable
local archive mechanics: config paths, SQLite helpers, snapshot packing,
git-backed mirrors, sync state, CLI output helpers, terminal archive browsing,
progress logs, and safe local cache reads.

It is not a provider crawler. Keep Slack, Discord, Notion, GitHub, and other
provider-specific behavior in the downstream apps unless the abstraction is
clearly reusable across at least two apps.

Use `docs/boundary.md` as the working ownership map when deciding whether a
feature belongs in `crawlkit` or a downstream crawl app.

## Development Rules

- Keep public package nouns stable and small: `config`, `store`, `snapshot`,
  `mirror`, `state`, `output`, `progress`, `tui`, `cache`, and `control`.
- Prefer additive APIs. If an API must change, preserve downstream
  compatibility or update all crawl app branches in the same work cycle.
- Do not add app-specific database schema, auth, API, or cache parsing logic to
  this library.
- Do not touch live app stores during tests. Use temp dirs and temp SQLite
  files only.
- Use `GOWORK=off` for release and downstream-compatibility checks so local
  workspaces do not hide missing tagged APIs.

## Validation

Run before handoff:

```bash
GOWORK=off go mod tidy
git diff --exit-code -- go.mod go.sum
GOWORK=off go vet ./...
GOWORK=off go test -count=1 ./...
```

For release readiness, also verify the public module tag:

```bash
GOPROXY=https://proxy.golang.org GONOSUMDB= go list -m github.com/openclaw/crawlkit@vX.Y.Z
GOPROXY=https://proxy.golang.org go list -m github.com/openclaw/crawlkit@vX.Y.Z
```

## Downstream Compatibility

When changing exported APIs or TUI behavior, smoke the app branches with temp
home/config/cache directories:

```bash
GOWORK=off go test ./...
<app> --help
<app> --version
<app> metadata --json
<app> status --json
<app> tui --json
```

Use read-only or temp data. Never mutate `~/.gitcrawl`, `~/.slacrawl`,
`~/.discrawl`, `~/.notcrawl`, or equivalent live archives.

## TUI Standard

The shared `tui` package should track the best `gitcrawl` terminal browser
patterns: pane-aware focus, sortable table headers, mouse selection,
right-click action menus, responsive three-pane/split/stacked layouts, compact
chat/document detail rendering, clean footer status, and reliable terminal
shutdown on signals.

If a downstream app needs TUI polish that is generic, backport it here first and
then consume it from the app.

## Release Model

Release only through `.github/workflows/release-unified.yml`. The shared
`openclaw/release-workflows` pipeline verifies fleet-signed tags and owns Developer ID signing,
notarization, independent artifact verification, and GitHub Release
publication. After a successful dry run, create and verify an annotated release
tag with the fleet signing key before dispatching publication. Never publish locally built
artifacts or handle binary-signing credentials outside the workflow. There is no npm,
PyPI, or Homebrew publish step for `crawlkit`.

Use patch tags for narrow fixes and minor tags for broader shared crawler or TUI
infrastructure. After tagging, prime/verify the Go proxy and then update
downstream apps to the published tag.

## Independent review

Before delivery, use an ordinary native subagent in the active agent environment
for independent P0–P3 review of the complete pinned candidate. Native Codex and
OpenClaw subagents are both supported. Use isolated reviewer context. Include staged,
unstaged and task-owned untracked changes, required unchanged context, and
explicit scope and limitations. The reviewer is read-only: no edits, provider
work, releases or deployment. Freeze producer changes during review; if the
candidate changes, resolve findings and re-review the changed boundaries against
the new pin before delivery.

Use native subagent review directly, not a scripted review CLI, `codex exec`,
`agent exec`, wrapper or replacement helper. Keep the existing tests, CI,
secret-scanning and release-verification guards. Historical validation receipts
record the tools used at the time; they do not prescribe the current workflow.
See [Contributing](CONTRIBUTING.md#independent-review) for the handoff checklist.

## Source comments

Write first-party source without explanatory comments. Use clear names and control
flow. Cover important invariants with tests.

When removing source comments, preserve legal notices, shebangs, required type
tags, compiler and tooling directives, and comments with a verified external
consumer. Preserve runtime strings, docstrings and fixtures. Leave generated and
vendored code intact. Remove trailing whitespace and redundant blank lines left by
the removed comments.

The store tests check that a lock wait honors its deadline and that opening with a
finished context creates no database. [Store cancellation tests](store/cancellation_test.go)

## Shared Maintainer Skills

Before Crabbox work, read [shared skill installation](.agents/skills/AGENTS.md).
