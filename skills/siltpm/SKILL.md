---
name: siltpm
description: Operate Silt (`siltpm`) — local-first project manager, agent-native snapshot VCS (`siltpm snap`), Git bridge, encrypted bundles, releases, and multi-agent orchestration. Use whenever managing tasks, taking/restoring/merging snapshots, running agent lanes, publishing clean milestone commits, cutting releases, or recovering interrupted checkouts in a Silt-linked repository.
---

# Silt (`siltpm`) Agent Skill

## Rules (Non-Negotiable)
1. Always invoke **`siltpm`** (never `silt`).
2. Always pass **`--json`** when consuming output. Parse the single JSON envelope (`schema: 1`, `ok: bool`, `data` or `error.code`/`error.message`).
3. Trust **exit codes**, not prose: `0` ok, `2` invalid input, `3` not found, `4` conflict/dirty/claim/merge, `5` needs `--yes` or denied, `6` external tool/server offline, `7` integrity/check/decrypt failure.
4. Never touch the user's real `%LOCALAPPDATA%\Silt\siltpm.db` during tests — always isolate with a temp `SILTPM_HOME`.
5. Never expose `journal` or `--private` entries in exports, commits, or shared sync.
6. Publish to GitHub **only as big milestone commits** via `siltpm snap publish "msg"` after tests pass. Never spam tiny commits.

## Fast Start Sequence
```sh
siltpm resume --json
siltpm context --budget 1500 --json
siltpm ready --json
siltpm snap status --json
```

## Common Workflows

### A. Execute a task safely with snapshot rollback
```sh
siltpm start T1 --json
siltpm snap save "before T1" --task T1 --agent claude --json
# ... make edits and run tests ...
siltpm snap diff --json
siltpm snap save "complete T1" --task T1 --agent claude --json
siltpm done T1 --json
```

### B. Isolate risky multi-file work in an agent lane
```sh
siltpm snap branch agent/T1
# ... edit multiple files ...
siltpm snap save "T1 attempt" --task T1 --agent claude --json
siltpm snap switch main
siltpm snap merge agent/T1 --agent claude --json
# On exit 4 conflict: resolve <<<<<<< / ======= / >>>>>>>, then `siltpm snap save` (or `siltpm snap abort`)
siltpm snap branch -d agent/T1
```

### C. Debug regressions automatically
```sh
siltpm snap bisect run --good v0.1.0 --bad main -- go test ./...
```

### D. Crash / checkout recovery
```sh
siltpm snap recover --json
siltpm snap recover --yes
siltpm snap fsck --json
```

### E. Publish a clean milestone (native or GitHub bridge)
```sh
# Native Silt remote (directory or HTTPS siltpmd, no Git required)
siltpm snap publish "Clear milestone summary" --native --remote origin --dry-run --json
siltpm snap publish "Clear milestone summary" --native --remote origin --json

# Optional GitHub bridge
siltpm snap publish "Clear milestone summary" --dry-run --json
siltpm snap publish "Clear milestone summary" --json
```

### E2. Native clone, attributes, signing, patches & pinned subprojects (no Git required)
```sh
siltpm snap attributes path/to/file --json
siltpm snap clone SOURCE DEST --branch main --project my-app --sparse docs/,src/ --json
siltpm snap ls-remote origin --json
siltpm snap keygen --json
siltpm snap sign --json
siltpm snap verify --pub "$SILTPM_HOME/keys/default.ed25519.pub" --json
siltpm snap am 0001-change.patch --json
siltpm snap subproject add SOURCE vendor/lib --yes --json
siltpm snap subproject status --json
siltpm snap subproject update vendor/lib --yes --json
```

### F. Cut a verified release
Ensure `/.siltpm/` is already in `.gitignore` and snapshotted *before* creating the release:
```sh
siltpm release create vX.Y.Z --json
siltpm release approve vX.Y.Z --json
siltpm snap publish "Prepare vX.Y.Z" --json
siltpm release publish vX.Y.Z --json
siltpm release manifest vX.Y.Z --asset dist/app.zip --out SHA256SUMS.txt --json
siltpm release git-tag vX.Y.Z --json
siltpm git tag-push vX.Y.Z --yes --json
```

### G. Encrypted portable backup
```sh
# Set passphrase in environment variable (never pass secrets as argv flags)
siltpm bundle create backup.silt.enc --passphrase-env SILT_BUNDLE_PW --json
siltpm bundle restore backup.silt.enc ./restored --yes --passphrase-env SILT_BUNDLE_PW --json
```

### H. Cross-project orchestration
```sh
siltpm portfolio --capacity 40 --json
siltpm policy --mode review --jobs 2 --attempts 3 --json
siltpm orchestrate --portfolio --budget 8 --per-project 3 --json          # preview
siltpm orchestrate --portfolio --budget 8 --per-project 3 --apply --json  # execute
```

## Full Documentation
Read [../../AGENTS.md](../../AGENTS.md) for invariants, [../../docs/commands.md](../../docs/commands.md) for every flag, [../../docs/vcs.md](../../docs/vcs.md) for VCS internals, and [../../docs/capability-audit.md](../../docs/capability-audit.md) for exact verified boundaries.
