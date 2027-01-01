# Silt

A local-first project manager for the terminal. Use the `siltpm` command for the cross-project dashboard and `siltpm resume` to pick up a linked project with its recent memory, tasks, and history. Ordinary commands work offline against SQLite. Explicit agent delegation (`claude` default, `codex`, `agy`, `opencode`, `custom`) and team sync (`siltpmd`) opt into external providers or a self-hosted HTTPS server.

## Start in PowerShell

Build from source using the Go version in `go.mod`:

```powershell
go build -o siltpm.exe ./cmd/siltpm
go build -o siltpmd.exe ./cmd/siltpmd
```

`go install ./cmd/siltpm` places `siltpm` in GOBIN. Add that directory to PATH if needed.

In a project directory:

```powershell
siltpm init Portfolio
siltpm add "Fix mobile navigation" --priority high --tag web
siltpm add "Publish website" --after T1 --milestone
siltpm start T1
siltpm log "Use native buttons for keyboard access"
siltpm done T1
siltpm resume
siltpm
```

For a course or any project without a folder, use an explicit project name:

```powershell
siltpm project create "Learn Go"
siltpm -p "Learn Go" progress --mode numeric --current 4 --target 12 --unit chapters
siltpm -p "Learn Go" add "Read about interfaces" --tag reading
siltpm -p "Learn Go" status --json
```

## Core commands

| Goal | Example |
| --- | --- |
| Show all projects, including archived | `siltpm list` |
| Show the next actionable task | `siltpm next` |
| Find a task or filter work | `siltpm search navigation --tag web`, `siltpm status --state blocked` |
| Update a task | `siltpm edit T2 --title "Publish site" --due 2027-06-10` |
| Add or clear prerequisites | `siltpm depend T2 T1`, `siltpm edit T2 --after -` |
| Block, unblock, or reopen work | `siltpm block T2 "Waiting for DNS"`, `siltpm unblock T2`, `siltpm undo T1` |
| Add a subtask to an open parent | `siltpm add "Audit links" --parent T2 --weight 3` |
| Assign a person (`-` to clear) | `siltpm assign T2 alice` |
| Read or append activity log | `siltpm log`, `siltpm log "Switched auth strategy"` |
| Change project state or priority | `siltpm plan`, `siltpm pause`, `siltpm complete`, `siltpm archive`, `siltpm reopen`, `siltpm priority high` |
| Relink a moved folder | `siltpm -p Portfolio link` |
| Inspect commands and options | `siltpm --help`, `siltpm <cmd> --help` |

Run `siltpm` anywhere for today's due/overdue work, habits, active timers, priorities, pending reviews, blockers, 14-day inactivity, and completion totals since Monday (local time). Weights are relative to siblings (default 1); completing leaves updates ancestors automatically. Cycles are rejected.

```powershell
siltpm progress --mode tasks
siltpm progress --mode milestones
siltpm progress --mode manual --manual 60
siltpm progress --mode tasks --set 75
siltpm progress reset
```

Overrides display alongside calculated progress until reset and never release blocked tasks. Project completion is explicit and separate from reaching 100%.

## Smart views, urgency, and time-travel

Inspired by Jujutsu (`jj`), Taskwarrior, Beads (`bd`), and terminal Kanban tools:

| Command | Purpose |
| --- | --- |
| `siltpm ready [--tag TAG]` | Unblocked, unclaimed actionable tasks ranked by calculated urgency (overdue, due soon, active, priority, milestone, downstream unblock count) |
| `siltpm board [--tag TAG]` | Tasks grouped into Kanban columns (`READY`, `ACTIVE`, `REVIEW`, `BLOCKED`, `DONE`) |
| `siltpm graph` | Dependency and parent-child tree showing upstream (`<-`) and downstream (`->`) links |
| `siltpm chart [--days 14]` | Daily completion bar chart and remaining leaf task count |
| `siltpm ops [--limit 25]` | Immutable project operation log (`r1`, `r2`, ...) |
| `siltpm diff REV_FROM [REV_TO]` | Task diff between any two project revisions |
| `siltpm rollback [REV]` | Safe transactional rollback to an earlier revision (defaults to previous; itself undoable) |
| `siltpm jsonl export [--out FILE]` | Deterministic UID-sorted JSONL (default `.siltpm/tasks.jsonl`) for clean Git diffs; excludes private notes/journals |
| `siltpm jsonl import [FILE] [--yes]` | Preview and idempotently import a JSONL project file |
| `siltpm template save|list|apply|remove` | Reusable task-graph templates with automatic dependency remapping (`--dry-run` supported) |
| `siltpm doctor` | Check SQLite integrity, pending outbox, adapters (`claude`, `codex`, `agy`, `opencode`, `custom`), `git`, and Docker sandbox readiness |

