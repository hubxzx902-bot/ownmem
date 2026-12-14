const form = document.querySelector('form'),
  feedback = document.querySelector('[role=status]');
chrome.storage.local.get(['status']).then((x) => (feedback.textContent = x.status || ''));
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
