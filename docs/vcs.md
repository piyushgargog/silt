# Agent-Native Snapshot VCS (`siltpm snap`)

Silt includes a content-addressed snapshot VCS stored inside `.siltpm/vcs/`. It is designed for AI coding agents and rapid iteration:

- **Zero staging area** — snapshot directly without `git add`.
- **Non-destructive by design** — lane switches and restores always capture a safety snapshot first.
- **Task & agent lineage** — every snapshot can record the linked Silt task ID (`T1`) and actor (`claude`, `codex`, `agy`, `opencode`, `human`).
- **Works with or without Git** — use it standalone on any folder, or co-located with Git to keep trial-and-error agent edits out of your Git history.

## Storage layout

```text
.siltpm/vcs/
├── HEAD              # active lane name (default: main)
├── operation.lock    # OS lock released on process exit
├── checkout.json     # present during checkout or pending recovery
├── tags.json         # tag names, snapshot IDs and optional annotations
├── oplog.jsonl       # append-only log of save/branch/switch/merge/restore/amend/squash/push/pull/gc
├── remotes.json      # directory/shared-drive remote mappings
├── objects/ab/cdef…  # gzip-compressed blobs addressed by uncompressed SHA-256 (up to 50 MiB)
├── packs/            # SLPK3 delta+solid zlib packs with compact binary SLIX3 indexes
├── sigs/             # detached GPG / SSH snapshot signatures (synced across directory remotes)
├── lfs/              # SHA-256 verified large binary asset cache
├── shallow.json      # shallow pull boundary IDs honored by fsck
├── commit-graph.json # precomputed topological height & parent cache
├── worktrees.json    # linked worktree registry (worktree.json inside linked dir redirects here)
├── snapshots/s….json # immutable DAG commit objects (parents, tree, tree_hash, POSIX modes, task, agent, msg)
└── refs/<lane>       # current tip snapshot ID per lane (supports slashes like agent/T1)
```

All object, snapshot, ref, and file restore writes go through temp-file + `fsync` + atomic `os.Rename`. Legacy uncompressed blobs are still read transparently.

## Ignore rules

Built-in exclusions (always skipped):
- `.git/`, `.siltpm/`, `.silt/`
- `*.db`, `*.db-shm`, `*.db-wal` (so live SQLite databases are never overwritten by a restore)

Additionally, Silt loads **nested `.gitignore` and `.siltpmignore`** files in every directory (scoped relative to the directory containing the file), supporting `#` comments, `!` negation, trailing `/` directory patterns, leading `/` anchored paths, and globs.

## Core workflow

```powershell
# Save a snapshot linked to task T1 (also records a T1 checkpoint)
siltpm snap save "baseline auth" --task T1 --agent human

# Create an isolated lane for an agent attempt
siltpm snap branch agent/T1

# Inspect status and real LCS unified diff
siltpm snap status
siltpm snap diff

# Export a Git-compatible patch (usable with `git apply`)
siltpm snap patch --out attempt.patch

# Switch back safely (dirty state is auto-saved first)
siltpm snap switch main

# Merge a finished lane back with 3-way LCA merge
siltpm snap merge agent/T1 --agent claude
```

### Automatic safety snapshots

Whenever a project has a linked directory, Silt automatically captures recovery snapshots during:
- `siltpm delegate` (`before delegate T1`)
- `siltpm approve` (`before approve T1` and `approved T1`)

Find them anytime with `siltpm snap log --task T1`. By default `siltpm snap log` walks the current lane's DAG ancestry (so pre-`amend` and pre-`squash` snapshots stay out of your way); pass `--all` to inspect every immutable snapshot object in the store.

## Snapshot tags

```powershell
siltpm snap tag v1.0.0 -m "First release"
siltpm snap tag candidate agent/T1
siltpm snap tag --list --json
siltpm snap diff v1.0.0 candidate
siltpm snap patch v1.0.0 candidate --out changes.patch
siltpm snap restore v1.0.0 --yes
siltpm snap push origin --tags
siltpm snap pull origin --tags
siltpm snap tag -d candidate
```

The default target is the last saved snapshot on the active lane. Unsaved
edits are excluded. An explicit target can be a snapshot ID, lane or tag.
Amending or squashing a lane leaves existing tags pinned to their original
snapshots. Use `-f` to replace a local tag. Deleting a local tag keeps history.

With `--tags`, only tags and their history are exchanged. The command leaves
lane tips and the checkout unchanged. Repeated transfers skip identical tags.
Incompatible definitions fail with exit code 4. Deletions stay local, so
pulling tags again can restore a tag that still exists on the remote.
HTTPS requires an updated `siltpmd`. Silt tags do not publish Git tags
or trigger GitHub Releases.

## History shaping (big milestone style)

