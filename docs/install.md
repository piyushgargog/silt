# Installing Silt (`siltpm`)

Silt ships both the CLI (`siltpm`) and optional team sync server (`siltpmd`). Every binary installer verifies downloads against `SHA256SUMS.txt` from [GitHub Releases](https://github.com/piyushgargog/silt/releases).

> **Release status note:** `go install`, building from source, and `docker build` work immediately from `main`. Prebuilt installers (`curl`, `irm`, `.exe` setup, Scoop, Homebrew, Winget) activate as soon as the first `v*` tag is pushed to GitHub Releases. `npm` and `pip` publishing activate once `NPM_TOKEN` / `PYPI_API_TOKEN` repository secrets are added (or published manually from `packaging/npm/` and `packaging/pypi/`).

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
Manifest template: `packaging/siltpm.json` (rendered with real SHA-256 on every GitHub Release):
```powershell
scoop install https://github.com/piyushgargog/silt/releases/latest/download/siltpm.json
```

### Homebrew (macOS & Linux)
Formula template: `packaging/siltpm.rb` (rendered with real SHA-256 on every GitHub Release):
```sh
brew install https://github.com/piyushgargog/silt/releases/latest/download/siltpm.rb
```

### Winget (Windows)
Manifests: `packaging/winget/piyushgargog.siltpm*.yaml` (rendered with real x64 + ARM64 SHA-256 digests on every release, ready to submit to `microsoft/winget-pkgs`).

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
