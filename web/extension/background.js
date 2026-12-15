const DEFAULT_BASE = 'http://127.0.0.1:17836';

chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.removeAll(() =>
    chrome.contextMenus.create({
      id: 'ownmem-save',
      title: '保存所选文字到 Ownmem',
      contexts: ['selection'],
    }),
  );
});

function sourceOf(link) {
  try {
    const h = new URL(link).hostname;
    const match = (domain) => h === domain || h.endsWith('.' + domain);
    if (match('chatgpt.com') || match('chat.openai.com')) return 'ChatGPT';
    if (match('gemini.google.com')) return 'Gemini';
    if (match('notebooklm.google.com')) return 'NotebookLM';
    if (match('claude.ai')) return 'Claude';
    if (match('deepseek.com')) return 'DeepSeek';
    if (match('antigravity.google')) return 'Antigravity';
  } catch {}
  return '网页';
}

function cleanBase(raw) {
  const s = (raw || '').trim().replace(/\/+$/, '');
  if (!s) return DEFAULT_BASE;
  const u = new URL(s);
  const local = u.hostname === '127.0.0.1' || u.hostname === 'localhost';
  if (u.protocol !== 'https:' && !(u.protocol === 'http:' && local)) {
    throw Error('远程服务必须使用 https:// 地址');
  }
  return u.origin;
}

async function getConfig() {
  const [{ token }, { server }] = await Promise.all([
    chrome.storage.session.get('token'),
    chrome.storage.local.get('server'),
  ]);
  return { token: token || '', base: cleanBase(server) };
}

async function apiPost(path, body) {
  const { token, base } = await getConfig();
  if (!token) throw Error('请在扩展弹窗中设置本次浏览器会话的访问密钥。');
  const response = await fetch(base + path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token },
    body: JSON.stringify(body),
    redirect: 'error',
    credentials: 'omit',
  });
  const data = await response.json();
  if (!response.ok) throw Error(data.error || '请求失败');
  return data;
}

async function storeClip(doc) {
  const data = await apiPost('/api/clip', doc);
  return data.skipped ? '内容已存在' : data.updated ? '已更新到记忆库' : '已保存到记忆库';
}

async function report(ok, text) {
  await chrome.action.setBadgeText({ text: ok ? '✓' : '!' });
  await chrome.action.setBadgeBackgroundColor({ color: ok ? '#564dc5' : '#bd334d' });
  await chrome.storage.local.set({ status: text });
}

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (info.menuItemId !== 'ownmem-save' || !info.selectionText) return;
  try {
    const dest = new URL(info.pageUrl);
    if (!['https:', 'http:'].includes(dest.protocol)) throw Error('只支持网页文字');
    dest.search = '';
    dest.hash = '';
    dest.username = '';
    dest.password = '';
    const msg = await storeClip({
      source: sourceOf(dest.href),
      title: [...(tab.title || '网页摘录')].slice(0, 180).join(''),
      text: info.selectionText,
      url: dest.href,
    });
    await report(true, msg);
  } catch {
    await report(false, '未保存，请检查服务地址和扩展弹窗中的访问密钥。');
  }
});

// Extract visible multi-turn chat messages from supported Web AI DOMs.
function scrapeActivePage() {
  const host = location.hostname;
  const turns = [];
  const push = (role, text) => {
    const clean = (text || '').replace(/\u00a0/g, ' ').replace(/\n{3,}/g, '\n\n').trim();
    if (clean) turns.push({ role, text: clean });
  };
  if (host.includes('chatgpt.com') || host.includes('chat.openai.com')) {
    document.querySelectorAll('[data-message-author-role]').forEach((el) => {
      const r = el.getAttribute('data-message-author-role');
      if (r === 'user' || r === 'assistant') push(r, el.innerText);
    });
  } else if (host.includes('gemini.google.com')) {
    document.querySelectorAll('user-query, model-response').forEach((el) => {
      push(el.tagName.toLowerCase() === 'user-query' ? 'user' : 'assistant', el.innerText);
    });
  } else if (host.includes('claude.ai')) {
    document.querySelectorAll('[data-testid="user-message"], .font-claude-response, [data-testid="assistant-message"]').forEach((el) => {
      const isUser = el.getAttribute('data-testid') === 'user-message';
      push(isUser ? 'user' : 'assistant', el.innerText);
    });
  } else if (host.includes('deepseek.com')) {
    document.querySelectorAll('.fbb737a4, .ds-markdown').forEach((el) => {
      push(el.classList.contains('ds-markdown') ? 'assistant' : 'user', el.innerText);
    });
  }
  const url = location.origin + location.pathname;
  if (turns.length >= 2) {
    const md = turns.map((t) => (t.role === 'user' ? '## 用户\n' : '## 助手\n') + t.text).join('\n\n');
    return { title: document.title || '网页对话', url, text: md, turns: turns.length };
  }
  const sel = window.getSelection()?.toString().trim();
  const fallback = sel || (document.querySelector('main')?.innerText || document.body?.innerText || '').trim().slice(0, 16000);
  return { title: document.title || '网页摘录', url, text: fallback, turns: 1 };
}

function injectIntoActiveInput(snippet) {
  const candidates = [
    document.activeElement,
    document.querySelector('#prompt-textarea'),
    document.querySelector('div.ql-editor[contenteditable="true"]'),
    document.querySelector('div[contenteditable="true"][role="textbox"]'),
    document.querySelector('textarea'),
  ].filter(Boolean);
  for (const el of candidates) {
    if (el.tagName === 'TEXTAREA' || (el.tagName === 'INPUT' && el.type === 'text')) {
      const prefix = el.value ? el.value + '\n\n' : '';
      el.value = prefix + snippet;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.focus();
      return true;
    }
    if (el.isContentEditable) {
      el.focus();
      document.execCommand('insertText', false, (el.innerText.trim() ? '\n\n' : '') + snippet);
      return true;
    }
  }
  return false;
}

chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  if (sender.id !== chrome.runtime.id) return;
  if (msg.type === 'save') {
    storeClip(msg.clip)
      .then((status) => {
        report(true, status);
        reply({ status });
      })
      .catch((e) => reply({ status: e.message || '保存失败', error: true }));
    return true;
  }
  if (msg.type === 'capture_tab') {
    (async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      if (!tab?.id || !tab.url || !/^https?:/.test(tab.url)) throw Error('当前标签页不支持抓取');
      const [{ result }] = await chrome.scripting.executeScript({ target: { tabId: tab.id }, func: scrapeActivePage });
      if (!result?.text) throw Error('未在当前页面识别到正文');
      const status = await storeClip({
        source: sourceOf(result.url),
        project: msg.project || '',
        kind: '研究',
        title: [...result.title].slice(0, 180).join(''),
        text: result.text,
        url: result.url,
      });
      await report(true, status);
      reply({ status: `${status}（${result.turns} 段）` });
    })().catch((e) => reply({ status: e.message || '抓取失败', error: true }));
    return true;
  }
  if (msg.type === 'search') {
    apiPost('/api/clip/search', { query: msg.query, project: msg.project || '', limit: 5 })
      .then((data) => reply({ data }))
      .catch((e) => reply({ error: e.message || '检索失败' }));
    return true;
  }
  if (msg.type === 'inject') {
    (async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      if (!tab?.id) throw Error('找不到当前标签页');
      const [{ result }] = await chrome.scripting.executeScript({
        target: { tabId: tab.id },
        func: injectIntoActiveInput,
        args: [msg.snippet],
      });
      reply({ injected: !!result });
    })().catch(() => reply({ injected: false }));
    return true;
  }
});
