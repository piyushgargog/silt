#!/usr/bin/env node
'use strict';
const { spawnSync } = require('child_process');
const path = require('path');
const fs = require('fs');

const exe = process.platform === 'win32' ? '.exe' : '';
const binPath = path.join(__dirname, '..', 'vendor', `siltpmd${exe}`);
if (!fs.existsSync(binPath)) {
  console.error(`siltpmd binary missing at ${binPath}. Re-run: npm rebuild siltpm`);
  process.exit(1);
}
const res = spawnSync(binPath, process.argv.slice(2), { stdio: 'inherit' });
process.exit(res.status === null ? 1 : res.status);
