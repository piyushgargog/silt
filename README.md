# Silt

*Sessions end. Context stays.*

**Silt** is a local-first terminal project manager built in Go with a built-in, agent-native snapshot VCS (`siltpm snap`), structured project memory, urgency-ranked task views, parallel AI agent delegation, an MCP stdio bridge, and an optional self-hosted HTTPS sync server (`siltpmd`).

- **Project name:** Silt
- **CLI binary:** `siltpm` (server: `siltpmd`) — named to avoid colliding with the unrelated `Urcra/silt` CLI.
- **Storage:** Offline-first SQLite (`%LOCALAPPDATA%\Silt\siltpm.db` on Windows; user config dir elsewhere; override with `SILTPM_HOME`).
- **Privacy:** Ordinary commands work completely offline. Private notes, journals, local paths, Git links, shortcuts, timers, and habits never leave your machine.
- **For AI agents:** Read [AGENTS.md](AGENTS.md) (contract, `--json` schema, exit codes, command map), [llms.txt](llms.txt) (index), or attach [skills/siltpm/SKILL.md](skills/siltpm/SKILL.md).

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

See [docs/install.md](docs/install.md) for all installers, package managers, and release status.

```powershell
# Go (works immediately from main)
go install github.com/piyushgargog/silt/cmd/siltpm@latest
go install github.com/piyushgargog/silt/cmd/siltpmd@latest   # optional team sync server

# Windows PowerShell one-liner (after first v* release tag)
irm https://raw.githubusercontent.com/piyushgargog/silt/main/install.ps1 | iex

# Linux & macOS curl one-liner (after first v* release tag)
curl -fsSL https://raw.githubusercontent.com/piyushgargog/silt/main/install.sh | sh

# npm / npx (packaging/npm)        · pip / pipx / uv (packaging/pypi)
npm install -g siltpm              # or: pipx install siltpm

# Scoop / Homebrew (from release assets)
scoop install https://github.com/piyushgargog/silt/releases/latest/download/siltpm.json
brew install https://github.com/piyushgargog/silt/releases/latest/download/siltpm.rb

# Docker (local build)
docker build -t siltpm . && docker run --rm -it -v "${PWD}:/work" siltpm --help
```

Windows GUI Setup `.exe` (Inno Setup script in `packaging/windows/siltpm.iss`) and Winget manifests (`packaging/winget/`) are also generated on every tagged release.

Or build from source:

```powershell
git clone https://github.com/piyushgargog/silt.git
cd silt
go install ./cmd/siltpm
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

### Everyday snapshots and recovery

See the [capability audit](docs/capability-audit.md) for tested workflows
and known limits. Use [snapshot tags](docs/vcs.md#snapshot-tags) to name
saved versions and exchange them with a Silt remote.

Use `siltpm snap status` and `siltpm snap diff` to review work. Save a
checkpoint with `siltpm snap save "message" --task T1`. Inspect its history
with `siltpm snap log --task T1` and verify local objects with `siltpm snap fsck`.

For a configured Silt remote, `siltpm snap pull origin main --no-apply`
downloads objects without advancing the active lane or replacing files.
Run the same command without `--no-apply` to update the checkout. An inactive
lane can advance without touching the current checkout. Pull checks local
changes before and after transfer, even with `--force`. Save edits on a
separate lane before retrying. The checkout validates target paths and
changed objects before removing files.

Silt records a local recovery journal before applying a snapshot during
`snap switch`, `snap pull`, `snap merge` or `snap restore`. A failed write
triggers rollback. If the process stops midway, inspect the pending changes
with `siltpm snap recover --json` and run `siltpm snap recover --yes` to
roll back. Recovery checks each affected path first. If another edit is
detected, preserve it separately and resolve that path before retrying.
Keep the local `.siltpm` directory intact until recovery finishes.
Git operations use Git's checkout machinery and separate safety snapshots.

Use `--sparse docs/` to fetch one subtree or `--full` to expand it again.
Snapshots inherit excluded paths from the current tip. Missing blobs still
need to be fetched before a full offline restore.

### Work with Git

Use an existing Git installation and configured credentials. Clone into a new
directory to create a linked Silt project and its first local snapshot.
For an existing checkout, run `siltpm init` once at the repository root.

```powershell
siltpm git clone https://github.com/OWNER/REPO.git work --branch main
cd work
siltpm git fetch               # refresh remote refs, leave files alone
siltpm git pull                # fast-forward the current Git branch
siltpm git push                # send existing commits on this branch
siltpm git sync --json         # pull if behind, push if ahead
```

These commands use the same branch name on `origin`. Select another configured
remote with `--remote NAME`. Push a new branch once before using sync.
Push and sync never stage or commit edits. Use `siltpm snap publish "message"`
to create and publish a milestone. For Silt snapshot remotes use `snap push`
and `snap pull`.

Before changing files, pull and sync check for local changes and save a
recovery snapshot. A successful fast-forward saves the updated checkout too.
With `--json`, the IDs are in `data.safety_snapshot` and `data.snapshot`.
If local edits block an update or histories diverge, the command exits with
code 4. Commit or stash edits, or reconcile diverged history in Git, then retry.

Use `siltpm snap git-status --json` to compare the last Git snapshot trailer
with the active Silt tip. Check `git_dirty` separately for uncommitted work.
`siltpm snap publish "message" --branch release/test` publishes the current
Git HEAD to the named remote branch. Silt rejects detached HEAD and tracked
`.siltpm` metadata. Import a commit with `siltpm snap from-git HEAD`.
Imports and patches preserve Git symlinks (120000) and submodule commit
pins (160000). Silt records the link text without copying the target.
Checkout requires OS symlink support and rejects absolute targets, paths
outside the project and links directly into reserved metadata.

An uninitialized submodule is represented by an empty directory and its
pin. Silt neither downloads submodules nor updates a populated submodule
to another commit. Reconcile that checkout separately before switching
pins. Save changes inside the nested repository independently.

Export a patch with `siltpm snap patch FROM TO --out change.patch`. Text
patches preserve line endings and empty files. Binary patches include both
directions and use Git's default SHA-1 object format. Silt stores blobs
with SHA-256.

### Removing tasks

Use `complete` after finishing active work. To close a project with open
tasks, resolve any claims or runs first and use `complete --allow-open`.
Inactive projects stay out of `next` and `ready`. Run `reopen` to resume work.

`siltpm remove T2 --yes` keeps a historical record for sync and project
memory. Removed tasks stay out of reports, templates and agent status counts.
Remove live dependents or clear their prerequisites first. Removing the
last child reopens a parent whose completion was derived from its children.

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
