#!/bin/sh
# Silt (siltpm) universal installer for Linux and macOS.
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/piyushgargog/silt/main/install.sh | sh
# Options:
#   SILTPM_VERSION=v1.0.0         Install a specific release tag (default: latest)
#   SILTPM_INSTALL_DIR=/path/bin  Target directory (default: /usr/local/bin or ~/.local/bin)

set -eu

REPO="piyushgargog/silt"
VERSION="${SILTPM_VERSION:-latest}"

log() { printf '%s\n' "$*"; }
err() { printf 'siltpm installer error: %s\n' "$*" >&2; exit 1; }

need() {
  command -v "$1" >/dev/null 2>&1 || err "required command '$1' not found"
}

need curl
need tar
need uname

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$os" in
  linux)  os="linux" ;;
  darwin) os="darwin" ;;
  *)      err "unsupported OS '$os' (use install.ps1 on Windows)" ;;
esac

arch="$(uname -m)"
case "$arch" in
  x86_64|amd64)   arch="amd64" ;;
  aarch64|arm64)  arch="arm64" ;;
  *)              err "unsupported architecture '$arch'" ;;
esac

if [ "$VERSION" = "latest" ]; then
  base_url="https://github.com/${REPO}/releases/latest/download"
else
  case "$VERSION" in
    v*) ;;
    *)  VERSION="v${VERSION}" ;;
  esac
  base_url="https://github.com/${REPO}/releases/download/${VERSION}"
fi

asset="siltpm-${os}-${arch}.tar.gz"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

log "Downloading ${asset} (${VERSION})..."
curl -fsSL "${base_url}/${asset}" -o "${tmp}/${asset}" || err "failed to download ${base_url}/${asset}"
curl -fsSL "${base_url}/SHA256SUMS.txt" -o "${tmp}/SHA256SUMS.txt" || err "failed to download SHA256SUMS.txt"

expected="$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "${tmp}/SHA256SUMS.txt")"
[ -n "$expected" ] || err "checksum entry for ${asset} not found in SHA256SUMS.txt"

if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "${tmp}/${asset}" | awk '{ print $1 }')"
elif command -v shasum >/dev/null 2>&1; then
  actual="$(shasum -a 256 "${tmp}/${asset}" | awk '{ print $1 }')"
else
  err "neither sha256sum nor shasum found to verify download"
fi

[ "$actual" = "$expected" ] || err "SHA-256 mismatch for ${asset} (got ${actual}, expected ${expected})"
log "SHA-256 verified."

tar -xzf "${tmp}/${asset}" -C "$tmp"
srcdir="${tmp}/siltpm-${os}-${arch}"
[ -f "${srcdir}/siltpm" ] || err "archive did not contain siltpm binary"

if [ -n "${SILTPM_INSTALL_DIR:-}" ]; then
  install_dir="$SILTPM_INSTALL_DIR"
elif [ -w "/usr/local/bin" ]; then
  install_dir="/usr/local/bin"
else
  install_dir="${HOME}/.local/bin"
fi

mkdir -p "$install_dir"
install -m 0755 "${srcdir}/siltpm" "${install_dir}/siltpm"
if [ -f "${srcdir}/siltpmd" ]; then
  install -m 0755 "${srcdir}/siltpmd" "${install_dir}/siltpmd"
fi

log "Installed siltpm (and siltpmd) to ${install_dir}"
case ":${PATH}:" in
  *":${install_dir}:"*) ;;
  *) log "Add ${install_dir} to your PATH: export PATH=\"${install_dir}:\$PATH\"" ;;
esac
"${install_dir}/siltpm" --version || true
