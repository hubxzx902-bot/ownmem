/* Exercise browser consent, the CLI, stdio, and per-client revocation on a
 * disposable loopback service. Both the browser profile and HOME are private. */
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { chromium } = require('playwright');

const binary = path.resolve(process.env.VERBLORE_UI_BINARY || './bin/verblore');
const tmp = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'verblore-consent-')));
const db = path.join(tmp, 'db');
const env = { HOME: tmp, XDG_CONFIG_HOME: tmp, PATH: process.env.PATH, CODEX_HOME: tmp };
const opts = { cwd: tmp, env, timeout: 15000 };
const account = { email: 'owner@example.org', password: 'isolated-password' };
const loginArgs = (port, client) => ['-mcp-login', '-no-browser', '-mcp-client', client, '-port', port];
const keyPath = (port, client) => path.join(tmp, ...(process.platform === 'darwin' ? ['Library', 'Application Support'] : []),
  'Verblore', 'mcp', port, client, 'settings.json');

async function authorize(page, origin, client, name, firstLogin = false) {
  const proc = spawn(binary, loginArgs(new URL(origin).port, client), opts);
  const exit = once(proc, 'exit');
  try {
    let output = '';
    for await (const part of proc.stderr.iterator({ destroyOnReturn: false })) {
      output += part.toString();
      const link = output.split('\n').find((line) => line.startsWith(origin + '/api/auth/authorize?'));
      if (!link || !output.endsWith('\n')) continue;
      assert(!/code_verifier|sk-verblore-|access_token|refresh_token/.test(output));
      const callback = new URL(link).searchParams.get('redirect_uri');
      assert(callback.startsWith('http://127.0.0.1:'));
      const callbackRequest = page.waitForRequest((r) => r.url().startsWith(callback + '?'));
      await page.goto(link);
      if (firstLogin) {
        await page.locator('#email').fill(account.email);
        await page.locator('#password').fill(account.password);
        await page.locator('button[type=submit]').click();
      }
      await page.locator('#allow').waitFor();
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      if (name) await page.locator('#name').fill(name);
      await page.locator(name ? '#allow' : '#deny').click();
      const request = await callbackRequest;
      const headers = await request.allHeaders();
      assert(!(headers.cookie || '').includes('verblore_session='), 'API cookie sent to the client');
      assert(!headers.referer && !headers.authorization);
      const params = new URL(request.url()).searchParams;
      assert.equal(params.has('code'), !!name);
      assert.equal(params.has('error'), !name);
      assert(!params.has('access_token') && !params.has('refresh_token'));
      await page.getByText(name ? '已连接 Verblore' : '已取消 MCP 授权', { exact: false }).waitFor();
      const [rc] = await exit;
      assert.equal(rc, name ? 0 : 1);
      return;
    }
    throw Error('Local adapter did not open the authorization page');
  } finally {
    if (proc.exitCode == null) proc.kill();
  }
}

function tools(port, client, allowed) {
  const input = JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/list' }) + '\n';
  const result = spawnSync(binary, ['-mcp-stdio', '-mcp-client', client, '-port', port],
    { ...opts, input, encoding: 'utf8' });
  assert(!/sk-verblore-/.test(result.stdout + result.stderr));
  if (allowed) {
    assert.equal(result.status, 0);
    assert.equal(JSON.parse(result.stdout).result.tools.length, 4);
  } else {
    assert.notEqual(result.status, 0);
    assert(result.stderr.includes('授权已失效'));
  }
}

