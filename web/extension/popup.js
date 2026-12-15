const form = document.querySelector('form'),
  feedback = document.querySelector('[role=status]');
chrome.storage.local.get(['status']).then((x) => (feedback.textContent = x.status || ''));
const access = document.querySelector('#access');
const secret = document.querySelector('#token');
chrome.storage.session.get('token').then((x) => (access.open = !x.token));
document.querySelector('#use-token').onclick = async () => {
  const token = secret.value.trim();
  if (!token) return;
  await chrome.storage.session.set({ token });
  secret.value = '';
  access.open = false;
  feedback.textContent = '已为本次浏览器会话设置密钥。';
};
document.querySelector('#forget-token').onclick = async () => {
  await chrome.storage.session.remove('token');
  secret.value = '';
  feedback.textContent = '已清除访问密钥。';
};
form.onsubmit = async (e) => {
  e.preventDefault();
  const clip = Object.fromEntries(new FormData(form));
  if (clip.original) clip.occurred_at = new Date(clip.original).toISOString();
  delete clip.original;
  const res = await chrome.runtime.sendMessage({
    type: 'save',
    clip,
  });
  feedback.textContent = res.status;
  if (!res.error) {
    form.elements.text.value = '';
    form.elements.original.value = '';
  }
};
