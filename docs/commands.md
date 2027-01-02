# Commands Reference

## Synopsis

```text
siltpm [-p PROJECT] [--json] [--no-input] [--claim-token TOKEN] <command> [args...] [flags]
```

Machine-readable contract for AI agents: see [AGENTS.md](../AGENTS.md) and [llms.txt](../llms.txt).

## Global flags

| Flag | Description |
| --- | --- |
| `-p, --project NAME_OR_UUID` | Select a project explicitly (default: nearest linked folder) |
| `--json` | Emit a single versioned JSON envelope (`{"schema":1,"ok":true,"data":...}` or error) |
| `--no-input` | Non-interactive mode (default) |
| `--claim-token TOKEN` | Lease token required when mutating a claimed task |
| `-h, --help` | Command help |

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `2` | Invalid request, flag, or local error |
| `3` | Missing project, task, revision, snapshot, or template |
| `4` | Conflict, stale revision, active claim, or merge conflict |
| `5` | Permission denied or explicit approval (`--yes`) required |
| `6` | External provider, Docker sandbox, or sync server unavailable |
| `7` | Required check failed, batch errors, or `fsck` integrity failure |

---

## Dashboard & projects

| Command | Description |
| --- | --- |
| `siltpm` | Cross-project dashboard: today's due/overdue work, habits, timers, blockers, 14-day inactivity, progress bars, and weekly completion totals |
| `siltpm list` | List all projects including archived and completed |
| `siltpm init [NAME]` | Create and link a new project to the current directory (writes `.siltpm/project.json`) |
| `siltpm project create NAME` | Create a folderless project (courses, goals, personal tracking) |
| `siltpm -p NAME link` | Relink a moved directory to an existing project |
| `siltpm plan \| pause \| complete \| archive \| reopen` | Transition project lifecycle state |
| `siltpm priority high\|normal\|low` | Set project priority |

## Tasks, dependencies & progress

| Command | Description |
| --- | --- |
| `siltpm add TITLE [flags]` | Add a task (`--parent`, `--after T1,T2`, `--tag`, `--assignee`, `--hours`, `--sprint`, `--weight`, `--priority`, `--due YYYY-MM-DD`, `--milestone`, `--check`) |
| `siltpm edit TASK [flags]` | Update task fields (`--title`, `--due`, `--priority`, `--weight`, `--assignee -`, `--hours`, `--sprint`, `--milestone`, `--tag`, `--parent -`, `--after -`, `--check`) |
| `siltpm start TASK` | Mark a ready task active |
| `siltpm done TASK` | Complete a task with no required check |
| `siltpm undo TASK` | Reopen a completed task (rejects if downstream tasks are already done) |
| `siltpm block TASK REASON` | Manually block a task with a reason |
| `siltpm unblock TASK` | Remove a manual block |
| `siltpm depend TASK PREREQ` | Add a prerequisite (cycle detection enforced across nesting + deps) |
| `siltpm assign TASK PERSON` | Assign a task (`-` to clear) |
| `siltpm remove TASK --yes` | Soft-delete a task (keeps tombstone for safe team sync; rejects if subtasks or dependents exist) |
| `siltpm plan-ai OBJECTIVE [--agent A] [--apply]` | Convert an objective into a validated task graph (preview unless `--apply`) |
| `siltpm status [--tag T] [--state S]` | Project task list and progress |
| `siltpm resume` | Status + latest project memory + recent events + next task |
| `siltpm next` | Single highest-priority actionable task |
| `siltpm search QUERY [--tag T] [--state S]` | Search tasks by title, ID, or tag |
| `siltpm log [NOTE]` | Show latest 100 audit events or append a note |

### Progress calculation

Weights are relative to siblings (default `1`). Completing leaf tasks rolls up to parents automatically. Cycles are rejected.

