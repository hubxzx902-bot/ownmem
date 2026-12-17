const form = document.querySelector('form');
const deny = document.querySelector('#deny');
const allow = document.querySelector('#allow');
const error = document.querySelector('#error');

async function decide(decision) {
  if (allow.disabled) return;
  allow.disabled = deny.disabled = true;
  error.textContent = '';
  try {
    const allowed_spaces = [...document.querySelectorAll('input[name="space"]:checked')].map((el) => el.value);
    const response = await fetch('/api/auth/authorize', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        id: form.dataset.id,
        name: document.querySelector('#name').value,
        decision,
        allowed_spaces,
      }),
      redirect: 'error',
    });
    const result = await response.json();
    if (!response.ok) {
      error.textContent = result.error || '授权失败，请从客户端重试。';
      allow.disabled = deny.disabled = false;
      return;
    }
    // Only a loopback callback validated by the server can be used. No client
    // credentials are sent to the browser or persisted in browser storage.
    location.replace(result.redirect);
  } catch {
    error.textContent = '无法完成请求，请从客户端重新连接。';
    allow.disabled = deny.disabled = false;
  }
}
deny.onclick = () => decide('deny');
form.onsubmit = (event) => {
  event.preventDefault();
  decide('allow');
};
