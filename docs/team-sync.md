# Team Sync (`siltpmd`)

`siltpmd` is an optional self-hosted HTTPS collaboration server backed by PostgreSQL and OIDC bearer tokens. Solo users never need `siltpmd` or an account.

## Server setup

Required environment variables for `siltpmd`:

| Variable | Description |
| --- | --- |
| `SILTPM_ISSUER` | HTTPS OIDC issuer URL (discovery performed at startup) |
| `SILTPM_AUDIENCE` | Expected token client ID / audience |
| `SILTPM_DATABASE_URL` | PostgreSQL connection string (`pgx`) |
| `SILTPM_ROLES` | Path to JSON role mapping file (see below) |
| `SILTPM_CERT` | TLS certificate file |
| `SILTPM_KEY` | TLS private key file |
| `SILTPM_LISTEN` | Optional listen address (default `127.0.0.1:8443`) |

Example `roles.json`:

```json
{
  "5a47aee5-c014-4188-8d78-dd8df2a79848": {
    "alice-oidc-sub": "owner",
    "bob-oidc-sub": "maintainer",
    "joe-oidc-sub": "contributor",
    "viewer-oidc-sub": "viewer"
  }
}
```

### Role permissions

| Action | `owner` | `maintainer` | `contributor` | `viewer` |
| --- | :---: | :---: | :---: | :---: |
| Read snapshot, `/changes`, `/events`, `/conflicts` | ✓ | ✓ | ✓ | ✓ |
| First publish (`base_rev = 0`) | ✓ | — | — | — |
| Push updates (`PUT`, `/operations`) | ✓ | ✓ | ✓ | — |
| Claim / renew / release / check shared leases | ✓ | ✓ | ✓ | — |
| Resolve server conflicts (`/conflicts/{id}/resolve`) | ✓ | ✓ | — | — |

## Client setup & workflow

Set client environment variables:

```powershell
$env:SILTPM_SERVER = "https://silt.example.org"
$env:SILTPM_TOKEN  = "<short-lived-oidc-id-token>"
```

```powershell
siltpm sync --publish --dry-run    # preview what leaves your machine
siltpm sync --publish              # owner publishes initial revision
siltpm join <PROJECT_UUID>         # teammate downloads the project
siltpm sync                        # three-way field merge & sync
siltpm resolve --revision 3 --take remote
siltpm outbox                      # inspect queued offline operations
```

## Privacy boundary

The server never receives:
- Private entries or `journal` records
- Local filesystem roots or linked Git repository paths
- Local `siltpm command` shortcuts
- Timers, focus sessions, habits, or recurring routine definitions
- Active run credentials or raw claim tokens (only double-hashed SHA-256 proofs)

## Sync guarantees

- **Three-way merge:** Independent field edits (e.g., due date + assignee) merge automatically after revalidating invariants (no cycles, no blocked completed tasks). Contradictory statuses, fields, or delete-vs-edit tombstones stop and require explicit `siltpm resolve --revision N --take local|remote`.
- **Offline outbox & idempotent replay:** When a push fails because the server is unreachable (exit `6`), the snapshot is queued in local SQLite (`outbox`) with a stable UUID `op_id`. The next `siltpm sync` replays it via `POST /v1/projects/{id}/operations`; retries deduplicate on `(project, actor, op_id)` with zero duplicate revisions.
- **Shared task leases:** Coordinating claims across machines requires matching the current server revision (`412` if sync required, `409` on lease conflict/expiry). Local runs or claims must finish or be released before syncing.

## HTTP API reference

All endpoints require `Authorization: Bearer <token>` and return `Cache-Control: no-store`.