## Agent-native snapshot VCS (`siltpm snap`)

A built-in content-addressed snapshot VCS stored inside `.siltpm/vcs/` — designed for AI agents without staging friction, destructive commands, or polluting your Git log. Works with or without a Git repository. Blobs are gzip-compressed SHA-256 objects (up to 50 MiB, preserving executable bits); nested `.gitignore` and `.siltpmignore` rules are respected, mutating ops use atomic temp-renames + an exclusive lock file, and `delegate` / `approve` auto-capture recovery snapshots.

| Command | Purpose |
| --- | --- |
| `siltpm snap save [MSG] [--task T1] [--agent NAME]` | Snapshot working tree into gzip-compressed SHA-256 blobs (auto-records a task checkpoint if `--task` is given) |
| `siltpm snap status` | Compare working tree against current lane tip |
| `siltpm snap log [--branch B] [--task T1]` | List snapshots filtered by lane or task |
| `siltpm snap diff [FROM] [TO]` | Real LCS unified diff between snapshots or tip vs working tree |
| `siltpm snap patch [FROM] [TO] [--out FILE]` | Export a Git-compatible unified diff patch |
| `siltpm snap branch [NAME]` | List lanes or create/switch to a new lane (e.g., `agent/T1`) |
| `siltpm snap switch NAME [--no-restore]` | Auto-save current dirty state, then switch lanes cleanly |
| `siltpm snap merge LANE [--agent NAME]` | 3-way DAG merge with LCA base; inserts conflict markers on overlaps (exit `4`) |
| `siltpm snap amend [MSG]` | Update current lane tip snapshot in place |
| `siltpm snap squash N [MSG]` | Collapse last `N` linear snapshots into one milestone snapshot |
| `siltpm snap restore SNAP_ID [--file PATH] --yes` | Save a safety snapshot first, then restore all or selected file(s) |
| `siltpm snap remote add|list|remove` | Manage filesystem/shared-drive snapshot remotes |
| `siltpm snap push|pull [REMOTE] [LANE] [--force]` | Fast-forward-checked incremental snapshot + blob sync |
| `siltpm snap to-git MSG [--no-add]` | Create one clean Git commit tagged with `Silt-Snapshot:` |
| `siltpm snap fsck` | Verify SHA-256 integrity of every snapshot and blob |
| `siltpm snap gc [--dry-run]` | Garbage-collect unreferenced orphan blobs |
| `siltpm snap oplog` | Inspect every VCS operation |

## Memory, handoffs, and snapshots

Record structured entries linked to the project or a specific task (`--task T1`, `--next "Follow-up"`, `--private`, `--limit 20`):

- Kinds: `goal`, `note`, `decide`, `resource`, `checkpoint`, `handoff`, `journal` (always private/local), `release`, `comment`
- Search memory: `siltpm recall "auth" --kind decide`
- Compact agent brief (token-budgeted, preserves required facts): `siltpm context T1 --budget 1500 --json`
- Portable snapshot export/import (excludes private entries, journals, local paths, commands, repos, sessions, routines, and active runs):

```powershell
siltpm export --out project.json
siltpm import project.json
siltpm import project.json --yes
```

## Agents, claims, parallel runs, and MCP

Direct adapters currently supported: `claude` (default), `codex`, `agy` (Antigravity CLI; `gemini` aliases `agy`), `opencode`, and `custom` — all 5 live-tested.