```powershell
siltpm progress --mode tasks
siltpm progress --mode milestones
siltpm progress --mode numeric --current 4 --target 12 --unit chapters
siltpm progress --mode manual --manual 60
siltpm progress --mode tasks --set 75   # display override (never unlocks deps)
siltpm progress reset                   # clear override
```

## Smart views & urgency

| Command | Description |
| --- | --- |
| `siltpm ready [--tag TAG]` | Unblocked, unclaimed actionable leaves ranked by urgency score |
| `siltpm board [--tag TAG]` | Terminal Kanban board (`READY`, `ACTIVE`, `REVIEW`, `BLOCKED`, `DONE`) |
| `siltpm graph` | Task hierarchy and dependency tree (`<-` upstream, `->` downstream) |
| `siltpm chart [--days 14]` | Daily completion bar chart (1–90 days) and remaining leaves |
| `siltpm tui` | Interactive full-screen terminal UI (`j/k`, `tab`/`h`/`l`/`1-5`, `s` start, `d` done, `u` reopen, `r` refresh, `q` quit) |
| `siltpm watch [--auto-sync]` | Stream live `siltpmd` SSE revision events in the terminal |

Urgency weights: overdue (`+6`), due today (`+5`), due ≤3d (`+3`), due ≤7d (`+1.5`), high priority (`+4`), low priority (`-1`), failed check (`+3.5`), active (`+3`), milestone (`+2`), unblocking downstream tasks (`+2.5` each, capped at 4).

## Project op-log & time travel

Every mutation to a project atomically stores a revision snapshot in SQLite:

| Command | Description |
| --- | --- |
| `siltpm ops [--limit 25]` | List project revisions (`r1`, `r2`, ...) with timestamps and task counts |
| `siltpm diff REV_FROM [REV_TO]` | Show tasks added, removed, or modified between two revisions |
| `siltpm rollback [REV]` | Transactionally restore an earlier revision (defaults to previous). Appends a new revision so rollbacks are undoable. |

## Memory, handoffs & context

Record structured entries linked to the project or a task (`--task T1`, `--next "Follow-up"`, `--private`, `--limit 20`):

- Entry kinds: `goal`, `note`, `decide`, `resource`, `checkpoint`, `handoff`, `journal` (always private), `release`, `comment`
- `siltpm recall [QUERY] [--kind KIND] [--task T1] [--private]` — search project memory
- `siltpm context [TASK] [--budget 1500]` — token-budgeted agent handoff brief (4 bytes/token estimate; preserves mandatory facts or returns an error)

## Portable exports, JSONL & backups

| Command | Description |
| --- | --- |
| `siltpm export [--out FILE]` | Preview or export a portable JSON snapshot (excludes private entries, journals, local paths, commands, repos, sessions, routines, active runs) |
| `siltpm import FILE [--yes]` | Preview and idempotently import a snapshot JSON |
| `siltpm jsonl export [--out FILE]` | Write deterministic UID-sorted JSONL (default `.siltpm/tasks.jsonl`) for clean Git diffs |
| `siltpm jsonl import [FILE] [--yes]` | Preview and idempotently import a JSONL file |
| `siltpm backup FILE` | Consistent `VACUUM INTO` backup of all local projects |
| `siltpm restore FILE --yes` | Verify integrity/schema, save safety copy `before-restore-<uuid>.db`, and restore |

## Reusable templates

| Command | Description |
| --- | --- |
| `siltpm template save NAME` | Save current project's task graph (deps, parents, weights, priorities, tags, milestones, checks) |
| `siltpm template list` | List saved templates |
| `siltpm template apply NAME [--dry-run]` | Append template tasks with automatically remapped parent/dependency IDs |
| `siltpm template remove NAME` | Delete a saved template |

## Daily tracking

