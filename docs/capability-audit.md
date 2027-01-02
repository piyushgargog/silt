# Silt capability audit

Scope covers the local CLI, the terminal UI, the Silt snapshot store, and the self-hosted sync API (`siltpmd`). Updated for Silt v0.1.4. "Tested" means a named regression or integration test covers the stated behavior. "Partial" identifies where a supported workflow stops.

## Verdict

Silt provides a local-first AI-native PM + snapshot VCS + release lifecycle + cross-project portfolio orchestrator with verified crash recovery, encrypted portable bundles, native tags, Git bridge compatibility, and self-hosted team sync. The server is self-hosted. Large deployments need workload-specific testing.

## Version control

| Workflow | Evidence | Boundary |
| --- | --- | --- |
| Snapshot, compare, restore, merge | `TestAgentVCSLifecycle`, `TestVCSIgnoreMergeCompressionAndGC`, `TestCheckoutInterrupted`, `TestVCSStressMergeModesConflictAndStructuredPMMerge` | One working tree shared across lanes. POSIX `+x` modes preserved across `switch`, `merge`, and `restore --file`. Interrupted Silt checkouts roll back via journal (`snap recover`). |
| Branch safety & cleanup | `TestExistingBranchNeedsSwitch`, `TestVCSBranchDeleteAndGuards` | Creating an existing lane fails. `snap branch -d` deletes merged lanes; `-D` forces unmerged deletes. |
| Tags & history replay | `TestNativeTags`, `TestGitTagMirror`, `TestReplayStashMerge`, `TestVCSAutoRebaseOnAmendAndSquash`, `TestStatefulBisectAndRun`, `TestNativePatchApplyAndRollback`, `TestNativeEd25519KeygenSignVerify` | Lightweight/annotated Silt tags, directory & HTTPS exchange, `stash`, `cherry-pick`, `revert`, `rebase`, `rebase-i`, pure-Go `snap am` (optional `--git-apply`), 2-parent merge conflict recovery (`snap abort --yes`), `blame`, `blame-follow`, stateless & stateful `bisect` + automated `bisect run`. Built-in Ed25519 `snap keygen`/`sign`/`verify` (plus optional host `gpg`/SSH; synced across directory remotes; detached, not embedded in commit hash). |
| Git interoperability | `TestGitExchange`, `TestVCSGitPatchRoundTrip`, `TestGitSpecialEntries`, `TestVCSGitStatusAndFromGit` | `git clone/fetch/pull/push/sync` (fast-forward only), `snap from-git`, `snap to-git`, `snap publish`, symlinks (`120000`), submodule pins (`160000`). Separate `.siltpm/vcs/` and `.git/` stores. |
| Sparse sync & server diff | `TestVCSSparsePullAndTamperRejection`, `TestVCSServerStreamingAndDiff` | `--sparse` / `--full` pull, streaming SHA-256 verification on upload & download, server-side `GET .../diff` and `.../tree?prefix=`. No server-side merge/blame or virtualized FUSE filesystem. |
| Integrity & concurrency | `TestVCSStressTamperCorruptAndGC`, `TestVCSGCLockedConcurrency`, `TestMultiWriterAndLeaseContention` | Exclusive lock on mutating ops and `snap gc`; `fsck` exits `7` on bit-rot/missing parents. |

## Project management, releases & agents

