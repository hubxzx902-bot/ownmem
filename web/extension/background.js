const BASE = 'http://127.0.0.1:17836';
chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.removeAll(() =>
    chrome.contextMenus.create({
      id: 'supersleep-save',
      title: '保存所选文字到 SuperSleep',
      contexts: ['selection'],
    }),
  );
});
function sourceOf(link) {
  const h = new URL(link).hostname;
  const match = (domain) => h === domain || h.endsWith('.' + domain);
  if (match('chatgpt.com') || match('chat.openai.com')) return 'ChatGPT';
  if (match('gemini.google.com')) return 'Gemini';
  if (match('notebooklm.google.com')) return 'NotebookLM';
  if (match('claude.ai')) return 'Claude';
  if (match('deepseek.com')) return 'DeepSeek';
  if (match('antigravity.google')) return 'Antigravity';
  return '网页';
}
async function storeClip(doc) {
  const response = await fetch(BASE + '/api/clip', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(doc),
    redirect: 'error',
    credentials: 'omit',
  });
  const data = await response.json();
  if (!response.ok) throw Error(data.error);
  return data.skipped ? '片段已存在' : '已保存到本地';
}
async function report(ok, text) {
  await chrome.action.setBadgeText({ text: ok ? '✓' : '!' });
  await chrome.action.setBadgeBackgroundColor({ color: ok ? '#564dc5' : '#bd334d' });
  await chrome.storage.local.set({ status: text });
}
chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (info.menuItemId !== 'supersleep-save' || !info.selectionText) return;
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
  } catch (e) {
    await report(false, '未保存。请确认本地记忆库正在运行。');
  }
});
chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  if (msg.type !== 'save' || sender.id !== chrome.runtime.id) return;
  storeClip(msg.clip)
    .then((status) => {
      report(true, status);
      reply({ status });
    })
    .catch(() => reply({ status: '保存失败，请检查本地服务', error: true }));
  return true;
});
