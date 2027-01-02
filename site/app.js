// ── Theme toggle (defaults to dark matte, persists preference) ─────────────
const themeBtn = document.getElementById('theme-toggle');
function syncThemeLabel() {
  if (!themeBtn) return;
  const cur = document.documentElement.getAttribute('data-theme');
  const isLight = cur ? cur === 'light' : matchMedia('(prefers-color-scheme: light)').matches;
  themeBtn.textContent = isLight ? 'dark' : 'light';
}
const saved = localStorage.getItem('silt-theme');
if (saved === 'light' || saved === 'dark') document.documentElement.setAttribute('data-theme', saved);
syncThemeLabel();
if (themeBtn) {
  themeBtn.addEventListener('click', () => {
    const cur = document.documentElement.getAttribute('data-theme');
    const isLight = cur ? cur === 'light' : matchMedia('(prefers-color-scheme: light)').matches;
    const next = isLight ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
    localStorage.setItem('silt-theme', next);
    syncThemeLabel();
  });
}

// ── Install tab switcher + copy buttons ─────────────────────────────────────
function bindTabs(container, onSelect) {
  const tabs = Array.from(container.querySelectorAll('[role="tab"]'));
  tabs.forEach((tab, idx) => {
    tab.addEventListener('click', () => activate(tab, false));
    tab.addEventListener('keydown', (e) => {
      let next = -1;
      if (e.key === 'ArrowRight') next = (idx + 1) % tabs.length;
      else if (e.key === 'ArrowLeft') next = (idx - 1 + tabs.length) % tabs.length;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = tabs.length - 1;
      if (next >= 0) {
        e.preventDefault();
        activate(tabs[next], true);
      }
    });
  });
  function activate(tab, focus) {
    tabs.forEach((t) => {
      const on = t === tab;
      t.setAttribute('aria-selected', String(on));
      t.tabIndex = on ? 0 : -1;
    });
    if (focus) tab.focus();
    onSelect(tab, tabs.indexOf(tab));
  }
  return activate;
}

document.querySelectorAll('[data-tabs]').forEach((root) => {
  const panels = Array.from(root.querySelectorAll('[role="tabpanel"]'));
  const activate = bindTabs(root, (tab, idx) => {
    panels.forEach((p, i) => {
      if (i === idx) { p.removeAttribute('hidden'); p.tabIndex = 0; }
      else { p.hidden = 'until-found'; p.removeAttribute('tabindex'); }
    });
  });
  panels.forEach((p, i) => {
    const tab = root.querySelectorAll('[role="tab"]')[i];
    p.addEventListener('beforematch', () => activate(tab, false));
  });
});

// Copy button logic
const timers = new WeakMap();
let lastMsg = '';
function report(btn, ok) {
  const tip = btn.nextElementSibling;
  clearTimeout(timers.get(btn));
  btn.removeAttribute('data-copied');
  btn.removeAttribute('data-failed');
  let msg = ok ? 'copied' : 'failed';
  if (msg === lastMsg) msg += '\u00A0';
  lastMsg = msg;
  tip.textContent = msg;
  btn.setAttribute(ok ? 'data-copied' : 'data-failed', '');
  timers.set(btn, setTimeout(() => {
    btn.removeAttribute('data-copied');
    btn.removeAttribute('data-failed');
    tip.textContent = '';
  }, 1800));
}
async function copyEl(btn, target) {
  const text = target.innerText.trim();
  try {
    await navigator.clipboard.writeText(text);
    report(btn, true);
  } catch {
    const prev = document.activeElement;
    const ta = Object.assign(document.createElement('textarea'), { value: text });
    ta.setAttribute('readonly', '');
    ta.style.cssText = 'position:fixed;opacity:0';
    document.body.append(ta);
    ta.select();
    const ok = document.execCommand('copy');
    ta.remove();
    prev?.focus({ preventScroll: true });
    report(btn, ok);
  }
}
if ('CommandEvent' in window) {
  document.addEventListener('command', (e) => {
    if (e.command === '--copy') copyEl(e.source, e.target);
  }, true);
} else {
  document.addEventListener('click', (e) => {
    const btn = e.target.closest('button[command="--copy"]');
    if (!btn) return;
    const t = document.getElementById(btn.getAttribute('commandfor'));
    if (t) copyEl(btn, t);
  });
}