```powershell
siltpm delegate T1 --file greeting.txt --with-context --timeout 3m
siltpm run T1 T2 --agent claude --jobs 2 --timeout 3m
siltpm delegate T1 --agent codex --file greeting.txt
siltpm agents
siltpm review T1
siltpm verify T1
siltpm approve T1
siltpm reject T1
siltpm cancel T1
```

- Only send task titles, context, and UTF-8 files (up to 64 KiB, no hidden paths or symlinks) that you are authorized to share. Never select secrets.
- `--check` matches a trimmed exact string or `regex:PATTERN`. Without a check, verification records that manual review is required. For manual tasks, use `siltpm verify T1 --answer "TEXT"`.
- Proposals leave the original file untouched until `siltpm approve T1`, which verifies the source digest and replaces the file atomically inside the database revision lock.
- Adapter isolation:
  - `claude` (default): `--print --restricted --tools "" --disable-slash-commands --strict-mcp-config --no-session-persistence --output-format json` in a temp directory (works with OAuth login and `ANTHROPIC_API_KEY`).
  - `codex`: ephemeral process in a temp directory with read-only sandbox, shell/exec/web-search/subagents disabled, and user config ignored.
  - `agy` (alias `gemini`): `--no-server --sandbox --disable-slash-commands --output-format json --json-schema <temp> -p <prompt>` in a temp directory with filtered env.
  - `opencode`: `run --pure --format json --dir <temp>` with filtered env.
  - `custom`: set `SILTPM_CUSTOM_AGENT` to a trusted local executable (and optional JSON string array `SILTPM_CUSTOM_AGENT_ARGS`). Receives `{"task","input"}` JSON on stdin and must return `{"result":"..."}`. Remote snapshots and `.siltpm/` files can never configure this binary.
- Task claims (leases) prevent two workers from taking the same task:
  - `siltpm claim T1 --worker alice --ttl 15m` (returns a claim token)
  - Renew or mutate with `--claim-token TOKEN`
  - `siltpm unclaim T1 --claim-token TOKEN`
- Local stdio MCP server bound strictly to one project:
  - Read-only: `siltpm -p Portfolio mcp serve` (`siltpm_status`, `siltpm_next`, `siltpm_context`)
  - Write mode: `siltpm -p Portfolio mcp serve --allow-write` (adds `siltpm_claim`, `siltpm_checkpoint`, `siltpm_handoff`, `siltpm_submit`; submissions still require local review/approval)

## Daily tracking

```powershell
siltpm habit add "Read 20 pages" --every daily
siltpm habit check H1
siltpm repeat add "Weekly review" --every weekly
siltpm time start T1
siltpm focus T1 --for 25m
siltpm time status
siltpm focus stop
siltpm report --days 7
```

Supported schedules: `daily`, `weekdays`, `weekly`. Timers persist across restarts; recurring tasks materialize only for today without creating a backlog. Human time logs stay separate from agent runs.

## Git links and local commands

```powershell
siltpm repo
siltpm repo add api C:\path\to\api
siltpm repo attach T1 HEAD --repo api
siltpm repo remove api
siltpm command add test -- go test ./...
siltpm command run test
siltpm command run test --yes --timeout 5m
```

`siltpm repo` reads Git metadata without modifying working trees. `siltpm command` definitions are local-only (never exported or synced) and require `--yes` to execute after preview.

### Isolated Docker sandbox (fail-closed)

```powershell
siltpm sandbox status
siltpm sandbox run --image golang:1.24 -- go test ./...
```

`siltpm sandbox run` clones a clean local Git working tree into a disposable temp directory and executes inside Docker with `--network=none`, `--read-only`, `--cap-drop=ALL`, `--security-opt=no-new-privileges`, CPU/memory/PID limits, and no Docker socket, host home, or original checkout mount. It returns a reviewable patch and fails closed (exit `6`) whenever Docker is unreachable.

## Team sync and `siltpmd`

Optional self-hosted HTTPS collaboration server backed by PostgreSQL and OIDC bearer tokens (`cmd/siltpmd`):

