const DEFAULT_BASE = 'http://127.0.0.1:17836';
const PAUSED_BADGE_TEXT = '停';
const DEFAULT_ACTION_TITLE = 'Verblore 记忆助手';
let badgeExpiryTimer = null;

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

function isGlobalRecallPaused(until, now = Date.now()) {
  return until === -1 || (typeof until === 'number' && until > now);
}

function isPageRecallPaused(pages, pageUrl, now = Date.now()) {
  const key = normalizePageKey(pageUrl);
  return Boolean(key && pages && typeof pages[key] === 'number' && pages[key] > now);
}

async function getRecallPauseState(pageUrl = '') {
  const loc = await chrome.storage.local.get(['autoRecall', 'recallPausedUntil', 'recallPausedPages']);
  const now = Date.now();
  let until = typeof loc.recallPausedUntil === 'number' ? loc.recallPausedUntil : 0;
  if (until > 0 && until <= now) {
    until = 0;
    chrome.storage.local.set({ recallPausedUntil: 0 }).catch(() => {});
  }
  const autoRecall = loc.autoRecall !== false;
  const globalPaused = isGlobalRecallPaused(until, now);
  const pagePaused = isPageRecallPaused(loc.recallPausedPages, pageUrl, now);
  return { autoRecall, globalPaused, pagePaused, paused: !autoRecall || globalPaused || pagePaused };
}

async function syncRecallBadge() {
  clearTimeout(badgeExpiryTimer);
  badgeExpiryTimer = null;
  try {
    const loc = await chrome.storage.local.get(['autoRecall', 'recallPausedUntil']);
    const now = Date.now();
    let until = typeof loc.recallPausedUntil === 'number' ? loc.recallPausedUntil : 0;
    if (until > 0 && until <= now) {
      until = 0;
      await chrome.storage.local.set({ recallPausedUntil: 0 });
    }
    const autoRecall = loc.autoRecall !== false;
    if (autoRecall && isGlobalRecallPaused(until, now)) {
      await chrome.action.setBadgeText({ text: PAUSED_BADGE_TEXT });
      await chrome.action.setBadgeBackgroundColor({ color: '#9a6700' });
      await chrome.action.setTitle({ title: 'Verblore 记忆助手（自动召回已暂停）' });
      if (until > now) {
        badgeExpiryTimer = setTimeout(() => {
          syncRecallBadge();
        }, Math.min(until - now + 250, 2147483640));
      }
      return;
    }
    await chrome.action.setTitle({ title: DEFAULT_ACTION_TITLE });
    const currentText = await chrome.action.getBadgeText({});
    if (currentText === PAUSED_BADGE_TEXT) {
      await chrome.action.setBadgeText({ text: '' });
    }
  } catch {}
}

chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.removeAll(() =>
    chrome.contextMenus.create({
      id: 'verblore-save',
      title: '保存所选文字到 Verblore',
      contexts: ['selection'],
    }),
  );
  syncRecallBadge();
});

chrome.runtime.onStartup.addListener(() => {
  syncRecallBadge();
});

chrome.storage.onChanged.addListener((changes, area) => {
  if (area === 'local' && ('autoRecall' in changes || 'recallPausedUntil' in changes)) {
    syncRecallBadge();
  }
});

syncRecallBadge();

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
  const [sess, loc] = await Promise.all([
    chrome.storage.session.get('token'),
    chrome.storage.local.get(['server', 'persistedToken']),
  ]);
  return {
    token: sess.token || loc.persistedToken || '',
    base: cleanBase(loc.server),
  };
}