// ── 01 Benchmarks Lab ───────────────────────────────────────────────────────
const BENCH = {
  speed: [
    ['ekido-inference (18)', 15.7, 35.9, 'ms', 46],
    ['.github (9)', 15.7, 35.3, 'ms', 46],
    ['ekido-infra (143)', 18.1, 37.0, 'ms', 46],
    ['ekido-internal (526)', 24.3, 40.4, 'ms', 46],
    ['ekido-web (363)', 29.5, 42.5, 'ms', 46],
    ['ekido-core (588)', 41.2, 45.2, 'ms', 46],
    ['vyana (827 monorepo)', 49.9, 48.2, 'ms', 52]
  ],
  storage: [
    ['.github (9)', 7.7, 37.3, 'KB', 37.3],
    ['ekido-contracts (30)', 41.9, 74.8, 'KB', 74.8],
    ['ekido-infra (143)', 214.9, 280.1, 'KB', 280.1],
    ['ekido-web (363)', 1371.6, 1473.9, 'KB', 1473.9],
    ['ekido-devices (126)', 1126.3, 1168.5, 'KB', 1168.5],
    ['ekido-core (588)', 2732.7, 2857.0, 'KB', 2857.0],
    ['vyana (827 monorepo)', 3277.1, 3260.5, 'KB', 3277.1]
  ]
};

const benchStage = document.getElementById('bench-stage');
function renderBench(mode) {
  if (!benchStage) return;
  if (mode === 'totals') {
    benchStage.innerHTML =
      '<div class="b-summary-grid">' +
        '<div class="b-stat"><div class="b-stat-num">13 / 13</div><div class="b-stat-lbl">faster status across ekido-ai repos</div></div>' +
        '<div class="b-stat"><div class="b-stat-num">16,957.6 KB</div><div class="b-stat-lbl">total SLPK3 size vs .git 17,733.8 KB (-4.4%)</div></div>' +
        '<div class="b-stat"><div class="b-stat-num">200 / 200</div><div class="b-stat-lbl">end-to-end checks passed (3,152 real files)</div></div>' +
      '</div>';
    return;
  }
  const rows = BENCH[mode];
  benchStage.innerHTML = rows.map(([name, silt, git, unit, maxV]) => {
    const pct = Math.max(4, Math.min(100, (silt / maxV) * 100)).toFixed(1);
    const ratio = (mode === 'speed' ? (git / silt) : (git / silt)).toFixed(2) + 'x';
    const note = silt <= git ? `<strong>${silt} ${unit}</strong> vs ${git} ${unit} (${ratio})` : `<strong>${silt} ${unit}</strong> vs ${git} ${unit}`;
    return `<div class="b-row">
      <div class="b-top"><span class="b-name">${name}</span><span class="b-val">${note}</span></div>
      <div class="b-track"><div class="b-fill" style="width:${pct}%"></div></div>
    </div>`;
  }).join('');
}
renderBench('speed');
bindTabs(document.getElementById('bench-tabs'), (tab) => renderBench(tab.dataset.bench));