| Command | Description |
| --- | --- |
| `siltpm habit add TITLE --every daily\|weekdays\|weekly` | Create a habit |
| `siltpm habit check\|undo\|pause\|resume ID` | Manage habit state |
| `siltpm repeat add TITLE --every daily\|weekdays\|weekly` | Create a recurring task (materializes today only; never builds backlog) |
| `siltpm time start TASK \| status \| stop` | Persistent time tracker across restarts |
| `siltpm focus TASK [--for 25m] \| status \| stop` | Capped focus session timer |
| `siltpm report [--days 7]` | Summary of completed tasks, milestones, habits, focus sessions, and human tracked time |

## Git metadata & local commands

| Command | Description |
| --- | --- |
| `siltpm repo` | Read branch, HEAD commit, and change count for linked repos |
| `siltpm repo add NAME PATH` | Link an additional Git repository root |
| `siltpm repo attach TASK REV [--repo NAME]` | Link a verified commit SHA as a task resource |
| `siltpm repo remove NAME` | Unlink an extra repository |
| `siltpm git clone URL [DIR] [--branch B]` | Clone a Git repo, link a Silt project, and save the initial snapshot |
| `siltpm git fetch\|pull\|push\|sync [--remote R]` | Fast-forward-safe Git sync with automatic pre- and post-update safety snapshots |
| `siltpm command add NAME -- PROGRAM [ARGS...]` | Register a local-only shortcut command (never exported or synced) |
| `siltpm command run NAME [--yes] [--timeout 5m]` | Preview command; requires `--yes` to execute on host |
| `siltpm command remove NAME` | Delete a shortcut |

## Diagnostics & shell completion

- `siltpm doctor` — check SQLite integrity, pending outbox, installed adapters, `git`, and Docker sandbox readiness.
- `siltpm delegate TASK --lane [--files ...]` — run an agent proposal in an isolated `agent/TASK` VCS lane and merge via 3-way LCA on `approve`.
- `siltpm snap log [--all] [--branch B] [--task T]` — list lane ancestry by default (or every immutable object with `--all`).
- `siltpm snap branch -d|-D LANE` — delete a merged lane ref (`-D` forces unmerged delete).
- `siltpm snap pull REMOTE [LANE] --sparse P1,P2 | --full` / `siltpm snap sparse` — selective blob fetch and checkout.
- `siltpm snap remote diff REMOTE FROM TO [--prefix P]` — server-side diff on `siltpmd` without downloading blobs.
- `siltpm snap git-status` / `siltpm snap from-git [REF] [--task T]` — inspect colocated Git alignment or import a Git commit tree (with POSIX modes).
- `siltpm completion powershell|bash|zsh|fish` — generate shell completion scripts (does not open SQLite).
- `siltpm --version` — print build version.

## Bundles, history replay & tags

| Command | Description |
| --- | --- |
| `siltpm bundle create FILE [--passphrase-env E \| --passphrase-file F]` | Write a portable private ZIP (optionally AES-256-GCM encrypted) with PM DB records, private memory, working files, snapshots, and tags outside the checkout |
| `siltpm bundle restore FILE DIRECTORY --yes [--passphrase-env E \| --passphrase-file F]` | Verify and restore a trusted bundle into a new directory and database |
| `siltpm snap tag [NAME] [-m MSG] [-d]` | Create, list, inspect, or delete lightweight and annotated snapshot tags |
| `siltpm snap recover [--yes]` | Inspect or roll back an interrupted multi-file Silt checkout |
| `siltpm snap stash [push\|list\|apply\|pop\|drop]` | Save and restore working tree edits on a local stack |
| `siltpm snap cherry-pick\|revert\|rebase REF` | Replay, history-preserving revert, or rebase snapshot changes on a clean lane |
| `siltpm snap abort` | Restore the pre-merge snapshot and clear pending merge state |
| `siltpm snap blame FILE [REF]` | Show first-parent line origins for a file |
| `siltpm snap bisect GOOD BAD \| start\|good\|bad\|status\|reset\|run` | Stateless midpoint lookup, stateful interactive bisect, or automated `bisect run --good G --bad B -- CMD` |
| `siltpm snap show [REF] [--patch]` | Show full 64-hex Merkle ID, `tree_hash`, metadata, changed files, and optional unified diff |
| `siltpm snap undo [--hard]` | Undo the latest snapshot on the current lane (soft keeps edits; `--hard` restores tree) |
| `siltpm snap archive [REF] --out FILE` | Export any snapshot, tag, or lane to a clean `.zip` or `.tar.gz` archive (preserves `+x` modes) |
| `siltpm snap grep PATTERN [REF] [-i]` | Search text across any snapshot, tag, or lane without checking it out (skips binaries) |
| `siltpm snap status [-s\|--short]` | Compare working tree against lane tip (`-s` emits compact `A/M/D path` lines) |
| `siltpm git tag-push\|tag-import NAME [--yes]` | Mirror a verified Silt release tag to or from Git |

