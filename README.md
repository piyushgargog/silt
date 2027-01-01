[![CI](https://github.com/piyushgargog/silt/actions/workflows/ci.yml/badge.svg)](https://github.com/piyushgargog/silt/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/piyushgargog/silt?label=release)](https://github.com/piyushgargog/silt/releases/latest)
[![PyPI](https://img.shields.io/pypi/v/siltpm?label=pypi)](https://pypi.org/project/siltpm/)
[![npm](https://img.shields.io/npm/v/siltpm?label=npm)](https://www.npmjs.com/package/siltpm)

Silt - local-first project manager and snapshot VCS
===================================================

Silt is a local-first terminal project manager written in Go with a
content-addressed snapshot VCS (`siltpm snap`), structured project
memory, parallel AI agent delegation, an MCP stdio bridge, and an
optional self-hosted HTTPS sync server (`siltpmd`).

The project name is Silt. Its command-line binaries are named `siltpm`
and `siltpmd` to avoid colliding with the unrelated `Urcra/silt` CLI.

Silt is Open Source software covered by the MIT License (see [LICENSE][]).
It runs completely offline on SQLite (`siltpm.db`) and stores snapshots
inside `.siltpm/vcs/`.

Please read [docs/install.md][] for installation instructions (npm, pip,
Homebrew, Scoop, Winget, Go, PowerShell, curl, Docker, and source).

See [docs/commands.md][] for the full command reference,
[docs/vcs.md][] for the snapshot VCS and Git bridge manual,
[docs/agents-and-mcp.md][] for agent adapters, MCP, and sandbox isolation,
and [docs/team-sync.md][] for running `siltpmd` with PostgreSQL and OIDC.

If you are working through an AI coding agent, read [AGENTS.md][] for
the machine contract (`--json` schema, exit codes, invariants, and
command map), [llms.txt][] for the documentation index, and
[skills/siltpm/SKILL.md][] for the attachable agent skill.

See [docs/capability-audit.md][] for the current list of tested
capabilities, named test evidence, and known limitations.

Bug reports, feature requests, and patches are welcome via GitHub issues
and pull requests at <https://github.com/piyushgargog/silt>; read
[CONTRIBUTING.md][] before submitting changes.

Security issues should be disclosed privately following [SECURITY.md][].

The source tree is organized into:

 - `cmd/siltpm` — CLI entry point (`siltpm`)
 - `cmd/siltpmd` — optional team sync server (`siltpmd`)
 - `internal/siltpm` — project core, SQLite store, views, TUI, agents,
   snapshot VCS, Git bridge, bundles, releases, and orchestration
 - `internal/team` — `siltpmd` HTTP/HTTPS API, leases, SSE, and VCS sync
 - `internal/tagref` — snapshot ID and tag name validation
 - `packaging` — Homebrew, Scoop, Winget, npm, PyPI, and Inno Setup definitions

[LICENSE]: LICENSE
[docs/install.md]: docs/install.md
[docs/commands.md]: docs/commands.md
[docs/vcs.md]: docs/vcs.md
[docs/agents-and-mcp.md]: docs/agents-and-mcp.md
[docs/team-sync.md]: docs/team-sync.md
[docs/capability-audit.md]: docs/capability-audit.md
[AGENTS.md]: AGENTS.md
[llms.txt]: llms.txt
[skills/siltpm/SKILL.md]: skills/siltpm/SKILL.md
[CONTRIBUTING.md]: CONTRIBUTING.md
[SECURITY.md]: SECURITY.md
