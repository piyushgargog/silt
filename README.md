# Silt

**Local-first project manager for the terminal — with a built-in, agent-native snapshot VCS.**

[![CI](https://github.com/piyushgargog/silt/actions/workflows/ci.yml/badge.svg)](https://github.com/piyushgargog/silt/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/piyushgargog/silt?label=release)](https://github.com/piyushgargog/silt/releases/latest)
[![PyPI](https://img.shields.io/pypi/v/siltpm?label=pypi)](https://pypi.org/project/siltpm/)
[![npm](https://img.shields.io/npm/v/siltpm?label=npm)](https://www.npmjs.com/package/siltpm)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

*Sessions end. Context stays.*

Silt keeps tasks, dependencies, memory, snapshots, releases, and AI agent runs together in one fast offline-first tool. It runs locally on SQLite (`siltpm.db`), versions files inside `.siltpm/vcs/` with full 256-bit SHA-256 Merkle hashing, and bridges cleanly to GitHub when you want to publish a milestone.

> **Binary names:** The project is **Silt**; commands are **`siltpm`** (CLI) and **`siltpmd`** (optional team sync server) to avoid colliding with `Urcra/silt`.

## Install

```sh
# npm / npx
npm install -g siltpm

# pip / pipx / uv
pipx install siltpm

# Homebrew (macOS & Linux)
brew install piyushgargog/tap/siltpm

# Scoop (Windows)
scoop bucket add siltpm https://github.com/piyushgargog/scoop-bucket
scoop install siltpm

# Winget (Windows — PR #524709 awaiting merge)
winget install piyushgargog.siltpm

# Go
go install github.com/piyushgargog/silt/cmd/siltpm@latest
```

One-line script installers, the Windows `.exe` setup (`siltpm-windows-amd64-setup.exe`), and Docker instructions are in [docs/install.md](docs/install.md).

## Quick Start

```sh
siltpm init my-app
siltpm add "Build auth middleware" --priority high --tag auth
siltpm add "Add integration tests" --after T1 --milestone

siltpm ready                  # unblocked tasks ranked by urgency
siltpm board                  # Kanban board in terminal
siltpm tui                    # interactive terminal UI

siltpm start T1
siltpm snap save "before auth" --task T1
siltpm done T1
siltpm snap publish "Implement auth middleware"
```

## What's Inside

- **Project Management & Memory** — nested weighted tasks, dependency cycle checks, `ops`/`diff`/`rollback` time travel, habits, timers, focus sessions, templates, and token-budgeted `siltpm context`.
- **Snapshot VCS (`siltpm snap`)** — zero staging area, gzip SHA-256 blobs, full 64-hex Merkle tree/commit hashing, lanes, 3-way merge with conflict markers, `amend`/`squash` with auto-rebase, `stash`, `cherry-pick`, `revert`, `rebase`, `blame`, `bisect run`, tags, `fsck`, locked `gc`, and sparse pull.
- **Git & GitHub Bridge** — `git clone/fetch/pull/push/sync`, `snap from-git`, `snap to-git`, one-command `snap publish`, symlinks (`120000`), submodule pins (`160000`), and `git apply` patches.
- **AI Agents & MCP** — `claude` (default, OAuth-safe), `codex`, `agy` (`gemini`), `opencode`, `custom`, `delegate --lane`, `plan-ai`, `mcp serve`, per-project autonomy `policy`, `orchestrate --portfolio`, and fail-closed Docker sandbox.
- **Releases, Backups & Team Sync** — `version`/`changelog`/`release` lifecycle, AES-256-GCM encrypted portable bundles, cross-project `portfolio` & `inbox`, and optional self-hosted `siltpmd` (PostgreSQL 17, OIDC, RBAC, SSE `watch`, shared leases, server-side VCS diff).

## For AI Agents

Every command supports `--json` (one `schema: 1` envelope) and deterministic exit codes (`0` ok, `2` invalid, `3` missing, `4` conflict/dirty/claim, `5` needs `--yes`, `6` offline dependency, `7` integrity/check failure).

- **[AGENTS.md](AGENTS.md)** — operating rules, exit codes, and intent-to-command map.
- **[llms.txt](llms.txt)** — concise index of all docs and source packages.
- **[skills/siltpm/SKILL.md](skills/siltpm/SKILL.md)** — attachable Agent Skill with ready workflows.

## Documentation

- [Install Guide](docs/install.md) — all package managers, installers, Docker, shell completions
- [Commands Reference](docs/commands.md) — full CLI flags, bundles, releases, orchestration
- [Snapshot VCS](docs/vcs.md) — lanes, merges, history replay, sparse sync, Git bridge
- [Agents, MCP & Sandbox](docs/agents-and-mcp.md) — adapters, isolation, delegation, autonomy policy
- [Team Sync (`siltpmd`)](docs/team-sync.md) — PostgreSQL + OIDC setup and REST/SSE/VCS API
- [Capability Audit](docs/capability-audit.md) — verified test evidence and known boundaries

## Contributing & Security

- Build & test: `gofmt -w .`, `go vet ./...`, `go test -count=1 -race ./...`
- See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines and [SECURITY.md](SECURITY.md) for private vulnerability reporting.
- Licensed under [MIT](LICENSE).
