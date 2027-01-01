# Silt capability audit

Scope covers the local CLI, the terminal UI, the Silt snapshot store and the self-hosted sync API. This review started at snapshot `sb0c5afcd5f0` and includes the T15 and T16 changes. "Tested" means a named regression or integration test covers the stated behavior. "Partial" identifies where a supported workflow stops. "Missing" means no first-class workflow was found in this build.

## Verdict

Silt can manage a local portfolio, coordinate bounded agent runs and version a working folder. The largest gaps for shared production use are release management, durable orchestration, multi-project planning and recovery across both data stores. A project showing 100% describes its tracked work only.

## Version control

| Workflow | Evidence | Boundary |
| --- | --- | --- |
| Snapshot, compare, restore, merge | Tested in TestAgentVCSLifecycle, TestVCSIgnoreMergeCompressionAndGC and TestCheckoutInterrupted | One working tree. Lanes share it. An interrupted Silt checkout can be rolled back, but a power loss across files and the project DB is outside this test. |
| Branch safety | TestExistingBranchNeedsSwitch | Creating an existing lane now fails. Use `snap switch` to change checkouts. |
| Labels and history | TestNativeTags, TestVCSHTTPSRoundTrip | Lightweight and annotated Silt tags, name resolution, local replacement and deletion, directory and HTTPS exchange. No signed tags, Git tag mirroring or remote retagging. |
| Git bridge | TestGitExchange, TestVCSGitPatchRoundTrip, TestGitSpecialEntries | Fast-forward pulls only. Submodule pins are preserved. Populated nested checkouts remain separate. No continuous native Git object sharing. |
| Concurrent ref updates | TestVCSServerStreamingAndDiff checks stale updates and duplicate creates | Server compares the expected tip in the write itself. Multi-host load, slow filesystems and network partitions need dedicated testing. |
| History maintenance | TestVCSAutoRebaseOnAmendAndSquash and TestVCSGCLockedConcurrency | Automatic descendant rewriting for amend and squash. No general interactive rebase, cherry-pick, revert commit, blame or bisect commands. |
| Release lifecycle | Partial | `release` records project memory. No semantic version bump, generated release notes, release baseline or automatic task-to-release reconciliation. |

## Project management and agents

| Workflow | Evidence | Boundary |
| --- | --- | --- |
| Task graph, weighted progress, overrides | TestWeighted, TestGraphs, TestPMStressHierarchyCyclesAndValidation | Same-project prerequisites. No cross-project dependency graph, critical path or resource leveling. |
| Completion, blocked tasks and claims | TestProjectStateGuards, TestTUIModelNavigationAndMutations, TestClaimRace | Inactive projects suppress next and ready. CLI and TUI share task actions. Closing with unfinished work requires `complete --allow-open`. Project completion is a decision, separate from the displayed percent. |
| Daily planning | TestRoutinesAndTimers, TestUrgencyReadyBoardGraphChart | Due dates, board, reminders in the dashboard, time tracking and reports. No sprint planning, capacity forecast or scheduled notification service. |
| Collaboration | TestTeamSync, TestOutboxQueueAndReplay, TestTaskTombstoneAndDeleteVsEditConflict | Self-hosted sync with claims, conflicts and offline operations. Conflict choice applies to the resolution operation. Managed cloud provisioning and field-by-field conflict picking are missing. |
| Agent execution | TestParallel, TestMCPHandoff, TestMultiFileLaneDelegateApprove | Explicit task batches of up to 32 tasks with 1–8 workers. No durable dependency-driven dispatch across restarts, per-project autonomy policy or automatic budgeted retries. |
| Backup and recovery | TestOfflineAndRestore, TestPMStressPrivacyBackupAndCorruption | The SQLite backup and the per-folder snapshot store are separate. Backing up only the database cannot reconstruct a checkout. |

## Next acceptance tests, in priority order

1. Restore a project on a blank machine from one portable backup. Verify tasks, private records, attachments where supported, linked snapshots, tags and object integrity. Simulate interruption during import.
2. Resolve a merge with conflicts and prove that both parents remain reachable. Add a history-preserving revert, then exercise stale approvals and simultaneous writers across machines.
3. Generate a release preview from two tags. Link tasks, agents and changes, include unresolved work and avoid counting a task twice. Keep publishing explicit.
4. Schedule a cross-project dependency chain under a worker budget. Restart halfway through, reject expired leases, enforce the project's autonomy policy and prove completed work is never dispatched twice.

## Validation limits

Use a fresh temporary `SILTPM_HOME` for tests. Windows race tests and Linux WSL tests exercise local processes. HTTPS tests use an in-process TLS server and SQLite. A macOS cross-build only checks compilation. This review does not certify managed hosting, native macOS runtime behavior, production PostgreSQL contention or all external agent providers.
