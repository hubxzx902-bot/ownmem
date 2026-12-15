const BASE = 'http://127.0.0.1:17836';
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
  const { token } = await chrome.storage.session.get('token');
  if (!token) throw Error('请在扩展弹窗中设置本次浏览器会话的访问密钥。');
  const response = await fetch(BASE + '/api/clip', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token },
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
    await report(false, '未保存，请检查本地服务和扩展弹窗中的访问密钥。');
  }
});
chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  if (msg.type !== 'save' || sender.id !== chrome.runtime.id) return;
  storeClip(msg.clip)
    .then((status) => {
      report(true, status);
      reply({ status });
    })
    .catch(() => reply({ status: '保存失败，请检查本地服务和访问密钥', error: true }));
  return true;
});