// ── 02 Snapshot DAG Lab ─────────────────────────────────────────────────────
const DAGS = {
  lane: {
    edges: [[90,115,245,115],[245,115,400,55],[400,55,565,55],[245,115,565,115],[565,55,720,115],[565,115,720,115]],
    nodes: [
      { x: 90,  y: 115, label: 's1', lane: 'main', id: '0c16ea3f8b92a14...', tree: '91ab2c44d0fe...', task: 'T1', agent: 'human', msg: 'baseline project', files: 'A main.go, A go.mod' },
      { x: 245, y: 115, label: 's2', lane: 'main', id: '3f82a91c0d4e771...', tree: '7e2188ac9012...', task: 'T1', agent: 'human', msg: 'add router', files: 'M main.go, A router.go' },
      { x: 400, y: 55,  label: 'a1', lane: 'agent/T2', id: '8b1d445c90fa123...', tree: '11c9e245ab30...', task: 'T2', agent: 'claude', msg: 'auth middleware', files: 'A auth.go' },
      { x: 565, y: 55,  label: 'a2', lane: 'agent/T2', id: 'd419f02a66ce809...', tree: '5289aa103ff1...', task: 'T2', agent: 'claude', msg: 'pkce verifier tests', files: 'A auth_test.go' },
      { x: 565, y: 115, label: 's3', lane: 'main', id: '7a02c88e1b4455d...', tree: 'c02b99301fa7...', task: 'T3', agent: 'human', msg: 'update README', files: 'M README.md' },
      { x: 720, y: 115, label: 'm1', lane: 'main', id: 'aba497fb122033b...', tree: 'e41a772819cc...', task: 'T2', agent: 'human', msg: 'merge agent/T2 (3-way LCA)', files: 'A auth.go, A auth_test.go' }
    ]
  },
  bisect: {
    edges: [[90,95,245,95],[245,95,400,95],[400,95,555,95],[555,95,710,95]],
    nodes: [
      { x: 90,  y: 95, label: 'good', lane: 'main', id: '12c8aa901b3f...', tree: 'aa01f93...', task: 'T1', agent: 'human', msg: 'pass: go test ./...', files: 'baseline clean', tag: 'ok' },
      { x: 245, y: 95, label: 'ok',   lane: 'main', id: '44d9102e7a8c...', tree: 'bb12c40...', task: 'T2', agent: 'claude', msg: 'pass: add cache', files: 'M cache.go', tag: 'ok' },
      { x: 400, y: 95, label: 'BAD!', lane: 'main', id: '7e1fac8ddaee...', tree: 'cc84e19...', task: 'T3', agent: 'codex', msg: 'FIRST BAD: race in parser', files: 'M parser.go', tag: 'bad' },
      { x: 555, y: 95, label: 'bad',  lane: 'main', id: '947d5da20f3d...', tree: 'dd02b11...', task: 'T4', agent: 'human', msg: 'fail: docs tweak', files: 'M docs/vcs.md', tag: 'bad' },
      { x: 710, y: 95, label: 'bad',  lane: 'main', id: 'e0ee117050fd...', tree: 'ee91a04...', task: 'T5', agent: 'human', msg: 'fail: head tip', files: 'M pack.go', tag: 'bad' }
    ]
  }
};

const dagSvg = document.getElementById('dag-svg');
const dagInsp = document.getElementById('dag-inspector');
function renderDAG(mode) {
  const data = DAGS[mode];
  const ns = 'http://www.w3.org/2000/svg';
  dagSvg.textContent = '';
  data.edges.forEach(([x1, y1, x2, y2]) => {
    const p = document.createElementNS(ns, 'path');
    const mx = (x1 + x2) / 2;
    p.setAttribute('d', `M${x1} ${y1} C${mx} ${y1} ${mx} ${y2} ${x2} ${y2}`);
    p.setAttribute('fill', 'none');
    p.setAttribute('stroke', 'var(--line)');
    p.setAttribute('stroke-width', '2');
    dagSvg.append(p);
  });
  function showNode(n) {
    dagInsp.innerHTML =
      `<div><strong>snapshot</strong> <span class="d-acc">${n.id}</span></div>` +
      `<div><strong>tree_hash</strong> ${n.tree}</div>` +
      `<div><strong>lane / actor</strong> ${n.lane} · ${n.agent} · ${n.task}</div>` +
      `<div><strong>message</strong> ${n.msg}</div>` +
      `<div><strong>changed</strong> ${n.files}</div>`;
  }
  data.nodes.forEach((n, idx) => {
    const g = document.createElementNS(ns, 'g');
    g.setAttribute('class', 'dag-node');
    const c = document.createElementNS(ns, 'circle');
    c.setAttribute('cx', n.x);
    c.setAttribute('cy', n.y);
    c.setAttribute('r', '18');
    c.setAttribute('fill', n.tag === 'bad' ? 'var(--bad)' : n.tag === 'ok' ? 'var(--ok)' : 'var(--bg)');
    c.setAttribute('fill-opacity', n.tag ? '0.2' : '1');
    c.setAttribute('stroke', n.tag === 'bad' ? 'var(--bad)' : n.tag === 'ok' ? 'var(--ok)' : 'var(--accent)');
    c.setAttribute('stroke-width', idx === data.nodes.length - 1 ? '2.5' : '1.5');
    const t = document.createElementNS(ns, 'text');
    t.setAttribute('x', n.x);
    t.setAttribute('y', n.y + 4);
    t.setAttribute('text-anchor', 'middle');
    t.setAttribute('fill', 'var(--fg)');
    t.setAttribute('font-family', 'var(--mono)');
    t.setAttribute('font-size', '10.5');
    t.textContent = n.label;
    g.append(c, t);
    g.addEventListener('click', () => showNode(n));
    dagSvg.append(g);
  });
  showNode(data.nodes[mode === 'bisect' ? 2 : data.nodes.length - 1]);
}
renderDAG('lane');
bindTabs(document.getElementById('dag-tabs'), (tab) => renderDAG(tab.dataset.dag));