Required `siltpmd` environment variables:
- `SILTPM_ISSUER` (HTTPS OIDC issuer)
- `SILTPM_AUDIENCE` (client ID)
- `SILTPM_DATABASE_URL` (PostgreSQL DSN)
- `SILTPM_ROLES` (path to JSON map of `{ "<project-uuid>": { "<subject>": "owner|maintainer|contributor|viewer" } }`)
- `SILTPM_CERT`, `SILTPM_KEY` (TLS cert/key; optional `SILTPM_LISTEN`, default `127.0.0.1:8443`)

Client environment variables:
- `SILTPM_SERVER` (HTTPS base URL)
- `SILTPM_TOKEN` (short-lived bearer token)

Commands:

```powershell
siltpm sync --publish --dry-run
siltpm sync --publish
siltpm join <PROJECT_UUID>
siltpm sync
siltpm resolve --revision 3 --take remote
```

- Private entries, journals, local paths, commands, repos, sessions, and routines never leave the device.
- Three-way field-level merge combines independent edits and rejects conflicting statuses/fields until resolved explicitly with `siltpm resolve`.
- Shared task leases coordinate claims across machines via `POST /v1/projects/{id}/claims/{task}` (returning `409` on conflict/stale lease and `412` when a sync is required). Local runs must finish or be released before syncing.
- Revision history cursor and live updates: `GET /v1/projects/{id}/changes?after={rev}` and `GET /v1/projects/{id}/events?after={rev}` (authenticated SSE stream supporting `Last-Event-ID`).
- Idempotent offline operations and server-side conflicts: `POST /v1/projects/{id}/operations` (deduplicated by `(project, actor, op_id)`), `GET /v1/projects/{id}/conflicts?status=open|resolved`, and `POST /v1/projects/{id}/conflicts/{cid}/resolve` (owner/maintainer only). Offline failed pushes queue into local SQLite (`siltpm outbox`) and replay idempotently on the next `siltpm sync`.

## State and recovery

Default database: `%LOCALAPPDATA%\Silt\siltpm.db` on Windows (or user config directory elsewhere). Set `SILTPM_HOME` to isolate databases. `.siltpm/project.json` stores only the schema version, ID, and name.

```powershell
siltpm backup C:\Backups\siltpm-before.db
siltpm restore C:\Backups\siltpm-before.db --yes
```

Restore validates backup integrity/schema and saves a safety copy (`before-restore-<uuid>.db`) before replacing local data.

## Automation and tests

`--json` returns `{ "schema": 1, "ok": true, "data": ... }` or `{ "schema": 1, "ok": false, "error": { "code": N, "message": "..." } }`. Use `--no-input` in scripts. Exit codes: `0` success, `2` invalid request/local error, `3` missing resource, `4` conflict/claim, `5` denied/approval required, `6` provider/server unavailable, `7` check or batch failure.

```powershell
go test ./...
go vet ./...
go test -race ./...
```

The race detector requires a 64-bit native compiler (`CC`). Shell completion is built in (`siltpm completion powershell|bash|zsh|fish`). Optional checks:

- `SILTPM_LIVE_TEST=1 go test -count=1 -run TestLiveCodex -v ./internal/siltpm`
- `SILTPM_TEST_POSTGRES="postgres://..." go test -count=1 -v ./internal/team`
- `SILTPM_BENCH_TEST=1 go test -count=1 -run TestDashboardWarmP95 -v ./internal/siltpm` (measured on Windows: 100 projects / 10,000 tasks — cold `21.7 ms`, warm p50 `20.4 ms`, warm p95 `27.2 ms`, target `< 300 ms`)
- `go test -run=^$ -fuzz='^Fuzz(DecodeSnapshot|ProjectValidate|Merge)$' -fuzztime=3s ./internal/siltpm`

## Known environment & release notes

- Docker Desktop engine was offline during testing, so `siltpm sandbox run` is verified via unit tests (hardened args + fail-closed behavior) rather than a live container run.
- Release archives and `SHA256SUMS.txt` are generated under `dist/` (ignored by `.gitignore`).
- Project name is **Silt**; CLI binaries are named `siltpm` (server: `siltpmd`) specifically to avoid colliding with the unrelated `Urcra/silt` CLI.