## Releases, portfolio & orchestration

| Command | Description |
| --- | --- |
| `siltpm version` / `siltpm version bump major\|minor\|patch [--apply]` | Show highest reachable semver tag or preview/draft a bump |
| `siltpm changelog [--since REF] [--to REF]` | Build release notes from reachable snapshots, linked tasks, and agents |
| `siltpm release create\|preview\|show\|approve\|publish\|withdraw\|rollback VERSION` | Full release lifecycle (first publish note: add `/.siltpm/` to `.gitignore` and snapshot before creating/approving a release so `snap publish` preserves the exact approved tree) |
| `siltpm release manifest VERSION [--asset FILE...] [--out FILE]` | Generate deterministic SHA-256 checksum manifest for a release |
| `siltpm release github VERSION [--asset FILE...] [--draft] [--dry-run] [--yes]` | Opt-in GitHub release creation via `gh` CLI (requires `--yes`) |
| `siltpm release git-tag VERSION [--sign]` | Create a local Git tag referencing a published Silt release |
| `siltpm depends-on TASK PROJECT PREREQUISITE [--remove]` | Link a cross-project dependency by stable UID (cycle-checked across DB) |
| `siltpm portfolio [--capacity 40] [--sprint S]` | Critical path, workload, capacity overages, unestimated and blocked work across active projects |
| `siltpm inbox PERSON [--kind FILTER] [--sprint NAME] [--unread] [--mark-read]` | Open assignments and shared `@mentions` across active projects |
| `siltpm policy [--mode paused\|review\|checked] [--jobs N] [--attempts N] [--timeout D] [--route TASK=AGENT]` | Set per-project autonomy, worker limits, attempt budget, and task routing |
| `siltpm orchestrate [TASK...] [--portfolio --per-project N] [--apply] [--budget N] [--with-context]` | Preview or dispatch ready tasks in dependency order (single project or cross-project `--portfolio` under one shared run budget) |

## GitHub bridge (Issues, PRs, comments & Actions CI/CD)

Requires the `gh` CLI on `PATH` (exits `6` if unavailable; mutating commands require `--yes` or exit `5`):

