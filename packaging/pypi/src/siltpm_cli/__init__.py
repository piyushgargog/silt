"""Python launcher for Silt (siltpm / siltpmd) release binaries."""

from __future__ import annotations

import hashlib
import importlib.metadata
import re
import os
import pathlib
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
import zipfile

REPO = "piyushgargog/silt"


def _target() -> tuple[str, str, str, str]:
    sysname = platform.system().lower()
    if sysname.startswith("win"):
        os_name, ext = "windows", "zip"
    elif sysname == "darwin":
        os_name, ext = "darwin", "tar.gz"
    elif sysname == "linux":
        os_name, ext = "linux", "tar.gz"
    else:
        raise RuntimeError(f"Unsupported OS: {sysname}")

    mach = platform.machine().lower()
    if mach in ("x86_64", "amd64"):
        arch = "amd64"
    elif mach in ("arm64", "aarch64"):
        arch = "arm64"
    else:
        raise RuntimeError(f"Unsupported architecture: {mach}")

    return os_name, arch, ext, f"siltpm-{os_name}-{arch}.{ext}"


def _cache_dir(version: str) -> pathlib.Path:
    if platform.system().lower().startswith("win"):
        base = pathlib.Path(os.environ.get("LOCALAPPDATA", pathlib.Path.home() / "AppData" / "Local"))
    else:
        base = pathlib.Path(os.environ.get("XDG_CACHE_HOME", pathlib.Path.home() / ".cache"))
    return base / "siltpm-cli" / version


def _parse_checksum(sums_text: str, asset: str) -> str | None:
    for line in sums_text.splitlines():
        parts = line.strip().split()
        if len(parts) >= 2 and parts[1].lstrip("*") == asset and len(parts[0]) == 64:
            return parts[0].lower()
    return None


def _ensure_binary(name: str) -> pathlib.Path:
    os_name, arch, ext, asset = _target()
    version = os.environ.get("SILTPM_VERSION")
    if not version:
        try:
            version = importlib.metadata.version("siltpm")
        except importlib.metadata.PackageNotFoundError:
            version = "latest"
        if version == "0.0.0.dev0":
            version = "latest"
    if version != "latest" and not re.fullmatch(r"v?[0-9]+[.][0-9]+[.][0-9]+(?:[-+][a-zA-Z0-9.+-]+)?", version):
        raise ValueError("Expected a release version or latest")
    if version != "latest" and not version.startswith("v"):
        version = "v" + version
    exe = ".exe" if os_name == "windows" else ""
    dest_dir = _cache_dir(version)
    dest_bin = dest_dir / f"{name}{exe}"
    if dest_bin.exists():
        return dest_bin

    base_url = (
        f"https://github.com/{REPO}/releases/latest/download"
        if version == "latest"
        else f"https://github.com/{REPO}/releases/download/{version}"
    )

    dest_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="siltpm-dl-") as tmp:
        tmp_path = pathlib.Path(tmp)
        archive_path = tmp_path / asset
        sums_path = tmp_path / "SHA256SUMS.txt"
        urllib.request.urlretrieve(f"{base_url}/{asset}", archive_path)
        urllib.request.urlretrieve(f"{base_url}/SHA256SUMS.txt", sums_path)

        expected = _parse_checksum(sums_path.read_text(encoding="utf-8"), asset)
        if not expected:
            raise RuntimeError(f"Checksum entry for {asset} not found in SHA256SUMS.txt")
        actual = hashlib.sha256(archive_path.read_bytes()).hexdigest()
        if actual != expected:
            raise RuntimeError(f"SHA-256 mismatch for {asset}: got {actual}, expected {expected}")

        if ext == "zip":
            with zipfile.ZipFile(archive_path) as zf:
                zf.extractall(tmp_path)
        else:
            with tarfile.open(archive_path, "r:gz") as tf:
                tf.extractall(tmp_path)

        nested = tmp_path / f"siltpm-{os_name}-{arch}"
        src_dir = nested if (nested / f"siltpm{exe}").exists() else tmp_path
        for tool in ("siltpm", "siltpmd"):
            src = src_dir / f"{tool}{exe}"
            if src.exists():
                target = dest_dir / f"{tool}{exe}"
                with tempfile.NamedTemporaryFile(dir=dest_dir, delete=False) as staged:
                    stage = pathlib.Path(staged.name)
                try:
                    shutil.copy2(src, stage)
                    if os_name != "windows":
                        stage.chmod(0o755)
                    os.replace(stage, target)
                finally:
                    stage.unlink(missing_ok=True)

    if not dest_bin.exists():
        raise RuntimeError(f"{name}{exe} not found inside {asset}")
    return dest_bin


def _run(name: str) -> None:
    try:
        binary = _ensure_binary(name)
    except Exception as exc:
        sys.stderr.write(f"siltpm launcher error: {exc}\n")
        sys.exit(1)
    proc = subprocess.run([str(binary), *sys.argv[1:]])
    sys.exit(proc.returncode)


def main_siltpm() -> None:
    _run("siltpm")


def main_siltpmd() -> None:
    _run("siltpmd")
