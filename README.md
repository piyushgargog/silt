# Silt

**Local-first terminal project manager with a built-in, agent-native snapshot VCS.**

*Sessions end. Context stays.*

[![Release](https://img.shields.io/github/v/release/piyushgargog/silt?label=release)](https://github.com/piyushgargog/silt/releases/latest)
[![CI](https://github.com/piyushgargog/silt/actions/workflows/ci.yml/badge.svg)](https://github.com/piyushgargog/silt/actions/workflows/ci.yml)
[![PyPI](https://img.shields.io/pypi/v/siltpm?label=pypi)](https://pypi.org/project/siltpm/)
[![npm](https://img.shields.io/npm/v/siltpm?label=npm)](https://www.npmjs.com/package/siltpm)
[![Go](https://img.shields.io/github/go-mod/go-version/piyushgargog/silt)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Silt gives humans and AI coding agents one durable source of truth for tasks, dependencies, memory, snapshots, releases, and Git publishing. It runs completely offline on SQLite (`siltpm.db`) and stores content-addressed snapshots inside `.siltpm/vcs/`.

> **Naming:** The project is **Silt**. The CLI binary is **`siltpm`** (sync server: **`siltpmd`**) to avoid colliding with the unrelated `Urcra/silt` CLI.

---

## Architecture

```mermaid
flowchart LR
    Human["Human / TUI"] --> CLI["siltpm CLI"]
    Agent["AI Agent / MCP"] --> CLI
    CLI --> DB[("SQLite\nTasks · Op-Log · Memory")]
    CLI --> VCS[("Snapshot VCS\n.siltpm/vcs/")]
    CLI --> Adapters["claude · codex · agy\nopencode · custom"]
    CLI -- "snap publish / git sync" --> Git["Git / GitHub"]
    CLI -. "optional HTTPS" .-> Server["siltpmd\nPostgreSQL · OIDC · SSE"]
```

---

## Installation

Choose any package manager or installer. Prebuilt downloads are SHA-256 verified against `SHA256SUMS.txt`.

| Platform | Command |
| --- | --- |
| **npm / npx** | `npm install -g siltpm` |
| **pip / pipx / uv** | `pipx install siltpm` *(or `pip install siltpm`)* |
| **Homebrew (macOS / Linux)** | `brew install piyushgargog/tap/siltpm` |
| **Scoop (Windows)** | `scoop bucket add siltpm https://github.com/piyushgargog/scoop-bucket && scoop install siltpm` |
| **Winget (Windows)** | `winget install piyushgargog.siltpm` *(PR [`#524709`](https://github.com/microsoft/winget-pkgs/pull/524709) pending merge)* |
| **Go** | `go install github.com/piyushgargog/silt/cmd/siltpm@latest` |
| **PowerShell (Windows)** | `irm https://raw.githubusercontent.com/piyushgargog/silt/main/install.ps1 \| iex` |
| **curl (Linux / macOS)** | `curl -fsSL https://raw.githubusercontent.com/piyushgargog/silt/main/install.sh \| sh` |

Windows GUI setup (`siltpm-windows-amd64-setup.exe`), portable archives for 6 OS/arch targets, and Docker instructions are in [docs/install.md](docs/install.md).

---

## Quick Start

```sh
# 1. Initialize and plan work
siltpm init my-app
siltpm add "Implement auth middleware" --priority high --tag auth
siltpm add "Write integration tests" --after T1 --milestone

# 2. Inspect work and run in terminal UI
siltpm ready          # urgency-ranked unblocked leaves
siltpm board          # Kanban columns
siltpm graph          # dependency and hierarchy tree
siltpm tui            # full-screen interactive UI

# 3. Checkpoint, edit, and publish one clean milestone commit
siltpm start T1
siltpm snap save "before auth middleware" --task T1
siltpm done T1
siltpm snap publish "Implement auth middleware"
```

Folderless projects (courses, goals, personal tracking):

```sh
siltpm project create "Learn Go"
siltpm -p "Learn Go" progress --mode numeric --current 4 --target 12 --unit chapters
siltpm -p "Learn Go" add "Read interfaces chapter" --tag reading
```

---

## Capabilities

| Area | What Silt Provides |
| --- | --- |
| **Project Management** | Nested weighted tasks, DAG cycle checks, `ready` urgency scoring, `board`, `graph`, `chart`, `tui`, habits, recurring tasks, timers, focus sessions, templates, deterministic JSONL export. |
| **Time Travel & Recovery** | Project op-log (`ops`, `diff`, `rollback`), checkout recovery journal (`snap recover`), encrypted portable project bundles (`bundle create/restore` with AES-256-GCM). |
| **Snapshot VCS (`siltpm snap`)** | Zero staging area, gzip SHA-256 blobs, nested `.gitignore`/`.siltpmignore`, POSIX `+x` modes, lanes (`branch [-d\|-D]`), 3-way LCA merge with conflict markers & `abort`, `amend`/`squash` with auto-rebase, `stash`, `cherry-pick`, `revert`, `rebase`, `blame`, `bisect run`, tags, `fsck`, locked `gc`, Scion-style `--sparse` pull, server-side `remote diff`. |
| **Git & GitHub Bridge** | `git clone/fetch/pull/push/sync` (fast-forward safe), `snap from-git`, `snap to-git`, `snap publish` (auto-ignores `/.siltpm/`, appends `Silt-Snapshot:` trailer), symlinks (`120000`), submodule pins (`160000`), reversible `git apply` patches, `git tag-push`/`tag-import`. |
| **AI Agents & Orchestration** | 5 adapters (`claude` default with OAuth-safe `--restricted`, `codex`, `agy`/`gemini`, `opencode`, `custom`), `plan-ai`, `delegate --lane`, parallel `run`, MCP stdio bridge (`mcp serve`), per-project autonomy `policy`, restart-safe `orchestrate --portfolio --budget N`, fail-closed Docker sandbox. |
| **Releases & Portfolio** | `version [bump]`, `changelog`, `release create/preview/approve/publish/rollback/withdraw/manifest/github/git-tag`, cross-project `depends-on` (stable UIDs), `portfolio` critical path & capacity overages, `inbox`. |
| **Team Sync (`siltpmd`)** | Optional self-hosted HTTPS server (PostgreSQL 17 / SQLite, OIDC, RBAC, optimistic `If-Match` `PUT`, SSE `watch`, shared task leases, idempotent `/operations` + offline outbox, field-by-field conflict resolution, streaming VCS object sync). |

---

## For AI Agents

Silt enforces a strict machine contract so agents never need to parse prose:

- **Single JSON envelope:** Every command supports `--json`, emitting exactly one object (`{"schema":1,"ok":true,"data":...}` or `{"schema":1,"ok":false,"error":{"code":N,"message":"..."}}`).
- **Deterministic exit codes:** `0` ok · `2` invalid input · `3` not found · `4` conflict / dirty / claim / merge · `5` permission / missing `--yes` · `6` external dependency offline · `7` check / integrity / decrypt failure.
- **Agent contract & skill:**
  - [AGENTS.md](AGENTS.md) — terse operating rules, safety invariants, and intent-to-command table.
  - [llms.txt](llms.txt) — structured documentation and source index.
  - [skills/siltpm/SKILL.md](skills/siltpm/SKILL.md) — attachable Agent Skill with copy-paste workflows.
- **MCP server:** `siltpm -p <project> mcp serve` (read-only by default; add `--allow-write` for claims, checkpoints, handoffs, and review-gated submissions).

---

## Documentation

| Document | Audience | Contents |
| --- | --- | --- |
| [docs/install.md](docs/install.md) | Humans | All installers, package managers, Docker, shell completions |
| [docs/commands.md](docs/commands.md) | Humans & Agents | Complete CLI reference, flags, exit codes, bundles, releases, orchestration |
| [docs/vcs.md](docs/vcs.md) | Humans & Agents | Snapshot VCS layout, ignore rules, DAG ancestry, merge, sparse sync, Git workflow |
| [docs/agents-and-mcp.md](docs/agents-and-mcp.md) | Humans & Agents | Adapters, isolation, `delegate --lane`, MCP bridge, autonomy policy, Docker sandbox |
| [docs/team-sync.md](docs/team-sync.md) | Operators & Agents | `siltpmd` setup, OIDC/RBAC, privacy boundary, REST + SSE + VCS API |
| [docs/capability-audit.md](docs/capability-audit.md) | Auditors & Engineers | Verified capabilities mapped to test names and honest boundaries |
| [AGENTS.md](AGENTS.md) | AI Agents | Authoritative operating contract |
| [skills/siltpm/SKILL.md](skills/siltpm/SKILL.md) | AI Agents | Attachable skill manifest |

---

## Security & Privacy

- **Offline by default:** Core PM and VCS commands require no network connection or account.
- **Strict privacy boundary:** Private notes, `journal` entries, local filesystem paths, linked Git paths, local `command` shortcuts, timers, focus sessions, and habits never leave the machine.
- **Encrypted backups:** `siltpm bundle create FILE --passphrase-env ENV` protects private records, working files, snapshots, and tags with AES-256-GCM (PBKDF2-SHA256, 210,000 iterations).
- **Fail-closed sandbox:** `siltpm sandbox run` enforces `--network=none`, `--read-only`, `--cap-drop=ALL`, `--no-new-privileges`, `--tmpfs noexec`, and refuses dirty working trees.

---

## Development & Verification

```sh
gofmt -w .
go vet ./...
go test -count=1 -race ./...
SILTPM_BENCH_TEST=1 go test -run TestDashboardWarmP95 -v ./internal/siltpm
go test -run=^$ -fuzz='^Fuzz(DecodeSnapshot|ProjectValidate|Merge)$' -fuzztime=10s ./internal/siltpm
```

Verified on Windows, Ubuntu (`-race`), macOS (`-race`), and PostgreSQL 17 via [GitHub Actions CI](https://github.com/piyushgargog/silt/actions/workflows/ci.yml). Dashboard benchmark (100 projects / 10,000 tasks): cold `23.45 ms`, warm p50 `22.18 ms`, warm p95 `34.50 ms` (target `< 300 ms`).

Optional integration tests:
- `SILTPM_TEST_POSTGRES="postgres://..." go test -count=1 -race -v ./internal/team`
- `SILTPM_LIVE_TEST=1 go test -count=1 -run TestLiveCodex -v ./internal/siltpm`

## License

[MIT](LICENSE) © 2027 piyushgargog