| Command | Description |
| --- | --- |
| `siltpm gh status` | Linked GitHub repo, open PRs, and latest Actions CI runs in one view |
| `siltpm gh runs [--limit 10]` | List recent GitHub Actions CI/CD workflow runs |
| `siltpm gh issues [--state open\|closed\|all] [--label L] [--limit 30] [--import]` | List GitHub issues; `--import` syncs them into Silt tasks idempotently (tagged `gh:#N`, closed issues become `done`) |
| `siltpm gh issue create TITLE [--body B] [--label L] --yes` | Create a GitHub issue |
| `siltpm gh comment NUMBER BODY --yes` | Post a comment on a GitHub issue or pull request |
| `siltpm gh pr list` | List open pull requests with review decision |
| `siltpm gh pr view [NUMBER]` | Inspect pull request metadata, comments, and CI rollup |
| `siltpm gh pr checks [NUMBER]` | Verify CI/CD checks on a PR (exits `7` if any check failed, cancelled, timed out, or requires action) |
| `siltpm gh pr create --title T [--body B] [--base BR] [--draft] --yes` | Open a GitHub pull request |
| `siltpm gh pr review [NUMBER] --approve\|--request-changes [--body B] --yes` | Submit a PR review |
| `siltpm gh pr merge [NUMBER] --squash\|--merge\|--rebase [--delete-branch] --yes` | Merge a PR |
| `siltpm gh pr checkout NUMBER` / `pr diff [NUMBER]` | Check out a PR locally or view its unified diff |
| `siltpm gh issue close\|reopen\|edit NUMBER [flags] --yes` | Close, reopen, or edit a GitHub issue |
| `siltpm gh run watch [ID]` / `run log-failed [ID]` / `run rerun ID --yes` | Watch runs, inspect failing step logs, or rerun workflows |
| `siltpm gh workflow run WORKFLOW [--ref BR] [--field k=v] --yes` | Trigger a `workflow_dispatch` run |
| `siltpm gh gist list\|view\|create [--public] --yes` | Manage GitHub gists |
| `siltpm gh repo view\|create\|fork [--public] --yes` | Inspect, create, or fork repositories |
| `siltpm gh codespace list` | List Codespaces |
| `siltpm gh secret\|variable list\|set NAME --value-env E\|delete NAME --yes` | Manage Actions secrets and variables (values read from env) |
| `siltpm webhook ingest EVENT FILE` / `webhook listen --addr A --secret-env E` | Process HMAC-SHA256 verified GitHub webhooks (`issues`, `pull_request`, `workflow_run`) |

## Advanced snapshot storage & workspace tools

| Command | Description |
| --- | --- |
| `siltpm snap pack [--verify] [--prune]` | Pack loose blobs into an `SLPK2` rolling-delta packfile with SHA-256 index (`--prune` deletes redundant loose objects after verification) |
| `siltpm snap worktree add PATH [BRANCH]` / `list` / `remove PATH --yes` | Run multiple working checkouts sharing one `.siltpm/vcs` store |
| `siltpm snap rebase-i BASE --plan "pick\|reword\|squash\|drop ID ..."` | Scriptable rebase planner for humans and agents |
| `siltpm snap reflog [--limit 30]` | Inspect `HEAD@{n}` operation history |
| `siltpm snap renames [FROM] [TO] [--min-similarity 50]` | Detect exact and fuzzy file renames |
| `siltpm snap blame-follow FILE [REF]` | Line attribution across renames and merge parents |
| `siltpm snap keygen [--name N] [--out-dir D] [--force]` | Generate a built-in Ed25519 signing keypair in `SILTPM_HOME/keys/` (no GPG or SSH needed) |
| `siltpm snap sign [REF] [--key PATH \| --ssh \| --gpg]` / `verify [REF] [--pub KEY_OR_FILE]` | Detached built-in Ed25519 (default), GPG, or SSH snapshot signing and verification |
| `siltpm snap clean [--yes]` / `mv SRC DST` / `rm PATH --yes` | Workspace cleanup and file helpers |
| `siltpm snap format-patch FROM..TO --out-dir DIR` / `am PATCH... [--git-apply]` | Export numbered patch series and apply them in pure Go (`--git-apply` optional) |
| `siltpm snap attributes PATH` | Explain active `.siltpmattributes` rules (`text`/`binary`, `eol`, `exec`, `merge`) for a path |
| `siltpm snap clone SOURCE [DEST] [--branch B] [--name N] [--project NAME_OR_UUID] [--sparse P1,P2]` | Staged clone from a local Silt store or authenticated `https://` `siltpmd` remote by name or UUID (no Git required) |
| `siltpm snap ls-remote [REMOTE]` | List lane refs and snapshot tips on a directory or authenticated `https://` `siltpmd` remote (no Git required) |
| `siltpm snap subproject add\|status\|update\|remove` | Manage native pinned Silt subprojects without `.gitmodules` or Git (dirty-checked; `--yes` on writes) |
| `siltpm snap publish MESSAGE [--native --remote R] [--dry-run]` | Publish a milestone natively to a Silt remote (`--native`, no Git) or via the default Git bridge |
| `siltpm snap submodule status` / `add URL PATH --yes` / `update --yes` | Inspect, register, or update optional `.gitmodules` pinned submodules |
| `siltpm snap lfs track PATTERN` / `list` / `status` / `push --remote STORE` / `pull HASH --remote STORE` | Track and sync large binary assets by SHA-256 pointer |
| `siltpm snap git-export [REF]` / `git-object SHA` | Export snapshots to Git objects or read loose `.git/objects` directly in Go |
| `siltpm snap commit-graph write\|status` | Build or inspect the topological reachability cache |
| `siltpm snap hooks init\|list\|enable --yes\|disable` | Opt-in local lifecycle hooks (`pre-save`, `post-save`, `pre-publish`) |
| `siltpm snap watch [--interval 500ms] [--auto-save]` | Watch workspace changes live with optional auto-snapshot |
| `siltpm snap pull REMOTE [LANE] --depth N` | Shallow pull latest `N` reachable snapshots (recorded in `shallow.json` for `fsck`) |
| `siltpm snap fsmonitor enable\|disable\|status` | Directory-mtime cache for large workspaces |

