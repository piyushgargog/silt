# Silt

**Local-first project manager for the terminal — with a built-in, agent-native snapshot VCS.**

[![CI](https://github.com/piyushgargog/silt/actions/workflows/ci.yml/badge.svg)](https://github.com/piyushgargog/silt/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/piyushgargog/silt?label=release)](https://github.com/piyushgargog/silt/releases/latest)
[![PyPI](https://img.shields.io/pypi/v/siltpm?label=pypi)](https://pypi.org/project/siltpm/)
[![npm](https://img.shields.io/npm/v/siltpm?label=npm)](https://www.npmjs.com/package/siltpm)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

[Website](https://piyushgargog.github.io/silt/) · [Quickstart](https://piyushgargog.github.io/silt/docs/) · [Interactive Labs](https://piyushgargog.github.io/silt/labs.html) · [Release notes](docs/releases/v0.1.3.md)

Silt keeps tasks, dependencies, memory, snapshots, releases, and AI agent runs together in one fast offline-first tool. It runs locally on SQLite (`siltpm.db`), versions files inside `.siltpm/vcs/` with full 256-bit SHA-256 Merkle hashing, and bridges cleanly to GitHub when you want to publish a milestone.

> **Binary names:** The project is **Silt**; commands are **`siltpm`** (CLI) and **`siltpmd`** (optional team sync server).

## Install

```sh
# npm / npx
npm install -g siltpm
siltpm --version

# pip / pipx / uv
pipx install siltpm

# Homebrew (macOS & Linux)
brew install piyushgargog/tap/siltpm

# Scoop (Windows)
scoop bucket add siltpm https://github.com/piyushgargog/scoop-bucket
scoop install siltpm

# Winget (Windows — pending PR #524709, not yet merged)
# winget install piyushgargog.siltpm

# Go
go install github.com/piyushgargog/silt/cmd/siltpm@latest
```

[Troubleshoot missing npm binaries](docs/install.md#troubleshoot-a-missing-npm-binary). One-line script installers, the Windows `.exe` setup (`siltpm-windows-amd64-setup.exe`), and Docker instructions are in [docs/install.md](docs/install.md).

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
- **Snapshot VCS (`siltpm snap`)** — zero staging area, works standalone with zero Git required, full 64-hex SHA-256 Merkle tree/commit hashing, `.siltpmignore`/`.siltpmattributes` (`snap attributes`), `SLPK3`/`SLIX3` delta+solid packs (`--prune`, never-bloat guard), native `snap clone` (directory + authenticated HTTPS by name or UUID `--sparse`), `snap ls-remote`, `snap subproject`, `snap publish --native`, lanes, worktrees, 3-way merge, `amend`/`squash` with auto-rebase, `rebase-i`, `reflog`, `renames`, `blame-follow`, `stash`, `cherry-pick`, `revert`, pure-Go `snap am` (`--git-apply` optional), `bisect run`, built-in Ed25519 signing (`snap keygen`/`sign`/`verify`, optional `gpg`/SSH), LFS, opt-in externally trusted hooks, `watch`, tags, sparse- & shallow-aware `fsck`, locked `gc`, shallow & sparse pull.
- **Scale checks** — [measurements and workload boundaries](docs/operations.md) for the 10,000-task dashboard and named reads across 1,000,000 tasks.
- **Git & GitHub Bridge** — `git clone/fetch/pull/push/sync`, `snap from-git`, `snap to-git`, `snap git-export`, pure-Go `snap git-object`, one-command `snap publish` (auto-closes `gh:#N` tasks), `siltpm gh` (`status`, `runs`, `run log-failed`, `issues [--import]`, `pr review/merge/checks/create/diff/checkout`, `gist`, `repo`, `secret`, `variable`), and HMAC-SHA256 `webhook ingest|listen`.
- **Planning, Automation & Dashboard** — persistent `sprint` (ideal burndown & rolling velocity), custom `field` and `workflow` statuses, event `automation` rules, `notify` & `sla`, deduplicated `attach`, Markdown `doc` wiki, saved `view` filters, `billing` CSV/JSON export, automated `level` balancing, and embedded local `siltpm serve` web dashboard (auth required on non-loopback binds, optional Bearer token & RBAC on loopback).
- **AI Agents & MCP** — `claude` (default, OAuth-safe), `codex`, `agy` (`gemini`), `opencode`, `custom`, `delegate --lane`, `plan-ai`, `mcp serve`, per-project autonomy `policy`, `orchestrate --portfolio --per-project 3`, and fail-closed Docker sandbox.
- **Releases, Backups & Team Sync** — `version`/`changelog`/`release` lifecycle, AES-256-GCM encrypted portable bundles, cross-project `portfolio` & `inbox`, and optional self-hosted `siltpmd` (PostgreSQL 17, OIDC, RBAC, SSE `watch`, shared leases, project slug discovery, remote ref listing, `SLBLDL01` batched blob wire sync with legacy fallback, server-side VCS diff, filtered inbox, verified HTTPS asset transfers).

## For AI Agents

Every command supports `--json` (one `schema: 1` envelope) and deterministic exit codes (`0` ok, `2` invalid, `3` missing, `4` conflict/dirty/claim, `5` needs `--yes`, `6` offline dependency, `7` integrity/check failure).

- **[AGENTS.md](AGENTS.md)** — operating rules, exit codes, and intent-to-command map.
- **[llms.txt](llms.txt)** — concise index of all docs and source packages.
- **[skills/siltpm/SKILL.md](skills/siltpm/SKILL.md)** — attachable Agent Skill with ready workflows.

## Documentation

- [Install Guide](docs/install.md) — all package managers, installers, Docker, shell completions
- [Commands Reference](docs/commands.md) — full CLI flags, GitHub bridge, sprints, packs, releases, orchestration
- [Snapshot VCS](docs/vcs.md) — lanes, merges, history replay, sparse sync, Git bridge
- [Agents, MCP & Sandbox](docs/agents-and-mcp.md) — adapters, isolation, delegation, autonomy policy
- [Team Sync (`siltpmd`)](docs/team-sync.md) — PostgreSQL + OIDC setup and REST/SSE/VCS API
- [Capability Audit](docs/capability-audit.md) — verified test evidence and known boundaries

## Contributing & Security

- Build & test: `gofmt -w .`, `go vet ./...`, `go test -count=1 -race ./...`
- See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines and [SECURITY.md](SECURITY.md) for private vulnerability reporting.
- Licensed under [MIT](LICENSE).
