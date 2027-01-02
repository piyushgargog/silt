# AGENTS.md — Operating Contract for AI Agents Working with Silt (`siltpm`)

This file is the authoritative, terse specification for AI coding agents (Claude Code, Codex, Antigravity, OpenCode, Cursor, MCP clients). Follow every rule literally.

## 1. Identity & Naming (MUST)
- Project name: **Silt**.
- Binaries: **`siltpm`** (CLI), **`siltpmd`** (optional team sync server). Never invoke `silt` (unrelated CLI).
- Metadata dir: `.siltpm/` (must be gitignored via `/.siltpm/`).
- Default DB: `%LOCALAPPDATA%\Silt\siltpm.db` (Windows) or user config dir. Override with `SILTPM_HOME`.
- Env prefix: `SILTPM_*`.
- **Safety invariant:** NEVER run tests or destructive commands against the user's real `SILTPM_HOME`. Always use a fresh temp directory.

## 2. Machine Contract (MUST)
- Always pass `--json` when parsing output programmatically.
- Every `--json` call emits **exactly one** JSON object:
  - Success: `{"schema":1,"ok":true,"data":...}`
  - Error: `{"schema":1,"ok":false,"error":{"code":N,"message":"..."}}`
- Always check exit codes (never string-match prose):
  - `0` ok
  - `2` invalid flag / argument / validation failure
  - `3` missing project / task / snapshot / tag / remote
  - `4` conflict / stale revision / active claim / dirty checkout / merge conflict
  - `5` permission denied / missing explicit `--yes` confirmation
  - `6` external dependency unavailable (Docker, Git, provider, sync server)
  - `7` check failed / integrity error (`fsck`, corrupt blob, decrypt/tamper failure)

## 3. Core Workflow Rules (MUST)
1. **Start of session:** run `siltpm resume --json` and `siltpm context --json` (or `siltpm context TASK --budget 1500 --json`).
2. **Pick work:** run `siltpm ready --json` (urgency-ranked unblocked leaves). Never edit a task held by another claim.
3. **Checkpoint before risky edits:** run `siltpm snap save "before <task>" --task T1 --agent <name> --json`.
4. **Isolate multi-file proposals:** use `siltpm snap branch agent/<task>` or `siltpm delegate T1 --lane`.
5. **Respect privacy:** never copy `journal` or `--private` entries into exports, commits, PRs, or shared remotes.
6. **Clean milestone publishing:** use `siltpm snap publish "concise milestone message"` only after tests pass. Do **not** spam one Git commit per file edit.
7. **On interrupted checkout:** run `siltpm snap recover --json`, inspect, then `siltpm snap recover --yes`.
8. **On merge conflict (exit `4`):** resolve `<<<<<<<` / `=======` / `>>>>>>>` markers and run `siltpm snap save`, or restore pre-merge state with `siltpm snap abort`.
9. **On releases:** prepare `/.siltpm/` in `.gitignore` and snapshot *before* `release create` + `approve` so `snap publish` preserves the exact approved tree.