// ── 03 SLPK3 Pack Lab ──────────────────────────────────────────────────────
const PACKS = {
  loose: { size: '3,968.3 KB', blobPct: 100, idxPct: 0, note: '588 separate gzip files · per-file 18B header · LZ77 resets every file', diff: 'baseline pre-pack', idx: '0 B (directory lookup)' },
  slpk2: { size: '3,103.6 KB', blobPct: 75, idxPct: 3.2, note: 'window-8 rolling chunk deltas + binary SLIX2 index', diff: '-864.7 KB (-21.8%) vs loose', idx: '~45 B/entry binary' },
  slpk3: { size: '2,732.7 KB', blobPct: 66.2, idxPct: 2.7, note: 'window-10 deltas + 2 MiB extension-grouped solid zlib blocks', diff: '-1,235.6 KB (-31.1%) · -124.3 KB smaller than .git (2,857.0 KB)', idx: 'SLIX3: 12 B/block + 46 B/entry' }
};
const packStage = document.getElementById('pack-stage');
function renderPack(k) {
  const p = PACKS[k];
  packStage.innerHTML =
    `<div class="pack-header">
       <div><div class="pack-size">${p.size}</div><div class="pack-delta">${p.diff}</div></div>
       <div style="color:var(--muted);font-size:12px">ekido-core · 588 files · .git = 2,857.0 KB</div>
     </div>
     <div class="pack-bar-wrap">
       <div class="pack-seg blobs" style="width:${p.blobPct}%"></div>
       <div class="pack-seg idx" style="width:${p.idxPct}%"></div>
     </div>
     <div class="pack-meta">
       <span><strong>layout:</strong> ${p.note}</span>
       <span><strong>index:</strong> ${p.idx}</span>
     </div>`;
}
renderPack('slpk3');
bindTabs(document.getElementById('pack-tabs'), (tab) => renderPack(tab.dataset.pack));

