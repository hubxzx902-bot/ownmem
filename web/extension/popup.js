const form = document.querySelector('#save-form');
const searchForm = document.querySelector('#search-form');
const feedback = document.querySelector('[role=status]');
const access = document.querySelector('#access');
const serverInput = document.querySelector('#server');
const secret = document.querySelector('#token');
const rememberBox = document.querySelector('#remember-token');
const autoRecallBox = document.querySelector('#auto-recall');
const autoSyncBox = document.querySelector('#auto-sync');
const defaultProjectInput = document.querySelector('#default-project');
const syncMeta = document.querySelector('#sync-meta');
const openApp = document.querySelector('#open-app');
const hitsEl = document.querySelector('#hits');

Promise.all([
  chrome.storage.local.get(['status', 'server', 'persistedToken', 'autoRecall', 'autoSync', 'defaultProject', 'lastAutoSync']),
  chrome.storage.session.get('token'),
]).then(async ([loc, sess]) => {
  feedback.textContent = loc.status || '';
  const base = (loc.server || 'http://127.0.0.1:17836').replace(/\/+$/, '');
  serverInput.value = base;
  openApp.href = base + '/';
  rememberBox.checked = Boolean(loc.persistedToken);
  autoRecallBox.checked = loc.autoRecall !== false;
  autoSyncBox.checked = loc.autoSync !== false;
  defaultProjectInput.value = loc.defaultProject || '';
  syncMeta.textContent = loc.lastAutoSync || '已就绪：刷新已打开的 Gemini 标签页即可自动同步';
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

chrome.storage.onChanged.addListener((changes, area) => {
  if (area === 'local' && changes.lastAutoSync) {
    syncMeta.textContent = changes.lastAutoSync.newValue || '';
  }
});

function saveAutoPrefs() {
  chrome.storage.local.set({
    autoRecall: autoRecallBox.checked,
    autoSync: autoSyncBox.checked,
    defaultProject: defaultProjectInput.value.trim(),
  });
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
