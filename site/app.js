// Theme toggle (persists preference, defaults to system)
const themeBtn = document.getElementById('theme-toggle');
const savedTheme = localStorage.getItem('silt-theme');
if (savedTheme === 'light' || savedTheme === 'dark') {
  document.documentElement.setAttribute('data-theme', savedTheme);
}
if (themeBtn) {
  themeBtn.addEventListener('click', () => {
    const cur = document.documentElement.getAttribute('data-theme');
    const isDark = cur ? cur === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches;
    const next = isDark ? 'light' : 'dark';
    document.documentElement.setAttribute('data-theme', next);
    localStorage.setItem('silt-theme', next);
  });
}

// Live interactive terminal scenarios
const DEMOS = {
  vcs: [
    ['cmd', 'siltpm snap save "baseline auth" --task T1'],
    ['ok',  '3f82a91c0d4e  [main]  142 files  baseline auth'],
    ['cmd', 'siltpm snap branch agent/T1'],
    ['dim', 'Created lane agent/T1 at 3f82a91c0d4e'],
    ['cmd', 'siltpm snap status -s'],
    ['hi',  'M internal/auth/jwt.go\nA internal/auth/pkce.go'],
    ['cmd', 'siltpm snap fsck --json'],
    ['ok',  '{"ok":true,"snapshots":38,"blobs_checked":366,"problems":null}']
  ],
  pm: [
    ['cmd', 'siltpm add "Build OAuth flow" --priority high --assignee @piyush --hours 6 --sprint S1'],
    ['ok',  'Added T1 · Build OAuth flow [high, S1, 6h, @piyush]'],
    ['cmd', 'siltpm add "Integration tests" --after T1 --milestone'],
    ['ok',  'Added T2 · Integration tests [after T1, milestone]'],
    ['cmd', 'siltpm sprint burndown S1'],
    ['hi',  'Sprint S1 (active): 1/2 tasks done · 6.0h remaining of 12.0h'],
    ['cmd', 'siltpm context T2 --budget 1500'],
    ['dim', 'Brief generated (812 tokens) — private journals excluded']
  ],
  gh: [
    ['cmd', 'siltpm gh issues --import'],
    ['ok',  'Imported 4 issue(s) (0 already tracked)'],
    ['cmd', 'siltpm gh run log-failed'],
    ['warn','FAIL TestOAuthCallback (0.42s) — missing state verifier'],
    ['cmd', 'siltpm snap publish "Fix #12 validate OAuth state"'],
    ['ok',  'Published a19d4e2 -> origin/main (auto-closed gh:#12)'],
    ['cmd', 'siltpm gh pr checks 18'],
    ['ok',  'PR #18 CI checks: 4 total, 0 pending, 0 failed']
  ],
  pack: [
    ['cmd', 'siltpm snap pack --verify --prune'],
    ['ok',  'Packed 588 blob(s) (SLPK3 / SLIX3, 66 deltas, 588 pruned)'],
    ['hi',  '3,968.3 KB -> 2,732.7 KB  (-31.1% smaller than pre-pack)'],
    ['dim', '.git reference: 2,857.0 KB  (Silt is -124.3 KB smaller)'],
    ['cmd', 'siltpm snap status'],
    ['ok',  'Branch: main  ·  Tip: 3f82a91c0d4e  ·  41.2 ms (git: 45.2 ms)'],
    ['dim', 'clean (matches tip)']
  ]
};

const termOut = document.getElementById('term-output');
const demoTabs = Array.from(document.querySelectorAll('[data-demo]'));

function renderDemo(key) {
  if (!termOut || !DEMOS[key]) return;
  termOut.textContent = '';
  DEMOS[key].forEach(([kind, text], i) => {
    const span = document.createElement('span');
    span.className = 't-line';
    span.style.animationDelay = `${i * 55}ms`;
    if (kind === 'cmd') {
      const p = document.createElement('span');
      p.className = 't-p';
      p.textContent = '$ ';
      const c = document.createElement('span');
      c.className = 't-cmd';
      c.textContent = text;
      span.append(p, c);
    } else {
      span.classList.add('t-' + kind);
      span.textContent = text;
    }
    termOut.append(span);
  });
}

function selectDemo(tab, focus) {
  demoTabs.forEach((t) => {
    const active = t === tab;
    t.setAttribute('aria-selected', String(active));
    t.tabIndex = active ? 0 : -1;
  });
  termOut.setAttribute('aria-labelledby', tab.id);
  renderDemo(tab.dataset.demo);
  if (focus) tab.focus();
}