// ── 04 Agent Lanes Trace ────────────────────────────────────────────────────
const TRACES = {
  clean: [
    ['01 CLAIM', 'siltpm claim T2 --worker claude', 'exit 0 · lease token issued (use SILTPM_CLAIM_TOKEN env var)'],
    ['02 BRANCH', 'siltpm snap branch agent/T2', 'exit 0 · isolated lane created at main tip (working files intact)'],
    ['03 CHECKPOINT', 'siltpm snap save "auth middleware" --task T2 --agent claude', 'exit 0 · 64-hex SHA-256 snapshot linked to T2'],
    ['04 REVIEW', 'siltpm snap diff main agent/T2 --json', 'exit 0 · {"added":["auth.go"],"modified":[],"deleted":[]}'],
    ['05 MERGE', 'siltpm snap merge agent/T2 --agent human', 'exit 0 · clean 3-way LCA merge onto main']
  ],
  conflict: [
    ['01 CLAIM', 'siltpm claim T2 --worker codex', 'exit 0 · lease active; competing agents receive exit 4'],
    ['02 EDIT', 'both main and agent/T2 edit auth.go:42', 'diverging tips detected by 3-way LCA'],
    ['03 MERGE', 'siltpm snap merge agent/T2', 'exit 4 · conflict markers written (<<<<<<< ours / ======= / >>>>>>> theirs)'],
    ['04 GUARD', 'siltpm snap stash push', 'exit 4 · finish the pending merge with snap save or snap abort'],
    ['05 ABORT', 'siltpm snap abort --yes', 'exit 0 · pre-merge snapshot restored cleanly']
  ]
};
const traceSteps = document.getElementById('trace-steps');
const traceOut = document.getElementById('trace-out');
function renderTrace(mode) {
  const steps = TRACES[mode];
  traceSteps.innerHTML = steps.map(([label], i) =>
    `<button type="button" class="t-step" aria-pressed="${i === 0}" data-idx="${i}"><span class="num">${label.split(' ')[0]}</span>${label.split(' ').slice(1).join(' ')}</button>`
  ).join('');
  const btns = Array.from(traceSteps.querySelectorAll('.t-step'));
  function pick(i) {
    btns.forEach((b, j) => b.setAttribute('aria-pressed', String(j === i)));
    const [, cmd, out] = steps[i];
    traceOut.innerHTML = `<span class="c-p">$</span> ${cmd}\n<span class="${out.startsWith('exit 4') ? 'c-bad' : 'c-ok'}">${out}</span>`;
  }
  btns.forEach((b, i) => b.addEventListener('click', () => pick(i)));
  pick(0);
}
renderTrace('clean');
bindTabs(document.getElementById('lane-tabs'), (tab) => renderTrace(tab.dataset.lane));

// ── 05 Security Scenarios ───────────────────────────────────────────────────
const THREATS = [
  ['>50 MiB file omitted', 'exit 2', '$ siltpm snap save "checkpoint"\n\nexit 2:\nfile "huge.bin" (51 MiB) exceeds the 50 MiB snapshot limit — exclude it in .siltpmignore or track it with `siltpm snap lfs track`'],
  ['Cloned .siltpm/hooks/enabled', 'ignored', '$ # archive ships .siltpm/hooks/pre-save + enabled marker\n$ siltpm snap save "first"\n\nexit 0:\nRepo-local `enabled` file is IGNORED.\nTrust is read exclusively from SILTPM_HOME/trusted-hooks.json (outside the repo).'],
  ['Tampered trusted hook', 'exit 7', '$ # script edited after `siltpm snap hooks enable --yes`\n$ siltpm snap save "next"\n\nexit 7:\nhook pre-save.cmd changed since it was trusted; re-run `siltpm snap hooks enable --yes` to re-approve'],
  ['Dashboard on 0.0.0.0', 'exit 5', '$ siltpm serve --addr 0.0.0.0:8787\n\nexit 5:\nrefusing to bind dashboard on non-loopback address "0.0.0.0:8787" without --token-env'],
  ['Bundle zip bomb', 'exit 7', '$ siltpm bundle restore evil.siltbundle ./out --yes\n\nexit 7:\nbundle exceeds 1024 MiB total uncompressed limit (remote pulls capped at 2048 MiB)'],
  ['Submodule option injection', 'exit 2', '$ siltpm snap submodule add --evil deps/x --yes\n\nexit 2:\nsubmodule URL and path must not start with \'-\' (also passes `--` to git)']
];
const threatList = document.getElementById('threat-list');
const threatOut = document.getElementById('threat-out');
threatList.innerHTML = THREATS.map(([label, chip], i) =>
  `<button type="button" class="threat-btn" role="option" aria-selected="${i === 0}"><span>${label}</span><span class="exit-chip">${chip}</span></button>`
).join('');
const tBtns = Array.from(threatList.querySelectorAll('.threat-btn'));
function pickThreat(i) {
  tBtns.forEach((b, j) => b.setAttribute('aria-selected', String(j === i)));
  threatOut.textContent = THREATS[i][2];
}
tBtns.forEach((b, i) => b.addEventListener('click', () => pickThreat(i)));
pickThreat(0);

