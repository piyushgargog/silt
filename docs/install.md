# Installing Silt (`siltpm`)

Silt ships both the CLI (`siltpm`) and optional team sync server (`siltpmd`). Every binary installer verifies downloads against `SHA256SUMS.txt` from [GitHub Releases](https://github.com/piyushgargog/silt/releases).

> [Latest release and checksums](https://github.com/piyushgargog/silt/releases/latest)

---

## 1. Go install

```sh
go install github.com/piyushgargog/silt/cmd/siltpm@latest
go install github.com/piyushgargog/silt/cmd/siltpmd@latest   # optional team sync server
```

## 2. One-line script installers

### Linux & macOS (`curl`)
```sh
curl -fsSL https://raw.githubusercontent.com/piyushgargog/silt/main/install.sh | sh
```
Optional env vars:
- `SILTPM_VERSION=v0.1.3` (default: `latest`)
- `SILTPM_INSTALL_DIR=/custom/bin` (default: `/usr/local/bin` if writable, else `~/.local/bin`)

### Windows (`PowerShell`)
```powershell
irm https://raw.githubusercontent.com/piyushgargog/silt/main/install.ps1 | iex
```
Downloads the matching `amd64`/`arm64` zip, verifies SHA-256, extracts to `%LOCALAPPDATA%\Programs\Silt\bin`, and safely adds it to your User `PATH`.

## 3. Windows Setup Installer (`.exe`)

Every tagged release builds `siltpm-windows-amd64-setup.exe` using [packaging/windows/siltpm.iss](../packaging/windows/siltpm.iss) (Inno Setup 6):
- Installs `siltpm.exe` and `siltpmd.exe`
- Optionally adds Silt to `PATH`
- Adds a clean Start Menu / Add or Remove Programs uninstaller

Build locally on Windows with Inno Setup 6:
```powershell
iscc /DAppVersion=1.0.0 packaging\windows\siltpm.iss
```

## 4. npm / npx (`packaging/npm/`)

```sh
npm install -g siltpm
# or run without installing:
npx siltpm --help
```
The wrapper downloads both platform binaries and checks the archive against the release SHA-256 manifest during `postinstall`. Verify the result with `siltpm --version`.

### Troubleshoot a missing npm binary

If npm reports a skipped install script, review the [Silt installer](https://github.com/piyushgargog/silt/blob/v0.1.3/packaging/npm/install.js). If your npm version supports package-specific approval and your policy allows it, run `npm install -g --allow-scripts=siltpm siltpm`. Windows Setup and the release archives also work without npm. Avoid changing global script permissions.

On Windows, the v0.1.3 npm package uses Windows PowerShell to expand the ZIP. If it reports an ExtractToDirectory overload error, start a clean Windows PowerShell 5.1 session from the Start menu and retry, or use Windows Setup. Verify both commands are discoverable with `Get-Command siltpm,siltpmd`. A checksum match verifies only the archive.

If the registry lists a new version but the package download returns 404, retry after the registry cache refreshes or use the matching [release archive](https://github.com/piyushgargog/silt/releases/latest).

## 5. pip / pipx / uv (`packaging/pypi/`)

```sh
pip install siltpm
# or isolated:
pipx install siltpm
uv tool install siltpm
```
Zero-dependency Python launcher that downloads, verifies SHA-256, and caches the matching release binary on first launch.

## 6. Package managers

### Scoop (Windows)
```powershell
scoop bucket add siltpm https://github.com/piyushgargog/scoop-bucket
scoop install siltpm
```

### Homebrew (macOS & Linux)
```sh
brew install piyushgargog/tap/siltpm
```

### Winget (Windows)
Check the [package submission](https://github.com/microsoft/winget-pkgs/pull/524709) before using Winget. Until approval, use the Windows installer.
```powershell
winget install piyushgargog.siltpm
```

## 7. Docker

Run the published Linux image with `docker run --rm ghcr.io/piyushgargog/silt:0.1.3 --version`. To build from this checkout, use the following commands.

```sh
docker build -t siltpm .
docker run --rm -it -v "${PWD}:/work" siltpm --help
```

## 8. Build from source

```sh
git clone https://github.com/piyushgargog/silt.git
cd silt
go install ./cmd/siltpm
go install ./cmd/siltpmd
```

## Verify & enable shell completion

```sh
siltpm --version
siltpm doctor
siltpm completion powershell | Out-String | Invoke-Expression   # Windows PowerShell
siltpm completion bash > /etc/bash_completion.d/siltpm          # Bash
siltpm completion zsh > "${fpath[1]}/_siltpm"                   # Zsh
siltpm completion fish > ~/.config/fish/completions/siltpm.fish # Fish
```