```powershell
# Update current lane tip in place (auto-rebases descendant lanes)
siltpm snap amend "refined auth handler"

# Collapse the last 4 linear snapshots into one milestone (auto-rebases descendant lanes)
siltpm snap squash 4 "Implement auth flow"

# Delete a merged lane (or -D to force delete an unmerged lane)
siltpm snap branch -d agent/T1

# Bridge directly into one clean Git commit with a Silt-Snapshot trailer
siltpm snap to-git "Implement auth flow"

# One command: snapshot + auto-ignore .siltpm/ + commit + push to GitHub
siltpm snap publish "Implement auth flow"
siltpm snap publish "Implement auth flow" --dry-run
siltpm snap to-git "Implement auth flow" --push
```

Pass `--no-add` to `siltpm snap to-git` or `siltpm snap publish` if you want to commit only already-staged Git changes. `publish` also ensures `/.siltpm/` is listed in `.gitignore` so local VCS objects never leak to GitHub.

## Conflicts & safe restore

- On overlapping edits during `siltpm snap merge <lane>`, Silt writes standard conflict markers (`<<<<<<< ours` / `=======` / `>>>>>>> theirs`) and exits with code `4`. Resolve the markers and run `siltpm snap save`.
- Binary and modify-vs-delete conflicts are reported explicitly without silently dropping data.
- `siltpm snap restore SNAP_ID --yes` restores the full tree (always saving a safety snapshot first).
- `siltpm snap restore SNAP_ID --file path/to/file --yes` restores only the selected file(s).

## Remotes, sparse pull & server-side diff

Use any local path, shared drive, or self-hosted HTTPS `siltpmd` server as an incremental remote:

```powershell
siltpm snap remote add origin D:\Backups\silt-vcs
# Or sync directly against a self-hosted HTTPS siltpmd server:
siltpm snap remote add origin https://silt.example.org
siltpm snap remote list
siltpm snap push origin main
siltpm snap pull origin main

# Sparse pull (fetch and materialize only matching path prefixes)
siltpm snap pull origin main --sparse src/auth/,docs/
siltpm snap sparse                  # show active sparse prefixes
siltpm snap pull origin main --full # clear sparse filter and fetch full tree

# Server-side diff on siltpmd (zero blob downloads)
siltpm snap remote diff origin s1234567890 sabcdef1234 --prefix src/
```

Both `push` and `pull` transfer only missing snapshots/blobs, verify uncompressed SHA-256 digests on upload and download, and enforce fast-forward checks (non-fast-forward updates fail with exit `4` unless `--force` is passed). Pass `--no-apply` to `pull` to fetch without modifying working tree files.

## Storage packing, worktrees, hooks & large assets

```powershell
# Delta + solid zlib pack (SLPK3 / SLIX3) — skips automatically if loose objects are smaller
siltpm snap pack --verify --prune
siltpm snap pack --verify --prune --force

# Multiple working checkouts sharing one .siltpm/vcs object store
siltpm snap worktree add ../wt-feat feat/wt
siltpm snap worktree list
siltpm snap worktree remove ../wt-feat --yes

# Shallow pull (latest N snapshots; recorded in shallow.json so fsck stays green)
siltpm snap pull origin main --depth 1

# Opt-in hooks (trust + script SHA-256 digests stored outside repo in SILTPM_HOME/trusted-hooks.json)
# A cloned .siltpm/hooks/enabled marker is ignored; editing a trusted hook invalidates trust.
siltpm snap hooks init
siltpm snap hooks enable --yes
siltpm snap hooks list | disable

# Live watcher, topological cache, signing & LFS
siltpm snap watch [--interval 500ms] [--auto-save]
siltpm snap commit-graph write | status
siltpm snap sign [REF] [--ssh --key PATH]
siltpm snap verify [REF]
siltpm snap lfs track "*.bin"
siltpm snap lfs push --remote D:\lfs-store
siltpm snap lfs pull <sha256> --remote D:\lfs-store
siltpm snap git-export [REF]      # materialize native Git commit object
siltpm snap git-object <sha1>     # pure-Go zlib loose object reader
```

For verified HTTPS asset transfers and ignore rules, see [team storage](team-sync.md#large-file-storage).

## Integrity & cleanup

```powershell
siltpm snap fsck             # verify every snapshot parent link and blob SHA-256
siltpm snap gc --dry-run     # preview unreferenced orphan blobs (locked)
siltpm snap gc               # delete unreferenced orphan blobs (locked)
siltpm snap oplog            # inspect all VCS operations
```

## Co-located workflow with Git

For public repos and team collaboration, run **Silt VCS and Git side by side**:

1. Inspect alignment with `siltpm snap git-status` or import any Git commit (with POSIX modes) into Silt using `siltpm snap from-git [REF] [--task T1]`.
2. Use `siltpm` + `siltpm snap` for tasks, agent lanes (`delegate T1 --lane`), rapid experiments, and instant undo.
3. When a milestone is ready and tests pass, run `siltpm snap publish "Milestone message"` (or `snap to-git` / `snap patch`).
