const $ = (id) => document.getElementById(id);
const form = document.querySelector('form');
const submit = form.querySelector('.submit');
let register = false;

async function init() {
  const r = await fetch('/api/auth/status', { cache: 'no-store' });
  if (!r.ok) throw Error();
  const state = await r.json();
  if (state.authenticated) {
    location.reload();
    return;
  }
  register = !state.registered;
  $('heading').textContent = register ? '创建个人账户' : '登录个人记忆库';
  $('subtitle').textContent = register ? '此记忆库仅允许注册一个账户。' : '使用注册时的邮箱和密码继续。';
  $('setup').hidden = !register;
  $('key').required = $('confirm').required = register;
  $('password').autocomplete = register ? 'new-password' : 'current-password';
  $('password').placeholder = register ? '8 至 128 个字符' : '输入密码';
  submit.textContent = register ? '注册并进入' : '登录';
  form.hidden = false;
}
$('select-file').onclick = () => $('file').click();
$('file').onchange = async () => {
  const file = $('file').files[0];
  if (!file) return;
  $('key').value = '';
  try {
    if (file.size > 8192) throw Error();
    const key = JSON.parse(await file.text()).access_token;
    if (typeof key !== 'string' || !key) throw Error();
    $('key').value = key;
    $('error').textContent = '';
  } catch {
    $('error').textContent = '请选择包含 access_token 的密钥文件。';
  } finally {
    $('file').value = '';
  }
};
form.onsubmit = async (event) => {
  event.preventDefault();
  if (submit.disabled) return;
  $('error').textContent = '';
  const password = $('password').value;
  if (register && password !== $('confirm').value) {
    $('error').textContent = '两次输入的密码不一致。';
    return;
  }
  const headers = { 'Content-Type': 'application/json' };
  if (register) headers.Authorization = 'Bearer ' + $('key').value.trim();
  submit.disabled = true;
  try {
    const r = await fetch(register ? '/api/auth/register' : '/api/auth/login', {
      method: 'POST', headers, body: JSON.stringify({email: $('email').value.trim(), password}),
      redirect: 'error',
    });
    if (r.status === 409) {
      form.reset();
      await init();
    }
    if (!r.ok) {
      $('error').textContent = (await r.json()).error || '登录失败';
      return;
    }
    form.reset();
    location.reload();
  } catch {
    $('error').textContent = '无法完成请求，请检查服务和输入后重试。';
  } finally {
    submit.disabled = false;
  }
};
init().catch(() => { $('subtitle').textContent = '无法读取账户状态，请刷新页面。'; });
