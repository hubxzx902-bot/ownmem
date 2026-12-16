/* Optional end-to-end check. Only synthetic data, a new Go process and loopback models. */
const { chromium } = require('playwright');
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const assert = require('node:assert/strict');
const net = require('node:net');
const { once } = require('node:events');

async function run() {
  const ollama = Number(process.argv[2] || 11478);
  const ranker = Number(process.argv[3] || 17838);
  for (const n of [ollama, ranker]) assert(Number.isInteger(n) && n > 1023 && n < 65536);
  const sidecar = 'http://127.0.0.1:' + ranker;
  const foreign = await fetch(sidecar + '/health', { headers: { Origin: 'https://example.org' } });
  assert.equal(foreign.status, 403);
  const oversized = await fetch(sidecar + '/rerank', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ query: 'test', documents: Array(16).fill('test') }),
  });
  assert.equal(oversized.status, 400);
  const listener = net.createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const port = listener.address().port;
  listener.close();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'verblore-rerank-'));
  const url = 'http://127.0.0.1:' + port;
  const app = spawn(
    path.resolve(process.env.VERBLORE_UI_BINARY || './bin/verblore'),
    ['-data', dir, '-port', String(port), '-ollama', 'http://127.0.0.1:' + ollama],
    { cwd: dir, env: { HOME: dir, PATH: process.env.PATH }, stdio: ['ignore', 'ignore', 'pipe'] },
  );
  let browser;
  try {
    await Promise.race([once(app.stderr, 'data'), once(app, 'exit').then(() => { throw Error('server failed'); })]);
    browser = await chromium.launch({ headless: true, channel: process.env.BROWSER_CHANNEL || 'chrome' });
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    const key = JSON.parse(fs.readFileSync(path.join(dir, 'auth/settings.json'))).access_token;
    const created = await page.request.post(url + '/api/auth/register', {
      headers: { Authorization: 'Bearer ' + key },
      data: { email: 'sample@example.org', password: 'reranker-fixture' },
    });
    assert(created.ok());
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    page.setDefaultTimeout(10000);
    const api = async (route, data) => {
      const res = await page.request.fetch(url + route, {
        method: data ? 'POST' : 'GET',
        headers: { Accept: 'application/json, text/event-stream', Authorization: 'Bearer ' + key },
        data,
      });
      assert(res.ok(), await res.text());
      return res.json();
    };
    for (const text of ['周末出行遇到雨天就坐公交车。', '周末出行之前要查看天气。', '晴天的周末出行选择骑车。']) {
      await api('/api/memories', { project: 'Test', text });
    }
    for (let i = 0; i < 200; i++) {
      const s = await api('/api/status');
      if (s.ready === 3) break;
      if (i === 199) throw Error('local embedding not ready');
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    await page.goto(url);
    const settings = async () => {
      if (page.viewportSize().width < 800) await page.locator('.toolbar .narrow').click();
      await page.locator('[data-action=status]').click();
    };
    const mode = page.locator('[name=reranker-mode]');
    const save = async () => {
      await page.locator('#modal [type=submit]').click();
      await page.locator('#saved-status').filter({ hasText: '设置已保存' }).waitFor();
      assert.equal(await page.locator('#modal').isVisible(), true);
    };
    const question = '周末出行遇到雨天怎么办？';
    const search = () => api('/api/memories?q=' + encodeURIComponent(question));
    const before = await search();
    assert.equal(before.mode, 'hybrid');
    assert.equal(before.rerank, undefined);
    await settings();
    assert.equal(await mode.inputValue(), 'off');
    await mode.selectOption('local');
    await page.locator('[name=reranker-port]').fill(String(ranker));
    await page.locator('.rank-setup summary').click();
    assert.equal(await page.locator('#rank-port').textContent(), String(ranker));
    await page.locator('[name=embedding-mode]').selectOption('off');
    await page.locator('#rank-vector-off').waitFor();
    await page.locator('[name=embedding-mode]').selectOption('local');
    assert(await page.locator('#rank-vector-off').isHidden());
    assert.equal(await page.locator('[data-probe=reranker]').isDisabled(), false);
    await page.locator('[data-probe=reranker]').click();
    await page.locator('#rerank-status').filter({ hasText: '测试通过' }).waitFor();
    for (const width of [320, 390, 1280]) {
      await page.setViewportSize({ width, height: 844 });
      assert(await page.locator('.settings-main').evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    }
    await save();
    assert.equal(await mode.inputValue(), 'local');
    await page.locator('[data-probe=reranker]').click();
    await page.locator('#rerank-status').filter({ hasText: '测试通过' }).waitFor();
    await page.keyboard.press('Escape');
    await page.locator('#modal').waitFor({ state: 'hidden' });
    await page.locator('#query').fill(question);
    await page.locator('#choices .hint').filter({ hasText: '本地重排' }).waitFor();
    const after = await search();
    assert.equal(after.rerank, 'applied');
    assert.equal(after.total, before.total);
    const reply = await api('/mcp', { jsonrpc: '2.0', id: 1, method: 'tools/call',
      params: { name: 'memory_search', arguments: { mode: 'manual', query: question } } });
    const mcp = reply.result.structuredContent;
    assert.equal(mcp.rerank, 'applied');
    const positions = rows => rows.map(h => [h.id, h.seq, h.offset]);
    assert.deepEqual(positions(mcp.matches), positions(after.hits));
    await settings();
    await page.locator('#rerank-status').filter({ hasText: '上次重排成功' }).waitFor();
    // Our isolated Go process has no sidecar health route; no candidate text should be posted.
    await page.locator('[name=reranker-port]').fill(String(port));
    await save();
    await page.keyboard.press('Escape');
    await page.locator('#modal').waitFor({ state: 'hidden' });
    const { rerank, ...fallback } = await search();
    assert.equal(rerank, 'offline');
    assert.deepEqual(fallback, before);
    await page.goto(url);
    await page.locator('#query').fill(question);
    await page.locator('#choices .hint').filter({ hasText: '已回退' }).waitFor();
    await settings();
    await page.locator('#rerank-status').filter({ hasText: '未连接' }).waitFor();
    await mode.selectOption('off');
    await save();
    await page.keyboard.press('Escape');
    await page.locator('#modal').waitFor({ state: 'hidden' });
    assert.deepEqual(await search(), before);
    assert.deepEqual(errors, []);
    console.log('Real reranker, probe, responsive settings, Web/MCP citations, fallback and off/on/off verified.');
  } finally {
    await browser?.close();
    if (app.exitCode === null) {
      app.kill('SIGTERM');
      await once(app, 'exit');
    }
    fs.rmSync(dir, { recursive: true, force: true });
  }
}
run().catch(e => { console.error(e); process.exitCode = 1; });