| Workflow | Evidence | Boundary |
| --- | --- | --- |
| Task graph, progress, privacy | `TestPMStressHierarchyCyclesAndValidation`, `TestPMStressPrivacyBackupAndCorruption`, `TestPMStressJSONEnvelopeAndDailyTracking` | 6-level nesting, weighted rollup, cycle rejection, private journals excluded from shared exports/recall, schema-1 JSON envelope contract. |
| Releases & checksums | `TestReleaseCycle`, `TestGitTagMirror`, `TestReleaseManifestAndGitHubGuard` | Semver `version bump`, `changelog`, draft/approve/publish/withdraw/rollback, `release manifest` (SHA-256), opt-in `release github --yes` (`gh` CLI), `release git-tag --sign`. First publish requires `/.siltpm/` already in `.gitignore` and snapshotted before approval. |
| Portfolio & cross-project deps | `TestPortfolioCycleCapacity`, `TestPortfolioOrchestrationSharedBudget` | Stable-UID `depends-on` across projects (DB-wide cycle check), `portfolio` critical path & capacity overages, `inbox`. Sprint tracking and burndown reports are available. Reassignment remains manual. |
| Multi-agent orchestration | `TestOrchestrationResume`, `TestMultiFileLaneDelegateApprove`, `TestPortfolioOrchestrationSharedBudget` | Per-project `policy` (`paused`/`review`/`checked`, jobs, attempts, timeout, `--route`), restart-safe `orchestrate --apply --budget`, cross-project `orchestrate --portfolio` under one shared run budget. |
| Collaboration & contention | `TestTeamSync`, `TestMixedConflictChoices`, `TestMultiWriterAndLeaseContention` | Self-hosted `siltpmd` (OIDC/RBAC, SSE `watch`, shared leases, idempotent `/operations`, field-by-field conflict picking). Verified on SQLite and PostgreSQL 17. No managed cloud hosting. |
| Encrypted unified backup | `TestBundleFreshMachine`, `TestEncryptedBundleAndCorruptRollback` | `bundle create/restore` packs PM DB, private memory, working files, snapshots, and tags; optional AES-256-GCM encryption (`--passphrase-env` / `--passphrase-file`, PBKDF2-SHA256). Failed decrypt/tamper leaves zero partial directory or DB row. |

## Validation limits

Tests run with isolated temporary `SILTPM_HOME` directories. Cross-platform CI validates Windows, Ubuntu (`-race`), macOS (`-race`), and PostgreSQL 17 (`postgres-sync`). Native Windows symlink creation requires OS privilege; symlink tests run on Linux. `release github` creation is tested in guard/`--dry-run` mode only so CI never creates real GitHub releases.

## Silt v0.1.3 checks

| Area | Evidence | Remaining boundary |
| --- | --- | --- |
| Dispatch | `TestPortfolioRunCaps`, `BenchmarkDispatchAttempts` | Per-project and global attempt caps. A worker wave runs in one project at a time. Budget units count starts, independent of provider pricing. |
| Team inbox | `TestTeamInboxFilters` | Read state stays on the device. Shared comments require project sync. |
| Remote files | `TestVCSHTTPSRoundTrip`, `TestDeepStorageHooksAndSync` | Authenticated HTTPS and directory transfers, duplicate suppression, corrupted downloads, rejected viewer writes. No automatic transfer on snapshot save or resumable multipart transfers. |
| Hosting | Local HTTPS fixture with SQLite | Production disk quotas, proxy timeouts, OIDC setup and sustained multi-host load require deployment testing. |

## Native self-hosting checks

| Area | Evidence | Remaining boundary |
| --- | --- | --- |
| File rules & recovery | `TestNativeMilestone`, `TestNativeRulesWarmCacheBinaryDeleteAndManualMerge`, `TestNativeSparseCloneNestedIgnoreAndCheckoutRecovery` | Root `.siltpmattributes` (`text`/`binary`, `eol=lf/crlf/keep`, `exec=on/off`, `merge=manual/text`) and nested `.siltpmignore`. Warm-cache invalidation, binary patch suppression after rule removal, `merge=manual` guard across all sides, malformed rule rejection (`exit 2`), and journaled `snap recover`. |
| Native clone, subprojects & sandbox | `TestNativeCloneSubprojectsAndSandbox`, `TestVCSNativeHTTPSPublishRetryAndClone`, `TestVCSHTTPSPushAfterPackPrune`, `TestVCSHTTPSProjectDiscoveryAndLSRemote`, `TestVCSHTTPSBatchBundleWireProtocol` | Local directory & authenticated HTTPS `snap clone` by project name or UUID (including `--sparse`), `snap ls-remote`, `SLBLDL01` batched HTTPS blob upload/fetch (with automatic fallback to older per-object `siltpmd`), `snap publish --native` retry & stale-tip rejection (`exit 4`), HTTP push after `snap pack --verify --prune`, native `snap subproject` (`add`/`status`/`update`/`remove` with rollback swap & dirty protection), and Git-free `sandbox run` materialization/diff. Full Docker daemon execution still requires Docker. |
| Optional bridge commands | Existing bridge tests | Pure Silt workflows run with no `git` executable on `PATH`. Explicit bridge commands (`git *`, default `snap publish`, `snap to-git`/`from-git`/`git-export`/`git-status`, `snap submodule`, `snap am`, `gh *`, `release git-tag`) remain optional. |
