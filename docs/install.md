# Installing Silt (`siltpm`)

Silt ships both the CLI (`siltpm`) and optional team sync server (`siltpmd`). Every binary installer verifies downloads against `SHA256SUMS.txt` from [GitHub Releases](https://github.com/piyushgargog/silt/releases).

> **Release status note:** `v0.1.0` is live across **GitHub Releases** (all 6 OS/arch archives + `siltpm-windows-amd64-setup.exe`), **PyPI** (`siltpm`), **npm** (`siltpm`), **Homebrew tap** (`piyushgargog/tap`), **Scoop bucket** (`piyushgargog/scoop-bucket`), **Go**, `curl`, and PowerShell `irm`. **Winget** PR `microsoft/winget-pkgs#524709` is open with CLA signed.

---

## 1. Go install (works right now)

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
- `SILTPM_VERSION=v1.0.0` (default: `latest`)
- `SILTPM_INSTALL_DIR=/custom/bin` (default: `/usr/local/bin` if writable, else `~/.local/bin`)

### Windows (`PowerShell`)
```powershell
irm https://raw.githubusercontent.com/piyushgargog/silt/main/install.ps1 | iex
```
Downloads the matching `amd64`/`arm64` zip, verifies SHA-256, extracts to `%LOCALAPPDATA%\Programs\Silt\bin`, and safely adds it to your User `PATH`.

## 3. Windows Setup Installer (`.exe`)

Like Git for Windows, every tagged release builds `siltpm-windows-amd64-setup.exe` using [packaging/windows/siltpm.iss](../packaging/windows/siltpm.iss) (Inno Setup 6):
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
Zero-dependency Node.js wrapper that downloads the platform release binary and verifies its SHA-256 checksum on `postinstall`.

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
Manifests: `packaging/winget/piyushgargog.siltpm*.yaml` (PR `microsoft/winget-pkgs#524709` submitted):
```powershell
winget install piyushgargog.siltpm
```

## 7. Docker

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