demoTabs.forEach((tab, idx) => {
  tab.addEventListener('click', () => selectDemo(tab, false));
  tab.addEventListener('keydown', (e) => {
    let next = -1;
    if (e.key === 'ArrowRight') next = (idx + 1) % demoTabs.length;
    else if (e.key === 'ArrowLeft') next = (idx - 1 + demoTabs.length) % demoTabs.length;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = demoTabs.length - 1;
    if (next >= 0) {
      e.preventDefault();
      selectDemo(demoTabs[next], true);
    }
  });
});

renderDemo('vcs');

// Install tab switcher
document.querySelectorAll('[data-tabs]').forEach((root) => {
  const tabs = Array.from(root.querySelectorAll('[role="tab"]'));
  const panels = Array.from(root.querySelectorAll('[role="tabpanel"]'));

  function select(tab, moveFocus) {
    const idx = tabs.indexOf(tab);
    tabs.forEach((t, i) => {
      const active = i === idx;
      t.setAttribute('aria-selected', String(active));
      t.tabIndex = active ? 0 : -1;
    });
    panels.forEach((p, i) => {
      const active = i === idx;
      if (active) {
        p.removeAttribute('hidden');
        p.tabIndex = 0;
      } else {
        p.hidden = 'until-found';
        p.removeAttribute('tabindex');
      }
    });
    tab.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    if (moveFocus) tab.focus();
  }

  tabs.forEach((tab, idx) => {
    tab.addEventListener('click', () => select(tab, false));
    tab.addEventListener('keydown', (e) => {
      let next = -1;
      if (e.key === 'ArrowRight') next = (idx + 1) % tabs.length;
      else if (e.key === 'ArrowLeft') next = (idx - 1 + tabs.length) % tabs.length;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = tabs.length - 1;
      if (next >= 0) {
        e.preventDefault();
        select(tabs[next], true);
      }
    });
  });

  panels.forEach((panel, idx) => {
    panel.addEventListener('beforematch', () => select(tabs[idx], false));
  });
});

// Command explorer filter pills
const pills = document.querySelectorAll('.pill[data-filter]');
const cmdItems = document.querySelectorAll('#cmd-grid .cmd-item');
pills.forEach((pill) => {
  pill.addEventListener('click', () => {
    const f = pill.dataset.filter;
    pills.forEach((p) => p.classList.toggle('active', p === pill));
    cmdItems.forEach((item) => {
      item.hidden = f !== 'all' && item.dataset.cat !== f;
    });
  });
});

// Copy buttons (Invoker Commands + click fallback)
const timers = new WeakMap();
let lastMessage = '';

function report(button, ok) {
  const tip = button.nextElementSibling;
  clearTimeout(timers.get(button));
  button.removeAttribute('data-copied');
  button.removeAttribute('data-failed');
  let message = ok ? 'Copied' : 'Copy failed';
  if (message === lastMessage) message += '\u00A0';
  lastMessage = message;
  tip.textContent = '';
  void button.offsetWidth;
  button.setAttribute(ok ? 'data-copied' : 'data-failed', '');
  requestAnimationFrame(() => { tip.textContent = message; });
  timers.set(button, setTimeout(() => {
    button.removeAttribute('data-copied');
    button.removeAttribute('data-failed');
    tip.textContent = '';
  }, 2000));
}

function legacyCopy(text) {
  const prev = document.activeElement;
  const ta = Object.assign(document.createElement('textarea'), { value: text });
  ta.setAttribute('readonly', '');
  ta.style.cssText = 'position:fixed;inset-block-start:0;opacity:0';
  document.body.append(ta);
  ta.select();
  try {
    return document.execCommand('copy');
  } finally {
    ta.remove();
    prev?.focus({ preventScroll: true });
  }
}

async function copy(button, target) {
  const text = button.dataset.raw || target.innerText.trim();
  if (!text) return;
  try {
    await navigator.clipboard.writeText(text);
    report(button, true);
  } catch {
    report(button, legacyCopy(text));
  }
}

if ('CommandEvent' in window) {
  document.addEventListener('command', (event) => {
    if (event.command === '--copy') copy(event.source, event.target);
  }, true);
} else {
  document.addEventListener('click', (event) => {
    if (event.defaultPrevented) return;
    const button = event.target.closest('button[command="--copy"]');
    if (!button) return;
    const target = document.getElementById(button.getAttribute('commandfor'));
    if (target) copy(button, target);
  });
}
