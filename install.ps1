# Silt (siltpm) universal installer for Windows (PowerShell).
# Usage:
#   irm https://raw.githubusercontent.com/piyushgargog/silt/main/install.ps1 | iex
# Optional environment overrides:
#   $env:SILTPM_VERSION = "v1.0.0"
#   $env:SILTPM_INSTALL_DIR = "C:\Tools\Silt"

$ErrorActionPreference = 'Stop'

$Repo = 'piyushgargog/silt'
$Version = if ($env:SILTPM_VERSION) { $env:SILTPM_VERSION } else { 'latest' }

$archRaw = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
switch ($archRaw) {
    'x64'   { $arch = 'amd64' }
    'amd64' { $arch = 'amd64' }
    'arm64' { $arch = 'arm64' }
    default { throw "Unsupported Windows architecture: $archRaw" }
}

if ($Version -eq 'latest') {
    $BaseUrl = "https://github.com/$Repo/releases/latest/download"
} else {
    if (-not $Version.StartsWith('v')) { $Version = "v$Version" }
    $BaseUrl = "https://github.com/$Repo/releases/download/$Version"
}

$Asset = "siltpm-windows-$arch.zip"
$Tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("siltpm-install-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Path $Tmp -Force | Out-Null

try {
    $ZipPath = Join-Path $Tmp $Asset
    $SumsPath = Join-Path $Tmp 'SHA256SUMS.txt'

    Write-Host "Downloading $Asset ($Version)..."
    Invoke-WebRequest -Uri "$BaseUrl/$Asset" -OutFile $ZipPath -UseBasicParsing
    Invoke-WebRequest -Uri "$BaseUrl/SHA256SUMS.txt" -OutFile $SumsPath -UseBasicParsing

    $Expected = $null
    foreach ($line in Get-Content $SumsPath) {
        if ($line -match '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
            if ($Matches[2].Trim() -eq $Asset) {
                $Expected = $Matches[1].ToLowerInvariant()
                break
            }
        }
    }
    if (-not $Expected) {
        throw "Checksum entry for $Asset not found in SHA256SUMS.txt"
    }

    $Actual = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($Actual -ne $Expected) {
        throw "SHA-256 mismatch for $Asset (got $Actual, expected $Expected)"
    }
    Write-Host 'SHA-256 verified.'

    $ExtractDir = Join-Path $Tmp 'extract'
    Expand-Archive -Path $ZipPath -DestinationPath $ExtractDir -Force

    $InstallDir = if ($env:SILTPM_INSTALL_DIR) {
        $env:SILTPM_INSTALL_DIR
    } else {
        Join-Path $env:LOCALAPPDATA 'Programs\Silt\bin'
    }
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null

    Copy-Item -Force (Join-Path $ExtractDir 'siltpm.exe') (Join-Path $InstallDir 'siltpm.exe')
    if (Test-Path (Join-Path $ExtractDir 'siltpmd.exe')) {
        Copy-Item -Force (Join-Path $ExtractDir 'siltpmd.exe') (Join-Path $InstallDir 'siltpmd.exe')
    }

    # Add to persistent User PATH safely without duplicating entries.
    $UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not $UserPath) { $UserPath = '' }
    $Parts = $UserPath -split ';' | Where-Object { $_ -ne '' }
    if ($Parts -notcontains $InstallDir) {
        $NewPath = (@($Parts) + $InstallDir) -join ';'
        [Environment]::SetEnvironmentVariable('Path', $NewPath, 'User')
        Write-Host "Added $InstallDir to your User PATH (restart open terminals to pick it up everywhere)."
    }
    if (($env:PATH -split ';') -notcontains $InstallDir) {
        $env:PATH = "$InstallDir;$env:PATH"
    }

    Write-Host "Installed siltpm and siltpmd to $InstallDir"
    & (Join-Path $InstallDir 'siltpm.exe') --version
} finally {
    Remove-Item -Recurse -Force $Tmp -ErrorAction SilentlyContinue
}