async function exercise(page, port) {
  const origin = 'http://127.0.0.1:' + port;
  const admin = JSON.parse(fs.readFileSync(path.join(db, 'auth/settings.json'))).access_token;
  const signup = await page.request.post(origin + '/api/auth/register', {
    headers: { Origin: origin, Authorization: 'Bearer ' + admin }, data: account,
  });
  assert.equal(signup.status(), 200);
  const workspace = path.join(tmp, 'fixture');
  fs.mkdirSync(workspace);
  const bind = ['-data', db, '-ollama', '', '-workspace', workspace, '-bind-project'];
  assert.equal(spawnSync(binary, [...bind, 'Sample', '-aliases', '示例'], opts).status, 0);
  assert.equal(spawnSync(binary, [...bind, 'Incorrect', '-keep-binding'], opts).status, 0);
  const { bindings } = await (await page.request.get(origin + '/api/automation')).json();
  assert.equal(bindings[0].project, 'Sample');
  assert.equal(bindings[0].aliases, '示例');
  assert(bindings[0].recall && bindings[0].capture && bindings[0].extract);
  assert((await page.request.post(origin + '/api/memories', {
    headers: { Origin: origin },
    data: { text: '测试本机存储方案', project: 'Sample', type: 'decision', status: 'confirmed', topic: '存储方式' },
  })).ok());
  const recall = (session) => {
    const input = JSON.stringify({ session_id: session, hook_event_name: 'SessionStart', cwd: workspace });
    const result = spawnSync(binary, ['-hook', 'codex', '-workspace', workspace, '-port', port],
      { ...opts, input, encoding: 'utf8', timeout: 2000 });
    assert.equal(result.status, 0);
    return JSON.parse(result.stdout);
  };
  await page.context().clearCookies();
  const grants = async () => {
    const response = await page.request.get(origin + '/api/auth/grants');
    assert(response.ok());
    const text = await response.text();
    assert(!/sha256|sk-verblore-|access_token|refresh_token|client_id/.test(text));
    return JSON.parse(text);
  };
  await authorize(page, origin, 'codex', '', true);
  assert.equal((await grants()).length, 0);
  assert(!fs.existsSync(keyPath(port, 'codex')));
  const name = 'Codex · 测试设备 <img src=x onerror=alert(1)>';
  await authorize(page, origin, 'codex', name);
  await authorize(page, origin, 'antigravity', 'Antigravity · 测试设备');
  const cached = keyPath(port, 'codex');
  assert.equal(fs.statSync(cached).mode & 0o777, 0o600);
  assert.equal(fs.statSync(path.dirname(cached)).mode & 0o777, 0o700);
  const key = JSON.parse(fs.readFileSync(cached));
  const repeat = spawnSync(binary, loginArgs(port, 'codex'), { ...opts, timeout: 3000 });
  assert.equal(repeat.status, 0, 'repeat login requested unnecessary consent');
  assert.equal((await grants()).length, 2);
  fs.writeFileSync(cached, JSON.stringify({ ...key, expires_at: 1 }));
  tools(port, 'codex', true);
  tools(port, 'antigravity', true);
  assert(recall('sample-granted').hookSpecificOutput.additionalContext.includes('本机存储方案'));
  const updated = JSON.parse(fs.readFileSync(cached));
  assert(updated.refresh_token !== key.refresh_token && updated.access_token !== key.access_token);
  assert(!fs.readFileSync(path.join(db, 'auth/grants.json'), 'utf8').includes('sk-verblore-'));
  assert((await grants()).every((x) => x.last_used && x.expires > x.last_used));
  console.log('Verified local login, rejection, callback cookie isolation, two clients, reuse and automatic renewal.');

  await page.goto(origin);
  await page.locator('.toolbar .narrow').click();
  await page.locator('[data-action=status]').click();
  await page.locator('[data-tab=grants]').click();
  const row = page.locator('.grant-row').filter({ hasText: name });
  await row.waitFor();
  assert.equal(await row.locator('img').count(), 0);
  assert(await page.locator('.settings-main').evaluate((el) => el.scrollWidth <= el.clientWidth + 1));
  await row.locator('[data-revoke=ask]').click();
  await row.locator('[data-revoke=cancel]').click();
  assert.equal((await grants()).length, 2);
  await row.locator('[data-revoke=ask]').click();
  await row.locator('[data-revoke=confirm]').click();
  await row.waitFor({ state: 'detached' });
  assert.equal((await grants()).length, 1);
  // An old explicit administrator file must not silently bypass revocation.
  env.VERBLORE_ACCESS_FILE = path.join(db, 'auth/settings.json');
  tools(port, 'codex', false);
  assert.deepEqual(recall('sample-revoked'), {});
  delete env.VERBLORE_ACCESS_FILE;
  tools(port, 'antigravity', true);
  await page.locator('#logout').click();
  await page.locator('#email').waitFor();
  tools(port, 'antigravity', true);
  console.log('Verified narrow layout, escaped names, individual revocation, and independent browser logout.');
}

(async () => {
  const listener = net.createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const port = String(listener.address().port);
  listener.close();
  const app = spawn(binary, ['-port', port, '-data', db, '-ollama', ''], { cwd: tmp, env });
  let browser;
  try {
    const [ready] = await once(app.stderr, 'data');
    assert(ready.toString().includes('Verblore'));
    browser = await chromium.launch({ headless: true, channel: process.env.BROWSER_CHANNEL || 'chrome' });
    const page = await browser.newPage({ viewport: { width: 320, height: 730 } });
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    await exercise(page, port);
    assert.deepEqual(errors, []);
  } finally {
    if (browser) await browser.close();
    if (app.exitCode == null) {
      app.kill('SIGTERM');
      await once(app, 'exit');
    }
    fs.rmSync(tmp, { recursive: true, force: true });
  }
})().catch((error) => {
  console.error(String(error.stack || error).replace(/https?:\/\/\S+/g, '[URL]'));
  process.exitCode = 1;
});