async function apiPost(path, body, { silent = false } = {}) {
  const { token, base } = await getConfig();
  if (!token) {
    if (silent) return null;
    throw Error('请在扩展弹窗中设置访问密钥。');
  }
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

async function postClip(doc) {
  try {
    return await apiPost('/api/clip', doc);
  } catch (e) {
    if (doc && doc.replaces_session_id) {
      const fallback = { ...doc };
      delete fallback.replaces_session_id;
      return await apiPost('/api/clip', fallback);
    }
    throw e;
  }
}

async function storeClip(doc) {
  const data = await postClip(doc);
  if (data.merged > 0) return '已合并更新到记忆库';
  return data.skipped ? '内容已存在' : data.updated ? '已更新到记忆库' : '已保存到记忆库';
}

async function report(ok, text) {
  await chrome.action.setBadgeText({ text: ok ? '✓' : '!' });
  await chrome.action.setBadgeBackgroundColor({ color: ok ? '#564dc5' : '#bd334d' });
  await chrome.storage.local.set({ status: text });
}

function nowHM() {
  const d = new Date();
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
}

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (info.menuItemId !== 'verblore-save' || !info.selectionText) return;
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

// Fallback scraper for generic pages or tabs opened before extension reload.
function scrapeActivePage() {
  const host = location.hostname;
  const turns = [];
  const safeId = (raw) => {
    const clean = (raw || '').replace(/[^a-zA-Z0-9_-]+/g, '_').replace(/^_+|_+$/g, '');
    return clean.length >= 6 && clean.length <= 160 ? clean : '';
  };
  const push = (role, text) => {
    const clean = (text || '')
      .replace(/<(?:verblore|ownmem|supersleep)-evidence>[\s\S]*?<\/(?:verblore|ownmem|supersleep)-evidence>/g, '')
      .replace(/\u00a0/g, ' ')
      .replace(/\r\n?/g, '\n')
      .replace(/\n{3,}/g, '\n\n')
      .trim();
    if (clean) turns.push({ role, text: clean });
  };
  let sessionId = '';
  const parts = location.pathname.split('/').filter(Boolean);
  if (host.includes('chatgpt.com') || host.includes('chat.openai.com')) {
    const m = /\/c\/([a-zA-Z0-9_-]+)/.exec(location.pathname);
    if (m) sessionId = safeId('chatgpt_' + m[1]);
    document.querySelectorAll('[data-message-author-role]').forEach((el) => {
      const r = el.getAttribute('data-message-author-role');
      if (r === 'user' || r === 'assistant') push(r, el.innerText);
    });
  } else if (host.includes('gemini.google.com')) {
    const appIdx = parts.indexOf('app');
    const gemIdx = parts.indexOf('gem');
    const chatIdx = parts.indexOf('chat');
    if (appIdx >= 0 && parts[appIdx + 1]) sessionId = safeId('gemini_' + parts[appIdx + 1]);
    else if (gemIdx >= 0 && parts[gemIdx + 2]) sessionId = safeId('gemini_gem_' + parts[gemIdx + 2]);
    else if (chatIdx >= 0 && parts[chatIdx + 1]) sessionId = safeId('gemini_' + parts[chatIdx + 1]);
    document.querySelectorAll('user-query, model-response').forEach((el) => {
      const isUser = el.tagName.toLowerCase() === 'user-query';
      if (isUser) {
        const lines = Array.from(el.querySelectorAll('.query-text-line'))
          .map((n) => (n.innerText || '').trim())
          .filter(Boolean);
        push('user', lines.length ? lines.join('\n') : el.innerText);
      } else {
        const content = el.querySelector('message-content .markdown, message-content, .model-response-text');
        push('assistant', content ? content.innerText : el.innerText);
      }
    });
  } else if (host.includes('claude.ai')) {
    const m = /\/chat\/([a-zA-Z0-9_-]+)/.exec(location.pathname);
    if (m) sessionId = safeId('claude_' + m[1]);
    document.querySelectorAll('[data-testid="user-message"], .font-claude-response, [data-testid="assistant-message"]').forEach((el) => {
      const isUser = el.getAttribute('data-testid') === 'user-message';
      push(isUser ? 'user' : 'assistant', el.innerText);
    });
  } else if (host.includes('deepseek.com')) {
    const m = /\/s\/([a-zA-Z0-9_-]+)/.exec(location.pathname);
    if (m) sessionId = safeId('deepseek_' + m[1]);
    document.querySelectorAll('.fbb737a4, .ds-markdown').forEach((el) => {
      push(el.classList.contains('ds-markdown') ? 'assistant' : 'user', el.innerText);
    });
  }
  const url = location.origin + location.pathname;
  const rawTitle = (document.title || '')
    .replace(/\s*[-–—|·]\s*(Google\s+)?(Gemini|ChatGPT|Claude|DeepSeek).*$/i, '')
    .replace(/^(?:Google\s+)?(?:Gemini|ChatGPT|Claude|DeepSeek)$/i, '')
    .trim();
  if (turns.length >= 2) {
    const title = (rawTitle || turns.find((t) => t.role === 'user')?.text.split('\n')[0] || '网页对话').slice(0, 120);
    if (sessionId) {
      return { title, url, session_id: sessionId, messages: turns, turns: turns.length };
    }
    const md = turns.map((t) => (t.role === 'user' ? '## 用户\n' : '## 助手\n') + t.text).join('\n\n');
    return { title, url, text: md, turns: turns.length };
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
  if (msg.type === 'suggest') {
    getRecallPauseState(sender.tab?.url || '')
      .then((state) => {
        if (state.paused) return { matches: [], paused: true };
        return apiPost('/api/clip/search', { query: msg.query, project: msg.project || '', source: msg.source || '', mode: 'auto', limit: 3 }, { silent: true })
          .then((data) => ({ matches: data?.matches || [] }));
      })
      .then((out) => reply(out))
      .catch(() => reply({ matches: [] }));
    return true;
  }
  if (msg.type === 'recent_handoffs') {
    getRecallPauseState(sender.tab?.url || '')
      .then((state) => {
        if (state.paused) return { handoffs: [], paused: true };
        return apiPost(
          '/api/clip/handoffs',
          { exclude_source: msg.source || '', project: msg.project || '', window_hours: 12, limit: 2 },
          { silent: true },
        ).then((data) => ({ handoffs: data?.handoffs || [] }));
      })
      .then((out) => reply(out))
      .catch(() => reply({ handoffs: [] }));
    return true;
  }
  if (msg.type === 'auto_sync') {
    (async () => {
      const { token } = await getConfig();
      if (!token) {
        await chrome.storage.local.set({ lastAutoSync: `${nowHM()} 未设置访问密钥，自动同步已暂停` });
        reply({ ok: false, error: '未设置访问密钥' });
        return;
      }
      const data = await postClip(msg.payload);
      const turns = msg.payload.messages?.length || 0;
      const verb = data.merged > 0 ? '已合并更新' : data.added > 0 ? '已保存' : data.updated > 0 ? '已更新' : '已是最新';
      const summary = `${nowHM()} 自动同步 ${msg.payload.source}（${turns} 段，${verb}）`;
      await chrome.storage.local.set({ lastAutoSync: summary });
      if (data.added > 0 || data.updated > 0 || data.merged > 0) {
        const pause = await getRecallPauseState();
        if (!pause.globalPaused) {
          await chrome.action.setBadgeText({ text: '✓' });
          await chrome.action.setBadgeBackgroundColor({ color: '#22763e' });
        }
      }
      reply({ ok: true, added: data.added || 0, updated: data.updated || 0, merged: data.merged || 0, skipped: data.skipped || 0 });
    })().catch(async (e) => {
      const errMsg = e?.message || '网络或权限受限';
      await chrome.storage.local.set({ lastAutoSync: `${nowHM()} 自动同步失败：${errMsg}` });
      await chrome.action.setBadgeText({ text: '!' });
      await chrome.action.setBadgeBackgroundColor({ color: '#bd334d' });
      reply({ ok: false, error: errMsg });
    });
    return true;
  }
  if (msg.type === 'capture_tab') {
    (async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      if (!tab?.id || !tab.url || !/^https?:/.test(tab.url)) throw Error('当前标签页不支持抓取');
      // Prefer structured session extraction from content.js on supported AI sites.
      try {
        const extracted = await chrome.tabs.sendMessage(tab.id, { type: 'extract_session' });
        if (extracted?.snap?.payload) {
          const payload = { ...extracted.snap.payload };
          if (msg.project) payload.project = msg.project;
          const status = await storeClip(payload);
          await report(true, status);
          reply({ status: `${status}（${payload.messages.length} 段）` });
          return;
        }
      } catch {
        // Not a content-script AI site; fall back to generic page scraper.
      }
      const [{ result }] = await chrome.scripting.executeScript({ target: { tabId: tab.id }, func: scrapeActivePage });
      if (!result || (!result.text && !(result.messages && result.messages.length))) throw Error('未在当前页面识别到正文');
      const doc = result.session_id && result.messages?.length
        ? {
            source: sourceOf(result.url),
            session_id: result.session_id,
            project: msg.project || '',
            kind: '研究',
            title: [...result.title].slice(0, 180).join(''),
            url: result.url,
            messages: result.messages,
          }
        : {
            source: sourceOf(result.url),
            project: msg.project || '',
            kind: '研究',
            title: [...result.title].slice(0, 180).join(''),
            text: result.text,
            url: result.url,
          };
      const status = await storeClip(doc);
      await report(true, status);
      reply({ status: `${status}（${result.turns} 段）` });
    })().catch((e) => reply({ status: e.message || '抓取失败', error: true }));
    return true;
  }
  if (msg.type === 'capture_full_tab') {
    (async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      if (!tab?.id || !tab.url || !/^https?:/.test(tab.url)) throw Error('当前标签页不支持拉取历史');
      let extracted;
      try {
        extracted = await chrome.tabs.sendMessage(tab.id, { type: 'capture_full_history' });
      } catch {
        throw Error('当前页面未挂载对话同步脚本，请刷新 Gemini / ChatGPT 等对话页后重试');
      }
      if (extracted?.error) throw Error(extracted.error);
      if (!extracted?.snap?.payload) throw Error('未识别到可同步的对话轮次');
      const payload = { ...extracted.snap.payload };
      if (msg.project) payload.project = msg.project;
      const data = await postClip(payload);
      const turns = payload.messages?.length || 0;
      const verb = data.merged > 0 ? '已合并更新' : data.added > 0 ? '已保存' : data.updated > 0 ? '已更新' : '已是最新';
      const stepsNote = extracted.steps > 0 ? `，回溯 ${extracted.steps} 步` : '';
      const status = `${verb}（${turns} 段${stepsNote}）`;
      await chrome.storage.local.set({ lastAutoSync: `${nowHM()} 完整同步 ${payload.source}（${turns} 段，${verb}）` });
      await report(true, status);
      reply({ status });
    })().catch((e) => reply({ status: e.message || '拉取历史失败', error: true }));
    return true;
  }
  if (msg.type === 'search') {
    apiPost('/api/clip/search', { query: msg.query, project: msg.project || '', mode: 'manual', limit: 5 })
      .then((data) => reply({ data }))
      .catch((e) => reply({ error: e.message || '检索失败' }));
    return true;
  }
  if (msg.type === 'inject') {
    (async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      if (!tab?.id) throw Error('找不到当前标签页');
      try {
        const res = await chrome.tabs.sendMessage(tab.id, { type: 'inject_direct', snippet: msg.snippet });
        if (res?.injected) {
          reply({ injected: true });
          return;
        }
      } catch {}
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
