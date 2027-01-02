'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const { installArchive } = require('./install');

test('Silt checks both release executables before replacing either one', t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "silt [setup] '"));
  t.after(() => fs.rmSync(root, {recursive:true, force:true}));
  const vendor = path.join(root, 'vendor');
  fs.mkdirSync(vendor);
  const win = process.platform === 'win32';
  const exe = win ? '.exe' : '';
  const ext = win ? 'zip' : 'tar.gz';
  const spec = {os: win ? 'windows' : 'linux', arch:'amd64', ext, asset:'fixture.' + ext};
  const cli = 'siltpm' + exe, server = 'siltpmd' + exe;
  function pack(files) {
    const archive = path.join(root, spec.asset);
    fs.rmSync(archive, {force:true});
    execFileSync('tar', [win ? '-acf' : '-czf', archive, '-C', root, ...files]);
    return fs.readFileSync(archive);
  }
  fs.writeFileSync(path.join(root, cli), 'version two');
  fs.writeFileSync(path.join(vendor, cli), 'version one');
  assert.throws(() => installArchive(pack([cli]), vendor, spec), /siltpmd/);
  assert.equal(fs.readFileSync(path.join(vendor, cli), 'utf8'), 'version one');
  fs.writeFileSync(path.join(root, server), 'sync');
  installArchive(pack([cli,server]), vendor, spec);
  assert.equal(fs.readFileSync(path.join(vendor, cli), 'utf8'), 'version two');
  assert.equal(fs.readFileSync(path.join(vendor, server), 'utf8'), 'sync');
  assert.equal(fs.readdirSync(vendor).length, 2);
});