// ── 06 GitHub & CI ──────────────────────────────────────────────────────────
const GH_SNIPS = {
  import: '<span class="c-p">$</span> siltpm gh issues --state open --import\n<span class="c-ok">Imported 4 issue(s) (0 already tracked)</span>\n<span class="c-dim"># Re-running never duplicates — matched by gh:#N tag</span>',
  ci: '<span class="c-p">$</span> siltpm gh pr checks 18\n<span class="c-bad">exit 7: PR #18 has 1 failing CI check(s)</span>\n\n<span class="c-p">$</span> siltpm gh run log-failed\n<span class="c-bad">FAIL TestOAuthCallback (0.42s) — missing state verifier</span>',
  publish: '<span class="c-p">$</span> siltpm snap publish "Fix #12 validate OAuth state"\n<span class="c-ok">Published a19d4e2 -> origin/main</span>\n<span class="c-dim"># Auto-closed local task tagged gh:#12 and embedded Silt-Snapshot trailer</span>'
};
const ghOut = document.getElementById('gh-out');
ghOut.innerHTML = GH_SNIPS.import;
bindTabs(document.getElementById('gh-tabs'), (tab) => { ghOut.innerHTML = GH_SNIPS[tab.dataset.gh]; });

// ── 07 Interactive Sprint + Burndown ────────────────────────────────────────
const PLAN = [
  { id: 'T1', title: 'Schema & SQLite migration', hrs: 4, done: true },
  { id: 'T2', title: 'OAuth PKCE callback handler', hrs: 6, done: true },
  { id: 'T3', title: 'Integration tests', hrs: 5, done: false },
  { id: 'T4', title: 'Docs & release notes', hrs: 3, done: false }
];
const planTasks = document.getElementById('plan-tasks');
const planMetrics = document.getElementById('plan-metrics');
const burnSvg = document.getElementById('burn-svg');
function renderPlan() {
  const total = PLAN.reduce((s, t) => s + t.hrs, 0);
  const rem = PLAN.filter((t) => !t.done).reduce((s, t) => s + t.hrs, 0);
  const doneHrs = total - rem;
  planTasks.innerHTML = PLAN.map((t, i) =>
    `<button type="button" class="ptask${t.done ? ' is-done' : ''}" data-i="${i}"><span><span class="chk">${t.done ? '✓' : '○'}</span>${t.id} · ${t.title}</span><span class="meta">${t.hrs}h</span></button>`
  ).join('');
  planTasks.querySelectorAll('.ptask').forEach((b) => {
    b.addEventListener('click', () => {
      PLAN[+b.dataset.i].done = !PLAN[+b.dataset.i].done;
      renderPlan();
    });
  });
  planMetrics.innerHTML = `<span>remaining <strong>${rem}h</strong> / ${total}h</span><span>billable ($100/h) <strong>$${doneHrs * 100}</strong></span>`;
  // Draw crisp inline SVG ideal vs current burndown
  const x0 = 32, x1 = 400, y0 = 16, y1 = 128;
  const curY = y1 - (rem / total) * (y1 - y0);
  burnSvg.innerHTML =
    `<line x1="${x0}" y1="${y1}" x2="${x1}" y2="${y1}" stroke="var(--line)" stroke-width="1"/>` +
    `<line x1="${x0}" y1="${y0}" x2="${x0}" y2="${y1}" stroke="var(--line)" stroke-width="1"/>` +
    `<line x1="${x0}" y1="${y0}" x2="${x1}" y2="${y1}" stroke="var(--muted)" stroke-width="1.2" stroke-dasharray="4 4"/>` +
    `<polyline points="${x0},${y0} 180,${curY} ${x1},${curY}" fill="none" stroke="var(--accent)" stroke-width="2.2"/>` +
    `<circle cx="${x1}" cy="${curY}" r="4" fill="var(--accent)"/>` +
    `<text x="${x0}" y="${y1 + 14}" fill="var(--muted)" font-family="var(--mono)" font-size="10">day 1</text>` +
    `<text x="${x1 - 36}" y="${y1 + 14}" fill="var(--muted)" font-family="var(--mono)" font-size="10">day 14</text>` +
    `<text x="4" y="${y0 + 4}" fill="var(--muted)" font-family="var(--mono)" font-size="10">${total}h</text>` +
    `<text x="10" y="${y1 + 3}" fill="var(--muted)" font-family="var(--mono)" font-size="10">0h</text>`;
}
renderPlan();
