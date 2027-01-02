# Agents, Claims, MCP & Sandbox

Silt keeps the same task, check, and approval rules for humans and AI agents alike. A successful model exit code never marks a task done on its own — required checks and explicit approval still govern completion.

## Direct adapters

| Adapter | Default | Invocation / Isolation |
| --- | --- | --- |
| `claude` | **Yes** | `--print --restricted --tools "" --disable-slash-commands --strict-mcp-config --no-session-persistence --output-format json` in a temp directory. Compatible with both `claude.ai` OAuth login and `ANTHROPIC_API_KEY`. |
| `codex` | No | `codex exec --ephemeral --ignore-user-config --ignore-rules --skip-git-repo-check --sandbox read-only --disable shell_tool --disable unified_exec --no-subagents --web-search disabled --json --output-schema ...` in a temp directory. |
| `agy` (`gemini` alias) | No | Antigravity CLI: `--no-server --sandbox --disable-slash-commands --output-format json --json-schema <temp> -p <prompt>` in a temp directory. Requires `status == "SUCCESS"` and valid structured/plain output. |
| `opencode` | No | `opencode run --pure --format json --dir <temp>`. Parses JSONL text events (tolerates OpenCode v2 missing `step_finish`; rejects `error` events). |
| `custom` | No | Executes local path in `SILTPM_CUSTOM_AGENT` (optional JSON string array `SILTPM_CUSTOM_AGENT_ARGS`). Receives `{"task","input"}` JSON on stdin; must return `{"result":"..."}`. `.siltpm/` and remote snapshots can never configure this executable. |

All adapters run with an allowlisted environment, a bounded output buffer, and an explicit timeout (default `3m`, max `30m`).

## Delegation, verification & approval

```powershell
# Single task (uses default claude adapter)
siltpm delegate T1 --file greeting.txt --with-context --timeout 3m --max-attempts 3

# Break a high-level objective into validated tasks (preview unless --apply)
siltpm plan-ai "Add user authentication with JWT" --agent claude
siltpm plan-ai "Add user authentication with JWT" --agent claude --apply

# Multi-file autonomous proposal on an isolated agent/<TASK> VCS lane (merged only on approve)
siltpm delegate T1 --lane --files alpha.go,beta.go --with-context

# Pick a specific adapter
siltpm delegate T1 --agent agy --with-context
siltpm delegate T1 --agent opencode
siltpm delegate T1 --agent codex

# Review, verify, approve (or reject / cancel)
siltpm review T1
siltpm verify T1
siltpm approve T1
siltpm reject T1
siltpm cancel T1
```

Safety rules:
- Input files must be regular, non-hidden, non-symlink UTF-8 files up to `64 KiB`. Never select secrets.
- `--check` matches a trimmed exact string, or a Go regular expression when prefixed with `regex:`.
- Before approval, the source file stays untouched and dependent tasks remain blocked.
- `siltpm approve` re-verifies the source file's SHA-256 digest and atomically replaces it inside the SQLite revision transaction.
- `siltpm cancel` invalidates the run so any late result is discarded.

## Parallel runs

Run independent ready tasks concurrently (1–8 workers, up to 32 tasks):

```powershell
siltpm run T1 T2 --agent claude --jobs 2 --timeout 3m
siltpm agents    # list latest 50 runs
```

If one task fails, other independent results are still saved for review. On team-linked projects, batch size must fit within `--jobs` so remote leases do not expire while queued, and leases are released automatically if dispatch fails.

## Task claims (leases)

Prevent two workers from taking the same task:

```powershell
siltpm claim T1 --worker alice --ttl 15m    # returns a claim token
siltpm --claim-token TOKEN start T1
siltpm --claim-token TOKEN claim T1 --ttl 15m   # renew
siltpm --claim-token TOKEN unclaim T1
```

On team-linked projects, claims are coordinated with `siltpmd` so two machines cannot claim the same task simultaneously.

## Local MCP stdio bridge

Expose a single Silt project to any MCP client (read-only by default):

```powershell
# Read-only: siltpm_status, siltpm_next, siltpm_context
siltpm -p Portfolio mcp serve

# Write mode: adds siltpm_claim, siltpm_checkpoint, siltpm_handoff, siltpm_submit
siltpm -p Portfolio mcp serve --allow-write
```

Submissions via `siltpm_submit` enter the `review` state and still require local verification and approval. The MCP server never exposes shell execution, credentials, other projects, or self-approval.

## Multi-project orchestration & autonomy policy

Configure per-project limits and dispatch ready tasks in dependency order across one or more projects:

```sh
siltpm policy --mode review --agent claude --jobs 2 --attempts 3 --timeout 3m
siltpm policy --route T2=codex              # override adapter for a single task
siltpm orchestrate --budget 8               # preview single-project dispatch
siltpm orchestrate --apply --budget 8       # execute & recover expired runs
siltpm orchestrate --portfolio --budget 8 --apply   # cross-project under one shared budget
```

`review` (default) always requires human approval. `checked` auto-approves only text results that pass a required task check — file and lane proposals always require explicit review.

## Fail-closed Docker sandbox

For isolated command execution against a clean copy of a local Git repository:

```sh
siltpm sandbox status
siltpm sandbox run --image golang:1.27-alpine -- go test ./...
```

Guarantees:
- Clones a **clean** local Git tree into a disposable temp directory (refuses dirty working trees).
- Runs with `--rm`, `--network=none`, `--read-only`, `--cap-drop=ALL`, `--security-opt=no-new-privileges`, `--pids-limit=256`, `--memory=512m`, `--cpus=1`, and `--tmpfs=/tmp:rw,noexec,nosuid,size=64m`.
- Mounts only the disposable copy at `/work:rw` — never host home, credentials, original checkout, or the Docker socket.
- Returns stdout, stderr, and a reviewable diff patch.
- **Fails closed** with exit `6` whenever the Docker CLI or daemon is unavailable.

## Project budgets

```sh
siltpm orchestrate --portfolio --budget 8 --per-project 3
siltpm orchestrate --portfolio --budget 8 --per-project 3 --apply
```

The first command previews eligible work. The second starts at most eight attempts in total and three per project. Each project gets up to its configured worker count in a round. Unused capacity may remain when all projects reach their limits. Retries count as starts. Existing run recovery and review do not spend a new attempt. Only projects locked at the start can receive work in that invocation.
