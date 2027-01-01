# Silt

*Sessions end. Context stays.*

**Silt** is a local-first terminal project manager built in Go with a built-in, agent-native snapshot VCS (`siltpm snap`), structured project memory, urgency-ranked task views, parallel AI agent delegation, an MCP stdio bridge, and an optional self-hosted HTTPS sync server (`siltpmd`).

- **Project name:** Silt
- **CLI binary:** `siltpm` (server: `siltpmd`) — named to avoid colliding with the unrelated `Urcra/silt` CLI.
- **Storage:** Offline-first SQLite (`%LOCALAPPDATA%\Silt\siltpm.db` on Windows; user config dir elsewhere; override with `SILTPM_HOME`).
- **Privacy:** Ordinary commands work completely offline. Private notes, journals, local paths, Git links, shortcuts, timers, and habits never leave your machine.

```mermaid
flowchart LR
    CLI["siltpm CLI"] --> Core["Project Core\n(Tasks · Graph · Urgency · Memory)"]
    MCP["MCP stdio bridge"] --> Core
    Core --> DB[("SQLite\nsiltpm.db + Op-Log")]
    Core --> VCS[("Snapshot VCS\n.siltpm/vcs/")]
    Core --> Agents["Adapters\nclaude · codex · agy · opencode · custom"]
    Core -. "optional HTTPS sync" .-> Server["siltpmd\nPostgreSQL + OIDC + SSE"]
```

## Quick start

### Install

```powershell
go install github.com/piyushgargog/silt/cmd/siltpm@latest
go install github.com/piyushgargog/silt/cmd/siltpmd@latest   # optional team sync server
```

Or build from source:

```powershell
git clone https://github.com/piyushgargog/silt.git
cd silt
go install ./cmd/siltpm
go build -o siltpmd.exe ./cmd/siltpmd
```

Or build binaries locally:

```powershell
go build -o siltpm.exe ./cmd/siltpm
go build -o siltpmd.exe ./cmd/siltpmd
```

Shell completion is built in for PowerShell, Bash, Zsh, and Fish:

```powershell
siltpm completion powershell | Out-String | Invoke-Expression
```

### Manage a project in 60 seconds

```powershell
siltpm init Portfolio
siltpm add "Fix mobile navigation" --priority high --tag web
siltpm add "Publish site" --after T1 --milestone
siltpm ready                  # urgency-ranked actionable tasks
siltpm board                  # terminal Kanban columns
siltpm graph                  # dependency tree
siltpm tui                    # interactive Bubbletea terminal UI
siltpm start T1
siltpm snap save "before nav fix" --task T1
siltpm done T1
siltpm resume                 # pick up where you left off
siltpm snap publish "msg"     # snapshot + commit + push to GitHub in one command
siltpm                        # cross-project dashboard
```

For a course or goal without a directory:

```powershell
siltpm project create "Learn Go"
siltpm -p "Learn Go" progress --mode numeric --current 4 --target 12 --unit chapters
siltpm -p "Learn Go" add "Read about interfaces" --tag reading
siltpm -p "Learn Go" status --json
```

### Delegate work to an AI agent (default: Claude Code OAuth)

```powershell
siltpm add "Uppercase greeting.txt" --check "HELLO SILT"
siltpm delegate T1 --file greeting.txt --with-context
siltpm review T1              # inspect full proposed output
siltpm verify T1              # runs required check
siltpm approve T1             # atomically applies file + records VCS snapshots
```

Supported direct adapters: `claude` (default, OAuth-compatible `--restricted` mode), `codex`, `agy` (Antigravity CLI; `gemini` aliases `agy`), `opencode`, and `custom`. Original files are never modified until `siltpm approve` passes verification.

### Check environment health

```powershell
siltpm doctor
```

Verifies SQLite integrity, pending sync outbox items, installed adapters (`claude`, `codex`, `agy`, `opencode`, `custom`), `git`, and Docker sandbox readiness.

## Documentation

| Guide | What it covers |
| --- | --- |
| [Commands Reference](docs/commands.md) | Every CLI command, flag, progress mode, JSON envelope, and exit code |
| [Agent-Native Snapshot VCS](docs/vcs.md) | `siltpm snap` architecture, lanes, 3-way merge, `amend`/`squash`, remotes, `to-git`, `fsck`, `gc`, and co-located Git workflow |
| [Agents, MCP & Sandbox](docs/agents-and-mcp.md) | Adapter isolation, claims/leases, parallel `siltpm run`, MCP stdio tools, and fail-closed Docker sandbox |
| [Team Sync (`siltpmd`)](docs/team-sync.md) | Self-hosted PostgreSQL + OIDC HTTPS server, RBAC, REST + SSE API, idempotent outbox, conflicts, and shared leases |

## Verification & tests

```powershell
go vet ./...
go test -count=1 ./...
go test -race ./...                                     # requires 64-bit C compiler (CC)
SILTPM_BENCH_TEST=1 go test -run TestDashboardWarmP95 -v ./internal/siltpm
go test -run=^$ -fuzz='^Fuzz(DecodeSnapshot|ProjectValidate|Merge)$' -fuzztime=3s ./internal/siltpm
```

Measured dashboard performance (Windows, 100 projects / 10,000 tasks over 100 runs): cold `21.7 ms`, warm p50 `20.4 ms`, warm p95 `27.2 ms`.

Optional integration tests:

- `SILTPM_LIVE_TEST=1 go test -count=1 -run TestLiveCodex -v ./internal/siltpm`
- `SILTPM_TEST_POSTGRES="postgres://..." go test -count=1 -v ./internal/team`

## Notes & boundaries

- **Docker sandbox:** `siltpm sandbox run` fails closed (exit `6`) whenever the Docker daemon is unreachable; unit tests cover hardened flags and fail-closed behavior.
- **Data backups:** Local databases and backups contain plaintext project content including agent output. Protect them accordingly.
- **Environment variables:** All Silt variables use the `SILTPM_` prefix (`SILTPM_HOME`, `SILTPM_SERVER`, `SILTPM_TOKEN`, `SILTPM_CUSTOM_AGENT`, etc.).