## 4. Intent → Exact Command Map
| Intent | Exact Command |
| --- | --- |
| Resume project state | `siltpm resume --json` |
| Compact task brief | `siltpm context [TASK] --budget 1500 --json` |
| Next actionable task | `siltpm next --json` |
| All ready tasks (ranked) | `siltpm ready --json` |
| Add task with dep | `siltpm add "TITLE" --after T1 --weight 1 --priority normal --json` |
| Mark done / reopen | `siltpm done T1 --json` / `siltpm undo T1 --json` |
| Soft-delete task | `siltpm remove T1 --yes --json` |
| Save snapshot | `siltpm snap save "MSG" --task T1 --agent <id> --json` |
| Lane history (clean) | `siltpm snap log --json` (add `--all` for unreferenced objects) |
| Diff working tree / snaps | `siltpm snap diff [FROM] [TO] --json` |
| Export Git patch | `siltpm snap patch [FROM] [TO] --out file.patch` |
| Create / switch / delete lane | `siltpm snap branch NAME` / `siltpm snap switch NAME` / `siltpm snap branch -d NAME` |
| Merge lane (3-way LCA) | `siltpm snap merge LANE --agent <id> --json` |
| Automated bug hunt | `siltpm snap bisect run --good G --bad B -- <cmd>` |
| Inspect snapshot / diff | `siltpm snap show [REF] [--patch] --json` |
| Undo last snapshot | `siltpm snap undo [--hard] --json` |
| Search history (read-only) | `siltpm snap grep PATTERN [REF] [-i] --json` |
| Export clean archive | `siltpm snap archive [REF] --out file.tar.gz` |
| Verify VCS integrity | `siltpm snap fsck --json` |
| Push milestone to GitHub | `siltpm snap publish "MSG" --json` |
| Publish natively (no Git) | `siltpm snap publish "MSG" --native --remote origin --json` |
| Native clone (dir / HTTPS) | `siltpm snap clone SOURCE [DEST] [--project NAME\|UUID] [--sparse P1,P2] --json` |
| List remote lane refs | `siltpm snap ls-remote [REMOTE] --json` |
| Native pinned subprojects | `siltpm snap subproject add\|status\|update\|remove` (`--yes` on writes) |
| Inspect file rules | `siltpm snap attributes PATH --json` |
| Apply patch (pure Go) | `siltpm snap am PATCH... [--git-apply] --json` |
| Built-in Ed25519 signing | `siltpm snap keygen` · `siltpm snap sign [REF]` · `siltpm snap verify [REF] [--pub F]` |
| Git sync (FF-only) | `siltpm git fetch` / `siltpm git pull` / `siltpm git push` / `siltpm git sync --json` |
| Encrypted full backup | `siltpm bundle create FILE --passphrase-env ENV` |
| Portfolio forecast | `siltpm portfolio --capacity 40 --json` |
| Multi-project dispatch | `siltpm orchestrate --portfolio --per-project 3 --budget N --apply --json` |
| Release flow | `siltpm release create V` → `approve V` → `publish V` → `manifest V --asset F` |
| GitHub issues / PRs / CI | `siltpm gh status` / `runs` / `run log-failed` / `issues [--import]` / `pr checks` (`--yes` on writes) |
| Webhooks / automations | `siltpm webhook ingest\|listen` · `siltpm automation add\|test` |
| Sprints / docs / dashboard | `siltpm sprint` · `siltpm doc` · `siltpm field` · `siltpm workflow` · `siltpm serve` |
| Snapshot storage & history | `siltpm snap pack` / `worktree` / `reflog` / `renames` / `rebase-i` / `sign` / `verify` |
| System health check | `siltpm doctor --json` |

## 5. Deep References
- Index for LLMs: [llms.txt](llms.txt)
- Attachable Agent Skill: [skills/siltpm/SKILL.md](skills/siltpm/SKILL.md)
- Human overview: [README.md](README.md)
- Full CLI reference: [docs/commands.md](docs/commands.md)
- Snapshot VCS manual: [docs/vcs.md](docs/vcs.md)
- Agents & MCP: [docs/agents-and-mcp.md](docs/agents-and-mcp.md)
- Team sync (`siltpmd`): [docs/team-sync.md](docs/team-sync.md)
- Capability audit: [docs/capability-audit.md](docs/capability-audit.md)
- Operations and load checks: [docs/operations.md](docs/operations.md)
- Install guide: [docs/install.md](docs/install.md)

## 6. Repo Test & Build Rules (Contributors)
- Format/vet: `gofmt -w .` then `go vet ./...`.
- Race suite (isolated): `go test -count=1 -race ./...`.
- PowerShell 5.1 host: do not use `&&` or `||`; use `;` and check `$LASTEXITCODE`.
- Build: `go build -o siltpm.exe ./cmd/siltpm` and `go build -o siltpmd.exe ./cmd/siltpmd`.
