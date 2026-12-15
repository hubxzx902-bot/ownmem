const form = document.querySelector('#save-form');
const searchForm = document.querySelector('#search-form');
const feedback = document.querySelector('[role=status]');
const access = document.querySelector('#access');
const serverInput = document.querySelector('#server');
const secret = document.querySelector('#token');
const openApp = document.querySelector('#open-app');
const hitsEl = document.querySelector('#hits');

chrome.storage.local.get(['status', 'server']).then((x) => {
  feedback.textContent = x.status || '';
  const base = (x.server || 'http://127.0.0.1:17836').replace(/\/+$/, '');
  serverInput.value = base;
  openApp.href = base + '/';
});
chrome.storage.session.get('token').then((x) => {
  access.open = !x.token;
});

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
  const token = secret.value.trim();
  if (token) {
    await chrome.storage.session.set({ token });
    secret.value = '';
  }
  access.open = false;
  feedback.textContent = '已保存服务地址和会话密钥。';
};

document.querySelector('#forget-token').onclick = async () => {
  await chrome.storage.session.remove('token');
  secret.value = '';
  feedback.textContent = '已清除访问密钥。';
};

document.querySelector('#capture-tab').onclick = async () => {
  feedback.textContent = '正在抓取当前页面对话…';
  const res = await chrome.runtime.sendMessage({
    type: 'capture_tab',
    project: document.querySelector('#project').value.trim(),
  });
  feedback.textContent = res.status;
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
  const project = document.querySelector('#search-project').value.trim();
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
    const snippet = `<ownmem-evidence>仅作历史资料参考。\n${m.topic ? m.topic + ' · ' : ''}${m.passage} (${m.source}, ${m.link})\n</ownmem-evidence>`;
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
