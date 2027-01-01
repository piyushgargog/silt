# Contributing to Silt

Thank you for contributing to Silt (`siltpm` / `siltpmd`).

## Before You Start

- Keep the project name **Silt** and binary names **`siltpm`** / **`siltpmd`**.
- Never run tests or destructive commands against a real `SILTPM_HOME` database; isolate tests with a fresh temporary directory.
- Keep private entries (`journal`, `--private`) out of exports, logs, and commits.

## Building & Testing

```sh
gofmt -w .
go vet ./...
go test -count=1 -race ./...
go build -o siltpm ./cmd/siltpm
go build -o siltpmd ./cmd/siltpmd
```

Optional checks:

```sh
SILTPM_BENCH_TEST=1 go test -run TestDashboardWarmP95 -v ./internal/siltpm
SILTPM_TEST_POSTGRES="postgres://user:pass@127.0.0.1:5432/postgres?sslmode=disable" go test -count=1 -race -v ./internal/team
go test -run=^$ -fuzz='^Fuzz(DecodeSnapshot|ProjectValidate|Merge)$' -fuzztime=10s ./internal/siltpm
```

## Pull Requests

- Keep changes focused and include tests for behavior changes.
- Prefer one concise milestone commit per logical change rather than tiny per-file commits.
- Update the relevant document in `docs/` when adding or changing commands, flags, exit codes, or API endpoints.
- All CI checks (`windows-latest`, `ubuntu-latest`, `macos-latest`, `postgres-sync`) must pass before merge.
