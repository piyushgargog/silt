# Security Policy

## Supported Versions

Security fixes are applied to `main` and shipped in the latest tagged release (`v*`).

## Reporting a Vulnerability

Do **not** open a public GitHub issue for security vulnerabilities.

Instead, use GitHub's private vulnerability reporting on the repository's **Security** tab (`https://github.com/piyushgargog/silt/security/advisories/new`).

Include:

- Affected command, endpoint, or package
- Steps or a minimal reproduction (using an isolated temporary `SILTPM_HOME`)
- Expected versus actual behavior and potential impact

## Security Boundaries

- Core `siltpm` commands run offline and never transmit private notes, `journal` entries, local paths, shortcuts, timers, habits, or raw claim tokens.
- `siltpm bundle create --passphrase-env ENV` encrypts bundles with AES-256-GCM (PBKDF2-SHA256, 210,000 iterations). Unencrypted bundles and local SQLite databases contain plaintext data.
- `siltpm sandbox run` fails closed (exit `6`) when Docker is unavailable and enforces `--network=none`, `--read-only`, `--cap-drop=ALL`, `--no-new-privileges`, and `--tmpfs=/tmp:rw,noexec,nosuid`.
- Every release archive is published with `SHA256SUMS.txt` and verified by `install.sh`, `install.ps1`, the npm wrapper, and the Python launcher.
