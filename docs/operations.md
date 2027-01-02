# Operating Silt

## Workload measurements

These measurements come from isolated Windows runs on an AMD Ryzen 9 5900HX. They describe the workloads below. Use your own data and concurrency levels for deployment sizing.

| Workload | Sample | Median | p95 |
| --- | --- | --- | --- |
| Select one named project with 1,000 tasks from a local database containing 1,000 projects | 100 reads across different projects | 2.01 ms | 3.86 ms |
| Render the daily dashboard for 100 projects with 100 tasks each | 100 warm renders | 24.30 ms | 34.50 ms |

Project selection starts with an open SQLite connection. It includes deserialization and readiness data for the chosen project. The synthetic projects had no external dependencies. Each distinct direct prerequisite project adds a read. The dashboard processes the whole portfolio. Its measurements exclude terminal rendering and CLI startup.

The local selection fixture covers one million tasks distributed across projects. A single million-task project, a million-task dashboard, sustained writes, slow disks, remote providers and network partitions remain outside these figures.

## Reproduce locally

Use a fresh PowerShell session from the source tree. Each test also creates a separate internal fixture. The scale fixture writes a large disposable database. Allow several GiB of free disk space.

```powershell
$env:SILTPM_HOME = Join-Path $env:TEMP ([guid]::NewGuid().ToString())
$env:SILTPM_SCALE_TEST = '1'
$env:SILTPM_BENCH_TEST = '1'
go test -count=1 -v ./internal/siltpm -run 'TestMillionTaskSelection|TestDashboardWarmP95'
go test ./internal/siltpm -run '^$' -bench BenchmarkDispatchAttempts -benchmem
```

## Deploy a team server

1. Configure TLS, PostgreSQL, OIDC and membership using the [team guide](team-sync.md). Give each identity the least role it needs.
2. Keep asset storage outside the checkout. Set a disk quota, allow space for temporary uploads, and monitor free bytes and file counts. All replicas serving the same projects need access to the same persistent asset data.
3. Configure proxy body limits and timeouts for your workload. Transfers use a 15-minute deadline and a 2 GiB object limit. Each handler allows eight active transfers. HTTP 503 indicates saturation. Wait for the five-second retry interval and retry with backoff.
4. Monitor response times, error rates, PostgreSQL connections, lock waits, queue depth and disk use. Exclude bearer tokens, claim proofs and private project data from logs.
5. Exercise concurrent edits, a stale claim, a failed download and a restore before onboarding a team. A successful HTTP check alone cannot validate the full workflow.

## Upgrade and recovery

Pause agent dispatch and drain active transfers. Take consistent backups of PostgreSQL, the asset directory and local project data. Store configuration and credentials separately. Keep the previous binaries and verify release archive hashes against the matching SHA256SUMS.txt.

Restore a backup into a separate environment. Verify task counts, dependency states and representative asset hashes. Run `siltpm snap fsck --json` in the restored checkout. Check read and write permissions with different roles. If validation fails, stop writers before reverting binaries and restore any incompatible data from the same backup point.

Portable project bundles contain sensitive data. Encrypt them and back up remote assets separately. Rehearse recovery before deleting older copies.