| Method & Path | Purpose |
| --- | --- |
| `GET /v1/projects[?name=NAME]` | List authorized projects (optional case-insensitive name/ID filter for slug-based `snap clone`) |
| `GET /v1/projects/{id}[?rev=N]` | Fetch latest (or specific) snapshot with `ETag` revision |
| `PUT /v1/projects/{id}` | Publish new snapshot (requires `If-Match: "<rev>"`; `412` on stale rev) |
| `GET /v1/projects/{id}/changes?after={rev}` | List up to 200 revision metadata entries strictly after `rev` |
| `GET /v1/projects/{id}/events?after={rev}` | Authenticated SSE stream pushing `revision` events (supports `Last-Event-ID`, keepalives) |
| `POST /v1/projects/{id}/claims/{taskUID}` | `claim`, `renew`, `release`, or `check` a shared task lease |
| `POST /v1/projects/{id}/operations` | Idempotent operation submit (`op_id`, `base_rev`, `snapshot`); creates persisted conflict on stale base (`409`) |
| `GET /v1/projects/{id}/conflicts[?status=open\|resolved]` | List persisted conflicts for the project |
| `POST /v1/projects/{id}/conflicts/{cid}/resolve` | Resolve an open conflict (`resolution: local\|remote`, `expected_rev`) — owner/maintainer only |
| `GET/PUT /v1/projects/{id}/vcs/blobs/{sha256}` | Fetch or upload verified SHA-256 VCS blobs (streaming digest check; gzip or raw; member read, contributor+ write) |
| `POST /v1/projects/{id}/vcs/blobs/missing` | Batch probe up to 500 blob hashes in one round-trip |
| `POST /v1/projects/{id}/vcs/blobs/bundle` | Upload batched `SLBLDL01` blob bundle (up to 64 MiB; per-blob SHA-256 verified; contributor+ write) |
| `POST /v1/projects/{id}/vcs/blobs/fetch` | Download batched `SLBLDL01` blob bundle in one round-trip (up to 64 MiB) |
| `GET/PUT /v1/projects/{id}/vcs/snapshots/{snapID}` | Fetch or upload immutable VCS snapshot JSON objects |
| `GET /v1/projects/{id}/vcs/snapshots/{snapID}/tree[?prefix=P]` | List snapshot tree entries (optionally filtered by path prefix for sparse sync) |
| `GET /v1/projects/{id}/vcs/diff?from=A&to=B[&prefix=P]` | Compute changed paths entirely server-side without downloading blobs |
| `GET /v1/projects/{id}/vcs/refs` | List all lane refs and tips on the remote (`siltpm snap ls-remote`) |
| `GET/PUT /v1/projects/{id}/vcs/refs/{branch}` | Read or fast-forward-checked update of a VCS lane tip (publishes SSE event) |

Use `siltpm watch [--auto-sync]` to subscribe to `GET /v1/projects/{id}/events` directly from your terminal.

## Testing against PostgreSQL

```powershell
$env:SILTPM_TEST_POSTGRES = "postgres://user:pass@127.0.0.1:5432/postgres?sslmode=disable"
go test -count=1 -v ./internal/team
```

Without `SILTPM_TEST_POSTGRES`, `TestRevisionAPI` runs the identical contract against in-memory SQLite.

## Team inbox

Use `siltpm inbox ada` for assignments and shared comments that mention Ada. Private entries stay out of the inbox. Mentions match whole names, including punctuation such as `@Ada,`.

```sh
siltpm inbox ada --kind blocked
siltpm inbox ada --kind reviews --sprint June
siltpm inbox ada --kind mentions --unread
siltpm -p atlas inbox ada --unread --mark-read
```

Read state lives on this device under `SILTPM_HOME`. Only displayed items are marked. A changed title, task status or run can bring a task back into view. Read state does not grant approval or change ownership.

## Large file storage

Set `SILTPM_LFS_DIR` on the server to a persistent, access-controlled directory outside the project checkout. Until configured, the endpoint returns 404. Include the directory in server backups and set a disk quota. The server separates projects by ID, verifies uploads before saving and allows viewers to download only. A single object can be up to 2 GiB. The server permits eight concurrent object transfers per handler. A saturated handler returns HTTP 503 with a five-second Retry-After header. Configure your proxy for the upload size and timeout.

Use the project's HTTPS URL and an existing OIDC token in `SILTPM_TOKEN`. Replace PROJECT_ID with the project UUID and HASH with the full SHA-256 from status.

```sh
siltpm snap lfs track "*.bin"
siltpm snap lfs status
siltpm snap lfs push --remote https://sync.example.org/v1/projects/PROJECT_ID/vcs/lfs --token-env SILTPM_TOKEN
siltpm snap lfs pull HASH --remote https://sync.example.org/v1/projects/PROJECT_ID/vcs/lfs --token-env SILTPM_TOKEN --out restored.bin
```

The CLI skips ignored files by default. For assets deliberately excluded from snapshots, inspect `snap lfs status --include-ignored` before using the same flag on push. Check the full list for sensitive files. Transfers are explicit. A pull verifies the object and refuses to overwrite an existing output file. Tokens are sent only when requested, and redirects are disabled.
