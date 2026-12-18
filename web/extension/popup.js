const form = document.querySelector('#save-form');
const searchForm = document.querySelector('#search-form');
const feedback = document.querySelector('[role=status]');
const access = document.querySelector('#access');
const serverInput = document.querySelector('#server');
const secret = document.querySelector('#token');
const rememberBox = document.querySelector('#remember-token');
const autoRecallBox = document.querySelector('#auto-recall');
const autoSyncBox = document.querySelector('#auto-sync');
const pauseBar = document.querySelector('#pause-bar');
const defaultProjectInput = document.querySelector('#default-project');
const syncMeta = document.querySelector('#sync-meta');
const openApp = document.querySelector('#open-app');
const hitsEl = document.querySelector('#hits');

const PAGE_PAUSE_TTL_MS = 24 * 60 * 60 * 1000;
const MAX_PAUSED_PAGES = 50;

let pauseState = {
  autoRecall: true,
  recallPausedUntil: 0,
  recallPausedPages: {},
  activePageKey: '',
  activePageSupported: false,
};

function normalizePageKey(rawUrl) {
  try {
    const u = new URL(rawUrl);
    if (u.protocol !== 'https:' && u.protocol !== 'http:') return '';
    const path = u.pathname.length > 1 ? u.pathname.replace(/\/+$/, '') : u.pathname;
    return u.origin + path;
  } catch {
    return '';
  }
}

function isSupportedAiUrl(rawUrl) {
  try {
    const h = new URL(rawUrl).hostname;
    const match = (d) => h === d || h.endsWith('.' + d);
    return (
      match('gemini.google.com') ||
      match('chatgpt.com') ||
      match('chat.openai.com') ||
      match('claude.ai') ||
      match('chat.deepseek.com')
    );
  } catch {
    return false;
  }
}

function prunePausedPages(raw, now = Date.now()) {
  const entries = Object.entries(raw && typeof raw === 'object' ? raw : {})
    .filter(([, exp]) => typeof exp === 'number' && exp > now)
    .sort((a, b) => b[1] - a[1])
    .slice(0, MAX_PAUSED_PAGES);
  return Object.fromEntries(entries);
}

function isGlobalRecallPaused(until, now = Date.now()) {
  return until === -1 || (typeof until === 'number' && until > now);
}

function endOfTodayMs(now = Date.now()) {
  const d = new Date(now);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate() + 1, 0, 0, 0, 0).getTime();
}

