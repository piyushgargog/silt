# Commands Reference

All commands support global flags:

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
| `siltpm add TITLE [flags]` | Add a task (`--parent`, `--after T1,T2`, `--tag`, `--weight`, `--priority`, `--due YYYY-MM-DD`, `--milestone`, `--check`) |
| `siltpm edit TASK [flags]` | Update task fields (`--title`, `--due`, `--priority`, `--weight`, `--milestone`, `--tag`, `--parent -`, `--after -`, `--check`) |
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
| `siltpm command add NAME -- PROGRAM [ARGS...]` | Register a local-only shortcut command (never exported or synced) |
| `siltpm command run NAME [--yes] [--timeout 5m]` | Preview command; requires `--yes` to execute on host |
| `siltpm command remove NAME` | Delete a shortcut |

## Diagnostics & shell completion

- `siltpm doctor` — check SQLite integrity, pending outbox, installed adapters, `git`, and Docker sandbox readiness.
- `siltpm delegate TASK --lane [--files ...]` — run an agent proposal in an isolated `agent/TASK` VCS lane and merge via 3-way LCA on `approve`.
- `siltpm snap log [--all] [--branch B] [--task T]` — list lane ancestry by default (or every immutable object with `--all`).
- `siltpm snap branch -d|-D LANE` — delete a merged lane ref (`-D` forces unmerged delete).
- `siltpm snap pull REMOTE [LANE] --sparse P1,P2 | --full` / `siltpm snap sparse` — Scion-style selective blob fetch & checkout.
- `siltpm snap remote diff REMOTE FROM TO [--prefix P]` — server-side diff on `siltpmd` without downloading blobs.
- `siltpm snap git-status` / `siltpm snap from-git [REF] [--task T]` — inspect colocated Git alignment or import a Git commit tree (with POSIX modes).
- `siltpm completion powershell|bash|zsh|fish` — generate shell completion scripts (does not open SQLite).
- `siltpm --version` — print build version.
