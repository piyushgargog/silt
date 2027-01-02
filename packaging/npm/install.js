#!/usr/bin/env node
'use strict';

const fs = require('fs');
const path = require('path');
const https = require('https');
const crypto = require('crypto');
const { execFileSync } = require('child_process');

const REPO = 'piyushgargog/silt';
const pkg = require('./package.json');

function detectTarget() {
  const platformMap = { linux: 'linux', darwin: 'darwin', win32: 'windows' };
  const archMap = { x64: 'amd64', arm64: 'arm64' };
  const os = platformMap[process.platform];
  const arch = archMap[process.arch];
  if (!os || !arch) {
    throw new Error(`Unsupported platform/arch: ${process.platform}/${process.arch}`);
  }
  const ext = os === 'windows' ? 'zip' : 'tar.gz';
  return { os, arch, ext, asset: `siltpm-${os}-${arch}.${ext}` };
}

function download(url, redirects = 5) {
  return new Promise((resolve, reject) => {
    if (redirects <= 0) return reject(new Error('Too many redirects'));
    https.get(url, { headers: { 'User-Agent': 'siltpm-npm-installer' } }, (res) => {
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
        res.resume();
        return resolve(download(res.headers.location, redirects - 1));
      }
      if (res.statusCode !== 200) {
        res.resume();
        return reject(new Error(`HTTP ${res.statusCode} fetching ${url}`));
      }
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve(Buffer.concat(chunks)));
      res.on('error', reject);
    }).on('error', reject);
  });
}

function parseChecksum(sumsText, asset) {
  for (const line of sumsText.split(/\r?\n/)) {
    const m = line.match(/^([0-9a-fA-F]{64})\s+\*?(.+)$/);
    if (m && m[2].trim() === asset) return m[1].toLowerCase();
  }
  return null;
}

async function main() {
  if (process.env.SILTPM_SKIP_DOWNLOAD === '1') {
    console.log('Skipping siltpm binary download (SILTPM_SKIP_DOWNLOAD=1).');
    return;
  }
  const { os: osName, arch, ext, asset } = detectTarget();
  const ver = process.env.SILTPM_VERSION || (pkg.version.includes('dev') ? 'latest' : `v${pkg.version}`);
  const baseUrl = ver === 'latest'
    ? `https://github.com/${REPO}/releases/latest/download`
    : `https://github.com/${REPO}/releases/download/${ver.startsWith('v') ? ver : 'v' + ver}`;

  const vendorDir = path.join(__dirname, 'vendor');
  fs.mkdirSync(vendorDir, { recursive: true });

  console.log(`Downloading ${asset} (${ver})...`);
  const [archive, sumsBuf] = await Promise.all([
    download(`${baseUrl}/${asset}`),
    download(`${baseUrl}/SHA256SUMS.txt`),
  ]);

  const expected = parseChecksum(sumsBuf.toString('utf8'), asset);
  if (!expected) throw new Error(`Missing SHA-256 entry for ${asset}`);
  const actual = crypto.createHash('sha256').update(archive).digest('hex');
  if (actual !== expected) {
    throw new Error(`SHA-256 mismatch for ${asset}: got ${actual}, expected ${expected}`);
  }

  installArchive(archive, vendorDir, { os: osName, arch, ext, asset });
}

function installArchive(archive, vendorDir, { os: osName, arch, ext, asset }) {
  const tmpDir = fs.mkdtempSync(path.join(vendorDir, 'tmp-'));
  const archivePath = path.join(tmpDir, asset);
  try {
    fs.writeFileSync(archivePath, archive);
    if (ext === 'zip') {
      execFileSync('powershell', [
        '-NoProfile',
        '-Command',
        "$ErrorActionPreference = 'Stop'; Add-Type -AssemblyName System.IO.Compression.FileSystem; " +
        "[System.IO.Compression.ZipFile]::ExtractToDirectory($env:SILTPM_ZIP, $env:SILTPM_STAGE)",
      ], {
        stdio: 'inherit',
        env: { ...process.env, SILTPM_ZIP: archivePath, SILTPM_STAGE: tmpDir },
      });
    } else {
      execFileSync('tar', ['-xzf', archivePath, '-C', tmpDir], { stdio: 'inherit' });
    }
    const exe = osName === 'windows' ? '.exe' : '';
    const nested = path.join(tmpDir, `siltpm-${osName}-${arch}`);
    const srcDir = fs.existsSync(path.join(nested, `siltpm${exe}`)) ? nested : tmpDir;
    const binaries = ['siltpm', 'siltpmd'].map(name => name + exe);
    for (const file of binaries) {
      const info = fs.lstatSync(path.join(srcDir, file));
      if (!info.isFile() || !info.size) throw new Error('Invalid release binary: ' + file);
    }
    for (const file of binaries) {
      const dst = path.join(vendorDir, file);
      fs.copyFileSync(path.join(srcDir, file), dst);
      if (osName !== 'windows') fs.chmodSync(dst, 0o755);
    }
    console.log('SHA-256 verified and siltpm installed.');
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

module.exports = { installArchive };
if (require.main === module) main().catch((err) => {
  console.error(`siltpm install failed: ${err.message}`);
  process.exit(1);
});