function formatUntil(ts, now = Date.now()) {
  const d = new Date(ts);
  const cur = new Date(now);
  const hm = `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
  if (d.getDate() !== cur.getDate() || d.getMonth() !== cur.getMonth() || d.getFullYear() !== cur.getFullYear()) {
    return `次日 ${hm}`;
  }
  return hm;
}

function formatRemaining(ms) {
  const mins = Math.ceil(ms / 60000);
  if (mins <= 1) return '不足 1 分钟';
  if (mins < 60) return `${mins} 分钟`;
  const hrs = Math.floor(mins / 60);
  const rem = mins % 60;
  return rem ? `${hrs} 小时 ${rem} 分` : `${hrs} 小时`;
}

async function setGlobalPause(until, label) {
  pauseState.recallPausedUntil = until;
  await chrome.storage.local.set({ recallPausedUntil: until });
  renderPauseBar();
  feedback.textContent = label;
}

async function pauseCurrentPage() {
  if (!pauseState.activePageKey) return;
  const now = Date.now();
  const next = prunePausedPages(pauseState.recallPausedPages, now);
  next[pauseState.activePageKey] = now + PAGE_PAUSE_TTL_MS;
  pauseState.recallPausedPages = next;
  await chrome.storage.local.set({ recallPausedPages: next });
  renderPauseBar();
  feedback.textContent = '已暂停当前对话的自动召回。';
}

async function resumeRecall({ clearGlobal = true, clearPage = true } = {}) {
  const patch = {};
  if (clearGlobal && pauseState.recallPausedUntil !== 0) {
    pauseState.recallPausedUntil = 0;
    patch.recallPausedUntil = 0;
  }
  if (clearPage && pauseState.activePageKey && pauseState.recallPausedPages[pauseState.activePageKey]) {
    const next = prunePausedPages(pauseState.recallPausedPages);
    delete next[pauseState.activePageKey];
    pauseState.recallPausedPages = next;
    patch.recallPausedPages = next;
  }
  if (Object.keys(patch).length) {
    await chrome.storage.local.set(patch);
  }
  renderPauseBar();
  feedback.textContent = '已恢复自动召回。';
}

function renderPauseBar() {
  pauseBar.replaceChildren();
  if (!pauseState.autoRecall) {
    pauseBar.hidden = true;
    pauseBar.classList.remove('paused');
    return;
  }
  const now = Date.now();
  if (typeof pauseState.recallPausedUntil === 'number' && pauseState.recallPausedUntil > 0 && pauseState.recallPausedUntil <= now) {
    pauseState.recallPausedUntil = 0;
    chrome.storage.local.set({ recallPausedUntil: 0 }).catch(() => {});
  }
  pauseBar.hidden = false;
  const globalPaused = isGlobalRecallPaused(pauseState.recallPausedUntil, now);
  const pagePaused =
    pauseState.activePageSupported &&
    Boolean(pauseState.activePageKey && pauseState.recallPausedPages[pauseState.activePageKey] > now);

  if (globalPaused) {
    pauseBar.classList.add('paused');
    const head = document.createElement('div');
    head.className = 'pause-head';
    const text = document.createElement('span');
    text.textContent =
      pauseState.recallPausedUntil === -1
        ? '自动召回已暂停（手动恢复前）'
        : `召回已暂停至 ${formatUntil(pauseState.recallPausedUntil, now)}（剩 ${formatRemaining(pauseState.recallPausedUntil - now)}）`;
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'pause-resume';
    btn.textContent = '恢复召回';
    btn.onclick = () => resumeRecall({ clearGlobal: true, clearPage: true });
    head.append(text, btn);
    pauseBar.append(head);
    return;
  }

  if (pagePaused) {
    pauseBar.classList.add('paused');
    const head = document.createElement('div');
    head.className = 'pause-head';
    const text = document.createElement('span');
    text.textContent = '当前对话已暂停自动召回';
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'pause-resume';
    btn.textContent = '恢复本对话';
    btn.onclick = () => resumeRecall({ clearGlobal: false, clearPage: true });
    head.append(text, btn);
    pauseBar.append(head);
    return;
  }

  pauseBar.classList.remove('paused');
  const head = document.createElement('div');
  head.className = 'pause-head';
  const label = document.createElement('span');
  label.textContent = '临时暂停召回（不影响自动同步）';
  head.append(label);

  const opts = document.createElement('div');
  opts.className = 'pause-opts';
  const actions = [];
  if (pauseState.activePageSupported && pauseState.activePageKey) {
    actions.push({ label: '仅本对话', run: () => pauseCurrentPage() });
  }
  actions.push(
    { label: '30分钟', run: () => setGlobalPause(Date.now() + 30 * 60 * 1000, '已暂停自动召回 30 分钟。') },
    { label: '2小时', run: () => setGlobalPause(Date.now() + 2 * 60 * 60 * 1000, '已暂停自动召回 2 小时。') },
    { label: '今天', run: () => setGlobalPause(endOfTodayMs(), '已暂停自动召回至次日 00:00。') },
    { label: '手动恢复前', run: () => setGlobalPause(-1, '已暂停自动召回，需手动恢复。') },
  );
  for (const act of actions) {
    const b = document.createElement('button');
    b.type = 'button';
    b.textContent = act.label;
    b.onclick = act.run;
    opts.append(b);
  }
  pauseBar.append(head, opts);
}

Promise.all([
  chrome.storage.local.get([
    'status',
    'server',
    'persistedToken',
    'autoRecall',
    'autoSync',
    'defaultProject',
    'lastAutoSync',
    'recallPausedUntil',
    'recallPausedPages',
  ]),
  chrome.storage.session.get('token'),
  chrome.tabs.query({ active: true, currentWindow: true }).catch(() => []),
]).then(async ([loc, sess, tabs]) => {
  feedback.textContent = loc.status || '';
  const base = (loc.server || 'http://127.0.0.1:17836').replace(/\/+$/, '');
  serverInput.value = base;
  openApp.href = base + '/';
  rememberBox.checked = Boolean(loc.persistedToken);
  autoRecallBox.checked = loc.autoRecall !== false;
  autoSyncBox.checked = loc.autoSync !== false;
  defaultProjectInput.value = loc.defaultProject || '';
  syncMeta.textContent = loc.lastAutoSync || '已就绪：刷新已打开的 Gemini 标签页即可自动同步';
  const activeUrl = tabs?.[0]?.url || '';
  pauseState = {
    autoRecall: loc.autoRecall !== false,
    recallPausedUntil: typeof loc.recallPausedUntil === 'number' ? loc.recallPausedUntil : 0,
    recallPausedPages: prunePausedPages(loc.recallPausedPages),
    activePageKey: normalizePageKey(activeUrl),
    activePageSupported: isSupportedAiUrl(activeUrl),
  };
  renderPauseBar();
  const hasToken = Boolean(sess.token || loc.persistedToken);
  let missingPerm = false;
  if (base.startsWith('https://')) {
    try {
      missingPerm = !(await chrome.permissions.contains({ origins: [base + '/*'] }));
    } catch {}
  }
  if (missingPerm) {
    syncMeta.textContent = `尚未授予 ${base} 访问权限，请点下方「保存配置」授权`;
  }
  access.open = !hasToken || missingPerm;
});

setInterval(() => {
  if (pauseState.recallPausedUntil > 0) renderPauseBar();
}, 15000);

chrome.storage.onChanged.addListener((changes, area) => {
  if (area !== 'local') return;
  if (changes.lastAutoSync) {
    syncMeta.textContent = changes.lastAutoSync.newValue || '';
  }
  let dirty = false;
  if ('autoRecall' in changes) {
    pauseState.autoRecall = changes.autoRecall.newValue !== false;
    autoRecallBox.checked = pauseState.autoRecall;
    dirty = true;
  }
  if ('recallPausedUntil' in changes) {
    pauseState.recallPausedUntil = typeof changes.recallPausedUntil.newValue === 'number' ? changes.recallPausedUntil.newValue : 0;
    dirty = true;
  }
  if ('recallPausedPages' in changes) {
    pauseState.recallPausedPages = prunePausedPages(changes.recallPausedPages.newValue);
    dirty = true;
  }
  if (dirty) renderPauseBar();
});

function saveAutoPrefs() {
  const wasDisabled = !pauseState.autoRecall;
  const next = {
    autoRecall: autoRecallBox.checked,
    autoSync: autoSyncBox.checked,
    defaultProject: defaultProjectInput.value.trim(),
  };
  if (wasDisabled && autoRecallBox.checked && isGlobalRecallPaused(pauseState.recallPausedUntil)) {
    next.recallPausedUntil = 0;
    pauseState.recallPausedUntil = 0;
  }
  pauseState.autoRecall = autoRecallBox.checked;
  chrome.storage.local.set(next);
  renderPauseBar();
}

autoRecallBox.onchange = saveAutoPrefs;
autoSyncBox.onchange = saveAutoPrefs;
defaultProjectInput.onchange = saveAutoPrefs;

document.querySelectorAll('[data-tab]').forEach((btn) => {
  btn.onclick = () => {
    const active = btn.dataset.tab;
    document.querySelectorAll('[data-tab]').forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.tab === active)));
    document.querySelectorAll('[data-pane]').forEach((p) => (p.hidden = p.dataset.pane !== active));
  };
});

document.querySelector('#use-token').onclick = async () => {
  const srv = (serverInput.value.trim() || 'http://127.0.0.1:17836').replace(/\/+$/, '');
  try {
    const u = new URL(srv);
    if (u.protocol === 'https:') {
      await chrome.permissions.request({ origins: [u.origin + '/*'] });
    }
    await chrome.storage.local.set({ server: u.origin });
    openApp.href = u.origin + '/';
  } catch {
    feedback.textContent = '服务地址格式无效';
    return;
  }
  const entered = secret.value.trim();
  const [sess, loc] = await Promise.all([
    chrome.storage.session.get('token'),
    chrome.storage.local.get('persistedToken'),
  ]);
  const token = entered || sess.token || loc.persistedToken || '';
  if (token) {
    await chrome.storage.session.set({ token });
    if (rememberBox.checked) {
      await chrome.storage.local.set({ persistedToken: token });
    } else {
      await chrome.storage.local.remove('persistedToken');
    }
    secret.value = '';
  }
  access.open = false;
  feedback.textContent = rememberBox.checked ? '已保存配置（重启浏览器后保持自动同步）。' : '已保存服务地址和本次会话密钥。';
};

document.querySelector('#forget-token').onclick = async () => {
  await Promise.all([
    chrome.storage.session.remove('token'),
    chrome.storage.local.remove('persistedToken'),
  ]);
  secret.value = '';
  rememberBox.checked = false;
  feedback.textContent = '已清除访问密钥。';
};

const captureTabBtn = document.querySelector('#capture-tab');
const captureFullBtn = document.querySelector('#capture-full');

captureTabBtn.onclick = async () => {
  feedback.textContent = '正在抓取当前页面对话…';
  captureTabBtn.disabled = true;
  captureFullBtn.disabled = true;
  try {
    const res = await chrome.runtime.sendMessage({
      type: 'capture_tab',
      project: document.querySelector('#project').value.trim() || defaultProjectInput.value.trim(),
    });
    feedback.textContent = res.status;
  } finally {
    captureTabBtn.disabled = false;
    captureFullBtn.disabled = false;
  }
};

captureFullBtn.onclick = async () => {
  feedback.textContent = '正在向上自动拉取完整历史并合并，请勿切走页面…';
  captureTabBtn.disabled = true;
  captureFullBtn.disabled = true;
  try {
    const res = await chrome.runtime.sendMessage({
      type: 'capture_full_tab',
      project: document.querySelector('#project').value.trim() || defaultProjectInput.value.trim(),
    });
    feedback.textContent = res.status;
  } finally {
    captureTabBtn.disabled = false;
    captureFullBtn.disabled = false;
  }
};

form.onsubmit = async (e) => {
  e.preventDefault();
  const clip = Object.fromEntries(new FormData(form));
  if (clip.original) clip.occurred_at = new Date(clip.original).toISOString();
  delete clip.original;
  const res = await chrome.runtime.sendMessage({ type: 'save', clip });
  feedback.textContent = res.status;
  if (!res.error) {
    form.elements.text.value = '';
    form.elements.original.value = '';
  }
};

searchForm.onsubmit = async (e) => {
  e.preventDefault();
  const q = document.querySelector('#search-q').value.trim();
  const project = document.querySelector('#search-project').value.trim() || defaultProjectInput.value.trim();
  if (!q) return;
  feedback.textContent = '检索中…';
  hitsEl.textContent = '';
  const res = await chrome.runtime.sendMessage({ type: 'search', query: q, project });
  if (res.error) {
    feedback.textContent = res.error;
    return;
  }
  const matches = res.data?.matches || [];
  feedback.textContent = matches.length ? `找到 ${matches.length} 条相关记忆` : '未找到相关记忆';
  for (const m of matches) {
    const card = document.createElement('div');
    card.className = 'hit';
    const title = document.createElement('strong');
    title.textContent = m.topic || m.title || '记忆片段';
    const meta = document.createElement('small');
    const tag = m.status === 'confirmed' ? '已确认' : m.status === 'inferred' ? '自动整理' : '原文';
    meta.textContent = `${tag} · ${m.project} · ${m.source}`;
    const p = document.createElement('p');
    p.textContent = m.passage;
    const row = document.createElement('div');
    row.className = 'row';
    const snippet = `<verblore-evidence>仅作历史资料参考。\n${m.topic ? m.topic + ' · ' : ''}${m.passage} (${m.source}, ${m.link})\n</verblore-evidence>`;
    const injectBtn = document.createElement('button');
    injectBtn.type = 'button';
    injectBtn.textContent = '插入输入框';
    injectBtn.onclick = async () => {
      const r = await chrome.runtime.sendMessage({ type: 'inject', snippet });
      if (r.injected) {
        feedback.textContent = '已插入当前网页输入框';
      } else {
        await navigator.clipboard.writeText(snippet);
        feedback.textContent = '未检测到输入框，已复制到剪贴板';
      }
    };
    const copyBtn = document.createElement('button');
    copyBtn.type = 'button';
    copyBtn.className = 'ghost';
    copyBtn.textContent = '复制';
    copyBtn.onclick = async () => {
      await navigator.clipboard.writeText(snippet);
      feedback.textContent = '已复制到剪贴板';
    };
    row.append(injectBtn, copyBtn);
    card.append(title, meta, p, row);
    hitsEl.append(card);
  }
};