## Sprints, fields, docs, automation & web dashboard

| Command | Description |
| --- | --- |
| `siltpm sprint create\|list\|start\|close\|burndown [NAME]` | Persistent sprints with dates, goals, burndown, and rolling velocity |
| `siltpm field add NAME --type text\|number\|enum [--options ...]` / `list` / `set TASK F V` | Custom typed fields on tasks |
| `siltpm workflow set STATUS...` / `show` / `move TASK STATUS` | Custom workflow status names mapped onto task lifecycle |
| `siltpm automation add NAME --on EVENT --do ACTION [--target TASK]` / `list` / `test EVENT` | Event-driven automation rules (`ci.failed`, `pr.merged`, `task.done`, `task.blocked`) |
| `siltpm notify send MSG [--webhook-env ENV]` / `list` | Local notification log and optional Slack/Discord/JSON webhook delivery |
| `siltpm sla set TASK --hours N` / `check` | SLA targets and overdue breach checks |
| `siltpm attach add TASK FILE` / `list TASK` / `get TASK ID --out F` | SHA-256 deduplicated task attachments |
| `siltpm doc create SLUG [--title T] [--body B \| --file F] [--task T1]` / `list` / `show` / `search Q` | Markdown docs and specs linked to tasks |
| `siltpm view save NAME [filters]` / `list` / `run NAME` | Saved reusable task filters |
| `siltpm billing rate PERSON RATE` / `export [--format json\|csv] [--out F]` | Hourly billing rates and CSV/JSON export |
| `siltpm level [--capacity 40] [--apply]` | Balance overloaded assignees across active projects |
| `siltpm serve [--addr 127.0.0.1:8787] [--token-env ENV] [--role owner\|editor\|viewer]` | Embedded local web dashboard with optional Bearer token and role gating |

## Workflow examples

These examples require Silt v0.1.3 or later.

| Command | Purpose |
| --- | --- |
| `siltpm inbox PERSON --kind mentions --unread --mark-read` | Display and acknowledge matching mentions on this device |
| `siltpm inbox PERSON --sprint NAME --kind blocked` | List blocked assignments and reasons |
| `siltpm orchestrate --portfolio --budget 8 --per-project 3 --apply` | Limit new attempts across projects and within each project |
| `siltpm snap lfs push --remote URL --token-env SILTPM_TOKEN` | Send tracked files to an HTTPS store |
| `siltpm snap lfs pull HASH --remote URL --token-env SILTPM_TOKEN --out FILE` | Verify a download before writing a new file |
