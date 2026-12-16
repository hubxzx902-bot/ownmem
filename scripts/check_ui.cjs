/* Browser acceptance test against a fresh, private test database. */
const { chromium } = require('playwright');
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const assert = require('node:assert/strict');
const net = require('node:net');
const { once } = require('node:events');
const { pathToFileURL } = require('node:url');

const account = {email: 'reader@example.org', password: 'test-only-password'};

async function testLauncher(browser, url, keyFile) {
  // Point a fixture at the isolated service, never at the user's library.
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'verblore-entry-'));
  const file = path.join(dir, 'index.html');
  const original = fs.readFileSync('web/index.html', 'utf8');
  const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
  page.setDefaultTimeout(5000);
  try {
    assert(original.includes('http://127.0.0.1:17836/'));
    fs.writeFileSync(file, original.replaceAll('127.0.0.1:17836', new URL(url).host));
    const launcher = pathToFileURL(file).href;
    // Simulate a stopped service so the launch instructions can be checked.
    await page.route(url + '/mark.svg', (route) => route.abort('connectionrefused'));
    await page.goto(launcher);
    await page.getByText('暂时无法连接本机记忆库').waitFor();
    assert.equal(await page.locator('#open').getAttribute('href'), url + '/');
    assert.equal(await page.locator('#shell').count(), 0);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    await page.unroute(url + '/mark.svg');
    await page.reload({ waitUntil: 'commit' });
    await page.waitForURL(url + '/');
    await page.getByRole('button', {name: '注册并进入'}).waitFor();
    assert.equal((await page.request.get(url + '/api/memories')).status(),401);
    assert.equal(await page.locator('#shell').count(),0);
    await page.setViewportSize({ width: 320, height: 700 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.locator('#email').fill(account.email);
    await page.locator('#password').fill(account.password);
    await page.locator('#confirm').fill('does-not-match');
    await page.locator('#key').fill('wrong');
    await page.locator('button[type=submit]').click();
    await page.getByText('两次输入的密码不一致。').waitFor();
    await page.locator('#confirm').fill(account.password);
    await page.locator('button[type=submit]').click();
    await page.getByText('首次注册需要正确的访问密钥').waitFor();
    await page.locator('#file').setInputFiles(keyFile);
    await page.waitForFunction(() => document.querySelector('#key').value.length > 32);
    await page.locator('button[type=submit]').click();
    await page.locator('.nothing').waitFor();
    assert.equal((await page.request.post(url + '/api/auth/register', {data:account})).status(),409);
    const cookies=await page.context().cookies();
    assert(cookies.some(c=>c.name==='verblore_session' && c.httpOnly && c.sameSite==='Strict'));
    await page.setViewportSize({ width: 390, height: 844 });
    assert.equal(await page.locator('#shell').evaluate((el) => getComputedStyle(el).display), 'grid');
    assert.equal(await page.locator('.brand img').evaluate((img) => img.naturalWidth > 0), true);
    await page.locator('[data-action=prompt]:enabled').waitFor();
    await page.goto(url + '/index.html');
    await page.waitForURL(url + '/');
    await page.locator('.nothing').waitFor();
    await page.locator('.toolbar .narrow').click();
    await page.locator('[data-action=status]').click();
    await page.locator('#logout').click();
    await page.getByRole('button', {name:'登录'}).waitFor();
    assert.equal((await page.request.get(url+'/api/status')).status(),401);
    assert(await page.locator('#setup').isHidden());
    console.log('Verified single-owner setup, key check, registered-only login and logout.');
    console.log('Verified offline instructions, file launcher and HTTP entry on an isolated port.');
  } finally {
    await page.close();
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

async function testOverview(page, url) {
  const project = '云端 / 离线 & 演示';
  const save = async (text, options) => {
    const res = await page.request.post(url + '/api/memories', {
      headers: {Origin: url},
      data: {
        project,
        title: '同步讨论',
        text,
        topic: '同步方式',
        type: 'decision',
        status: 'confirmed',
        ...options,
      },
    });
    assert(res.ok(), await res.text());
    return res.json();
  };
  const old = await save('试用云端同步', { source: 'Gemini' });
  const current = await save('最终采用离线队列', { source: 'Codex', supersedes: old.insight_id });
  await save('定期检查数据', { topic: '保留策略', source: 'Codex', type: 'knowledge' });
  await save('定期检查数据', { topic: '保留 策略', source: 'ChatGPT', type: 'knowledge' });
  await save('先支持手机 <img src=x>', { topic: '设备范围', type: 'goal', status: 'candidate' });
  const nav = page.locator('#groups [data-action=project]').filter({ hasText: project });
  const pane = page.locator('.project-summary');
  const action = (key) =>
    page
      .locator('[data-action="' + key + '"]')
      .first()
      .click();
  await page.goto(url + '/');
  await page.reload();
  await nav.click();
  await pane.waitFor();
  assert.equal(await page.locator('.entry.selected').count(), 0);
  assert.equal(await pane.locator('.topic-block').count(), 2);
  assert.equal(
    await pane.locator('.topic-block').filter({ hasText: '定期检查数据' }).locator('a').count(),
    2,
  );
  assert.equal(await pane.locator('.topic-changes').count(), 1);
  await action('copy-overview');
  const copy = await page.evaluate(() => navigator.clipboard.readText());
  assert(copy.includes('最终采用离线队列') && copy.includes('/#' + current.id + '/0'));
  assert(!copy.includes('试用云端同步') && !copy.includes('先支持手机'));
  await pane.locator('.topic-changes summary').click();
  await pane.locator('.topic-changes .evidence-link').click();
  await page.locator('.message.current').filter({ hasText: '试用云端同步' }).waitFor();
  await page.goBack();
  await pane.waitFor();
  await page.reload();
  await pane.waitFor();
  await page.locator('[data-action=project-tab][data-key=history]').click();
  assert.match(await pane.innerText(), /试用云端同步/);
  await page.locator('[data-action=project-tab][data-key=pending]').click();
  assert.equal(await pane.locator('img').count(), 0);
  await pane.locator('[data-review=confirm]').click();
  await page.locator('#modal button[type=submit]').click();
  await pane.locator('.topic-block').filter({ hasText: '先支持手机' }).waitFor();
  await page.locator('[data-action=project-tab][data-key=pending]').waitFor({ state: 'detached' });
  assert.equal(await pane.locator('.topic-block').count(), 3);
  await pane.locator('[data-key=profile]').click();
  assert.equal(await pane.locator('.topic-block').count(), 1);
  await pane.locator('[data-action=revise]').click();
  const revise = page.locator('#modal');
  await revise.locator('button[type=submit]').click();
  await revise.getByText('新内容与当前结论相同').waitFor();
  await revise.locator('textarea').fill('下个版本支持手机和平板。');
  await revise.locator('button[type=submit]').click();
  await revise.waitFor({ state: 'hidden' });
  await pane.locator('.topic-item').filter({ hasText: '下个版本支持手机和平板' }).waitFor();
  await page.reload();
  await pane.locator('[data-key=profile][aria-pressed=true]').waitFor();
  await pane.locator('.topic-changes summary').click();
  assert.match(await pane.locator('.topic-changes').innerText(), /先支持手机/);
  await action('copy-overview');
  const profile = await page.evaluate(() => navigator.clipboard.readText());
  assert(
    profile.includes('下个版本支持手机和平板') &&
      !profile.includes('先支持手机') &&
      !profile.includes('最终采用离线队列'),
  );
  await pane.locator('[data-key=current]').click();
  await page.request.post(url + '/api/insights/' + current.insight_id + '/review', {
    headers: {Origin: url},
    data: { action: 'lock' },
  });
  await pane.getByText('已锁定').waitFor({ timeout: 9000 });
  await page.locator('.entry').first().click();
  await page.locator('.thread').waitFor();
  await action('overview');
  await pane.waitFor();
  for (const width of [1280, 768, 390, 320]) {
    await page.setViewportSize({ width, height: 810 });
    await pane.waitFor();
    assert(
      await page.locator('#reader').evaluate((el) => el.scrollWidth <= el.clientWidth + 1),
      'project overflow ' + width,
    );
  }
  await action('back');
  await page.locator('#collection').waitFor();
  await action('overview');
  await pane.waitFor();
  await page.locator('#query').fill('离线队列');
  await page.locator('#heading').filter({ hasText: '搜索结果' }).waitFor();
  await page.locator('.entry').first().click();
  await page.locator('.message.current mark').first().waitFor();
  await page.locator('.project-crumb').click();
  await pane.waitFor();
  assert.equal(await page.locator('#query').inputValue(), '');
  const removed = await page.request.delete(url + '/api/memories/' + current.id, {headers:{Origin:url}});
  assert(removed.ok());
  await pane
    .locator('.topic-block')
    .filter({ hasText: '同步方式' })
    .waitFor({ state: 'detached', timeout: 9000 });
  assert.doesNotMatch(await pane.innerText(), /试用云端同步|最终采用离线队列/);
  await action('back');
  await page.locator('.toolbar .narrow').click();
  await page.locator('#groups [data-action=project]').filter({ hasText: '保留的经验' }).click();
  await pane.locator('.overview-empty').waitFor();
  await pane.locator('.project-materials button').first().click();
  await page.locator('.thread').waitFor();
  await page.locator('.project-crumb').click();
  await pane.locator('.overview-empty').waitFor();
  assert.equal(await pane.locator('.topic-block').count(), 0);
  // Start from unannotated sources. Only a genuine second conversation
  // should create a group, even when a second platform has an identical copy.
  const plain = { project: '原始资料', tags: ['周末 <路线>'], type: '', topic: '', status: '' };
  await save('周末先去湖边散步，再到山下吃饭。', { ...plain, source: 'Codex', title: '湖边计划' });
  await save('周末先去湖边散步，再到山下吃饭。', { ...plain, source: 'ChatGPT', title: '湖边计划' });
  const second = await save('下午改从西门入园。', { ...plain, source: 'Gemini', title: '西门路线' });
  await page.goto(url + '/#project/' + encodeURIComponent(plain.project));
  await page.reload();
  await pane.locator('.discussion-block').waitFor();
  assert.equal(await pane.locator('.discussion-block a').count(), 2);
  assert.equal(await pane.locator('.discussion-block h3').innerText(), plain.tags[0]);
  assert.equal(await pane.locator('.copy-overview').count(), 0);
  await pane.locator('.discussion-block a').filter({ hasText: '西门路线' }).click();
  await page.locator('.message.current').filter({ hasText: '西门入园' }).waitFor();
  await page.goBack();
  await pane.locator('.discussion-block').waitFor();
  assert(page.url().endsWith('/discussions'));
  assert((await page.request.delete(url + '/api/memories/' + second.id, {headers:{Origin:url}})).ok());
  await pane.locator('.overview-empty').waitFor({ timeout: 9000 });
  assert.equal(await pane.locator('.discussion-block').count(), 0);
  assert(!page.url().endsWith('/discussions'));
  console.log(
    'Verified project overview, evidence, history, confirmation, live refresh, copy, search and narrow navigation.',
  );
}

async function test(url,keyFile) {
  const browser = await chromium.launch({ headless: true, channel: process.env.BROWSER_CHANNEL || 'chrome' });
  const p = await browser.newPage({
    viewport: { width: 1440, height: 900 },
    permissions: ['clipboard-write', 'clipboard-read'],
  });
  const errors = [];
  p.on('pageerror', (e) => errors.push(String(e)));
  p.on('request', (r) => {
    if (!r.url().startsWith(url)) errors.push('External request ' + r.url().slice(0, 50));
  });
  p.setDefaultTimeout(5000);
  const click = (sel) => p.locator(sel).first().click();
  const act = (a) => click('[data-action="' + a + '"]');
  const submit = () => click('#modal button[type=submit]');
  const visible = (sel) => p.locator(sel).first().waitFor({ state: 'visible' });
  const title = async (text) => p.locator('article h2').filter({ hasText: text }).waitFor();
  const waitMain = async () => p.locator('dialog').waitFor({ state: 'hidden' });
  async function search(value) {
    await p.locator('#query').fill(value);
    await p.waitForFunction(
      (q) =>
        document.querySelector('#query').value === q &&
        document.querySelector('#heading').textContent === (q ? '搜索结果' : '全部记忆'),
      value,
    );
  }
  try {
    await testLauncher(browser, url, keyFile);
    await p.goto(url);
    await p.locator('#email').fill(account.email);
    await p.locator('#password').fill('wrong password');
    await p.locator('button[type=submit]').click();
    await p.getByText('邮箱或密码错误').waitFor();
    await p.locator('#password').fill(account.password);
    await p.locator('button[type=submit]').click();
    await visible('.nothing');
    const template = fs.readFileSync('web/export-prompt.txt', 'utf8');
    await act('prompt');
    await p.locator('#notice').filter({ hasText: '提示词已复制' }).waitFor();
    assert.equal(await p.evaluate(() => navigator.clipboard.readText()), template);
    await act('connect');
    const preview = p.locator('#connect-preview');
    assert((await preview.inputValue()).includes('[mcp_servers.verblore]'));
    for (const [idx, field, suffix] of [
      ['0', null, ''],
      ['1', 'httpUrl', '/gemini'],
      ['2', 'serverUrl', '/antigravity'],
    ]) {
      await p.locator('#client').selectOption(idx);
      await p.locator('#content').selectOption('setup');
      await click('#connect-copy');
      const intro = await p.evaluate(() => navigator.clipboard.readText());
      assert.equal(intro, await preview.inputValue());
      assert(intro.includes(url + '/mcp' + suffix) && intro.includes('memory_save'));
      assert.match(intro, /OAuth 浏览器授权/);
      assert.doesNotMatch(intro, /sk-verblore-|auth\/settings\.json|access_token|VERBLORE_ACCESS_TOKEN/);
      if (idx === '1') {
        assert.doesNotMatch(intro, /-bind-project|hooks\.json|-hook /);
      } else {
        const codex = idx === '0';
        const client = codex ? 'codex' : 'antigravity';
        const file = codex ? '.codex/hooks.json' : '.agents/hooks.json';
        const event = codex ? 'UserPromptSubmit' : 'PreInvocation';
        assert(intro.includes('-bind-project "$PROJECT" -keep-binding'));
        assert(intro.includes(`-mcp-login -mcp-client ${client} -port ${new URL(url).port}`));
        assert(intro.includes('-mcp-stdio'));
        assert(intro.includes(file) && intro.includes('recall、capture、extract'));
        assert(intro.includes('信任') && intro.includes('入库待验证'));
        if (codex) assert(intro.includes('/hooks') && intro.includes('trustStatus=trusted') && intro.includes('codex mcp login verblore'));
        const template = JSON.parse(intro.split('\n').find((line) => line.startsWith('{"')));
        const hooks = codex ? template.hooks : template.verblore;
        assert.deepEqual(Object.keys(hooks).sort(), ['SessionStart', event, 'Stop'].sort());
        for (const handlers of Object.values(hooks)) {
          const handler = {
            type: 'command',
            command: `VERBLORE_BIN -hook ${client} -workspace ROOT -port ${new URL(url).port}`,
            timeout: 2,
          };
          assert.deepEqual(handlers, codex ? [{ hooks: [handler] }] : [handler]);
        }
      }
      await p.locator('#content').selectOption('rules');
      const rules = await preview.inputValue();
      assert(intro.endsWith(rules) && rules.includes('用户明确要求保存时才调用 memory_save'));
      assert.doesNotMatch(rules, /-bind-project|hooks\.json/);
      await p.locator('#content').selectOption('config');
      await click('#connect-copy');
      const text = await p.evaluate(() => navigator.clipboard.readText());
      if (field) assert.equal(JSON.parse(text).mcpServers.verblore[field], url + '/mcp' + suffix);
      else assert.equal(text, `[mcp_servers.verblore]\nurl = "${url}/mcp"`);
      await p.locator('#content').selectOption('address');
      assert.equal(await preview.inputValue(), url + '/mcp' + suffix);
    }
    await click('[data-connect=chat]');
    assert.equal(await preview.inputValue(), template);
    await p.locator('#only-export').check();
    await click('#connect-copy');
    assert((await p.evaluate(() => navigator.clipboard.readText())).startsWith('仅导出'));
    await click('#connect-close');
    const fixture = template.split('\n').find((line) => line.startsWith('{"verbloreCapture"'));
    const payload = JSON.parse(fixture),
      sample = payload.records[0];
    payload.records.push({
      ...sample,
      source: 'ChatGPT',
      title: '记录两种平台的原话',
      kind: '研究',
      text: '### 用户\n如何保护隐私？\n### 助手\n先去掉身份信息。',
    });
    const pasted = '```json\n' + JSON.stringify(payload) + '\n```';
    await p.evaluate((s) => navigator.clipboard.writeText(s), pasted);
    await p.keyboard.press('ControlOrMeta+v');
    await visible('#paste-input');
    assert.equal(await p.locator('#paste-input').inputValue(), pasted);
    await p.keyboard.press('Escape');
    await waitMain();
    await act('import');
    await click('#paste-toggle');
    await p.locator('#paste-review').filter({ hasText: '已识别 2 条' }).waitFor();
    assert.equal(await p.locator('#paste-input').inputValue(), pasted);
    assert.equal(await p.locator('.entry').count(), 0);
    await submit();
    await waitMain();
    await title(sample.title);
    assert.equal(await p.locator('.entry').count(), 2);
    assert.equal(
      await p
        .locator('.facts span')
        .first()
        .textContent()
        .then((x) => x.trim()),
      'Gemini',
    );
    await act('format');
    assert.equal(await p.locator('.prose').textContent(), sample.text);
    await act('import');
    await click('#paste-toggle');
    await p.locator('#paste-input').fill('{"verbloreCapture": 1, "records":[{"title":"错误"}]}');
    await submit();
    await visible('#failure');
    assert.equal(await p.locator('.entry').count(), 2);
    await p.locator('#paste-input').fill(JSON.stringify(payload));
    await submit();
    await waitMain();
    await p.locator('#notice').filter({ hasText: '跳过 2' }).waitFor();
    assert.equal(await p.locator('.entry').count(), 2);
    await act('import');
    await click('#import-prompt');
    assert.equal(await p.evaluate(() => navigator.clipboard.readText()), template);
    await p.keyboard.press('Escape');
    console.log('Verified prompt, agent configs, paste, preview, rejection and duplicate import.');

    await act('import');
    await submit();
    await visible('#failure');
    await p.locator('#file').setInputFiles('examples/conversations.json');
    await p.locator('#modal select[name=project]').selectOption({ label: '＋ 新建项目' });
    await p.locator('#new-project').fill('演示项目');
    await submit();
    await waitMain();
    await title('离线笔记');
    assert.equal(await p.locator('.entry').count(), 8);
    await search('冲突副本');
    await visible('.message.current mark');
    assert.match(await p.locator('.message.current').textContent(), /冲突副本/);
    await click('.message.current [data-action=anchor]');
    const link = await p.evaluate(() => navigator.clipboard.readText());
    assert(link.includes('/#g_') && link.endsWith('/2'));
    await p.goto(link);
    await p.reload();
    await visible('#msg-2.current');
    await act('favorite');
    await visible('[aria-pressed=true]');
    await act('edit');
    await p.locator('[name=tags]').fill('同步,离线');
    await submit();
    await waitMain();
    await visible('.labels [data-key=离线]');
    await click('#groups [data-key=离线]');
    await visible('#heading:text("离线")');
    await act('save');
    const input = '<img src=x onerror=alert(1)> **原文**\n' + '🌙'.repeat(1060) + '尾部精确定位';
    await p.locator('textarea').fill(input);
    await p.locator('[name=title]').fill('片段安全检查');
    await submit();
    await waitMain();
    await title('片段安全检查');
    assert.equal(await p.locator('article img').count(), 0);
    await act('format');
    assert.equal(await p.locator('.prose').textContent(), input);
    await act('message');
    assert.equal(await p.evaluate(() => navigator.clipboard.readText()), input);
    await search('尾部精确定位');
    await visible('#passage mark');
    await click('.current [data-action=anchor]');
    const deep = await p.evaluate(() => navigator.clipboard.readText());
    assert(deep.endsWith('/0/952'));
    await p.goto(deep);
    await p.reload();
    await visible('#passage');
    await p.waitForFunction(
      () => document.getElementById('passage')?.getBoundingClientRect().top < innerHeight,
    );
    const rect = await p.locator('#passage').boundingBox();
    assert(rect.y < 900 && rect.y > 80, JSON.stringify(rect));
    await act('manage');
    await click('#modal button[value=archive]');
    await waitMain();
    await click('#groups [data-key=archive]');
    await title('片段安全检查');
    await act('manage');
    await click('#modal button[value=remove]');
    await submit();
    await waitMain();
    await visible('#entries .nothing');
    await click('#groups [data-key=all]');
    await act('import');
    const text = '# 检索验证\n## 用户\n我的记录\n## 助手\n保留依据';
    await p.locator('#file').setInputFiles(
      ['Codex-1', 'ChatGPT-1'].map((n) => ({
        name: n + '.md',
        mimeType: 'text/markdown',
        buffer: Buffer.from(text),
      })),
    );
    await submit();
    await waitMain();
    await title('检索验证');
    await act('filters');
    await p.locator('select[name=source]').selectOption('Codex');
    await submit();
    await waitMain();
    await visible('.facts :text("Codex-1.md")');
    await p.waitForFunction(() => document.querySelector('#counter').textContent === '1');
    assert.equal(await p.locator('.entry').count(), 1);
    await click('[data-action=removefilter]');
    await p.locator('#counter').filter({ hasText: '9' }).waitFor();
    await act('order');
    await click('button[value=oldest]');
    await title('从语音');
    const firstOld = await p.locator('.entry').first().getAttribute('data-id');
    for (const sort of ['newest', 'saved', 'newest']) {
      await act('order');
      await click('button[value=' + sort + ']');
      await waitMain();
      await p.locator('#collection:not([aria-busy])').waitFor();
      if (sort === 'saved') assert.match(await p.locator('.entry time').first().innerText(), /保存于/);
      else {
        assert.notEqual(await p.locator('.entry').first().getAttribute('data-id'), firstOld);
        assert.doesNotMatch(await p.locator('.entry time').first().innerText(), /未知|保存于/);
      }
      await act('order');
      await visible('button[value=' + sort + '] svg:last-child');
      await p.keyboard.press('Escape');
    }
    console.log('Verified oldest / newest / saved / newest round trip.');
    await act('status');
    await click('[data-tab=sources]');
    await visible('.address');
    await p.keyboard.press('Escape');
    for (const width of [1440, 1110, 834, 768, 390, 320]) {
      await p.setViewportSize({ width, height: 820 });
      if (width === 390) {
        await click('.toolbar .narrow');
        for (const platform of ['ChatGPT', 'Codex']) {
          await click('#groups [data-action=source][data-key=' + platform + ']');
          await visible('#apply-nav:enabled');
          assert(await p.locator('#shell.show-nav').count());
        }
        assert.equal(await p.locator('.source-filter[aria-pressed=true]').count(), 2);
        await click('#apply-nav');
        await p.locator('#shell:not(.show-nav)').waitFor();
        await click('.toolbar .narrow');
        await click('#groups [data-key=all]');
        await act('open');
        await visible('#reader');
        await act('back');
        await visible('#collection');
      }
      const ok = await p.evaluate(
        () =>
          document.documentElement.scrollWidth <= innerWidth &&
          Array.from(document.querySelectorAll('#collection,#reader,.toolbar')).every(
            (el) => el.scrollWidth <= el.clientWidth + 1,
          ),
      );
      assert(ok, 'horizontal overflow at ' + width);
    }
    assert(!/undefined|\[object Object\]/.test(await p.locator('body').textContent()));
    await p.setViewportSize({ width: 1200, height: 900 });
    await act('save');
    const rich = [
      '### 时间线',
      '',
      '**当前\ue200entity\ue202["company","星河与海","Project"]\ue201** 已确定。**中期的“测试条件”**里需要引用[文献](https://example.org/page)。',
      '',
      '---',
      '',
      '| 项目 | 数字 |',
      '|---|---:|',
      '| 原文标记 | 10 |',
      '',
      '> 引用原文',
      '',
      '1. 第一项',
      '2. 第二项',
      '',
      '```go',
      'x := "原样"',
      '```',
      '',
      '[不能执行](javascript:alert(1))',
      '![不自动联网](https://example.org/dont-load.png)',
      '\ue200genui\ue202{"chart":{"content":{"xKey":"date","series":[{"dataKey":"n","label":"数量"}],"data":[{"date":"3月","n":42}]}}}\ue201',
    ].join('\n');
    await p.locator('textarea').fill(rich);
    await p.locator('[name=title]').fill('中文富文本表格检查');
    await submit();
    await waitMain();
    await title('中文富文本表格检查');
    await visible('.rich table');
    assert.equal(await p.locator('.rich table').count(), 2);
    assert.equal(await p.locator('.rich hr,.rich img,.rich a[href^=javascript]').count(), 0);
    assert.equal(await p.locator('.rich a[href="https://example.org/page"]').count(), 1);
    assert.equal(await p.locator('.rich blockquote').count(), 1);
    assert.equal(await p.locator('.rich ol li').count(), 2);
    assert.match(await p.locator('.rich strong').first().textContent(), /星河与海/);
    assert(!/[\ue200-\ue202]|\*\*/.test(await p.locator('.rich').innerText()));
    await act('copycode');
    assert.equal((await p.evaluate(() => navigator.clipboard.readText())).trim(), 'x := "原样"');
    await search('原文标记');
    await visible('.rich td mark');
    await act('format');
    assert.equal(await p.locator('.plain').textContent(), rich);
    await act('format');
    await visible('.rich table');
    await act('import');
    const phrase = '不同服务对同一篇研究笔记进行交叉核对';
    for (const source of ['Codex', 'Antigravity', 'Gemini']) {
      await p.locator('select[name=source]').selectOption(source);
      await p
        .locator('#file')
        .setInputFiles({ name: 'plan.txt', mimeType: 'text/plain', buffer: Buffer.from(phrase) });
    }
    const notebook = (body, date) => ({
      name: 'notebook.json',
      mimeType: 'application/json',
      buffer: Buffer.from(
        JSON.stringify({
          notebookId: 'ui-test-book',
          notes: [{ id: 'a1', title: '多方合作项目', content: body, updated_at: date }],
        }),
      ),
    });
    await p.locator('select[name=source]').selectOption('NotebookLM');
    await p.locator('#file').setInputFiles(notebook(phrase, '2026-01-10T12:01:00Z'));
    assert.equal(await p.locator('.batch').count(), 4);
    await submit();
    await waitMain();
    await visible('.source-details');
    await click('.source-details summary');
    await p.locator('.source-details button').filter({ hasText: 'NotebookLM' }).click();
    await title('多方合作项目');
    const updated = phrase + '，改用新版本';
    await act('import');
    await p.locator('#file').setInputFiles(notebook(updated, '2026-01-11T12:01:00Z'));
    await submit();
    await waitMain();
    await p.locator('article .prose').filter({ hasText: '改用新版本' }).first().waitFor();
    await click('.source-details summary');
    await act('version');
    assert.equal(await p.locator('.versions-body p').textContent(), phrase);
    await submit();
    await waitMain();
    await p
      .locator('article .prose')
      .filter({ hasText: new RegExp('^' + phrase + '$') })
      .first()
      .waitFor();
    await act('status');
    await visible('[name=embedding-mode]');
    assert.equal(await p.locator('[name=summary-mode]').inputValue(), 'local');
    await p.locator('[name=embedding-mode]').selectOption('external');
    await p.locator('[name=embedding-externalBase]').fill('https://example.org/v1');
    await p.locator('[name=embedding-externalModel]').fill('mock');
    await p.locator('[name=embedding-key]').fill('no-secret');
    await p.locator('[name=embedding-inputRate]').fill('1');
    await submit();
    await visible('#failure');
    assert.match(await p.locator('#failure').innerText(), /请确认/);
    await p.locator('[name=embedding-key]').fill('');
    await p.locator('[name=embedding-mode]').selectOption('off');
    await p.locator('[name=reranker-mode]').selectOption('local');
    assert.equal(await p.locator('[data-probe=reranker]').isDisabled(), false);
    assert.equal(await p.locator('[data-probe=reranker]').textContent(), '测试连接');
    await p.locator('[name=reranker-mode]').selectOption('off');
    await click('[data-tab=sources]');
    await p.locator('[name=inbox]').check();
    await submit();
    await p.locator('#saved-status').filter({ hasText: '设置已保存' }).waitFor();
    assert.equal(await p.locator('#modal').isVisible(), true);
    await p.keyboard.press('Escape');
    await waitMain();
    await act('status');
    await click('[data-tab=sources]');
    assert.equal(await p.locator('[name=inbox]').isChecked(), true);
    await p.keyboard.press('Escape');
    await p.setViewportSize({ width: 1200, height: 900 });
    const mobile = await browser.newPage({ viewport: { width: 390, height: 820 } });
    const requests = [];
    mobile.on('request', (r) => {
      if (r.url().startsWith('http')) requests.push(r.url());
    });
    await mobile.goto(require('node:url').pathToFileURL(path.resolve('web/capture.html')).href);
    await mobile.locator('textarea').fill('离线采集回读验证');
    await mobile.locator('select[name=source]').selectOption('Gemini');
    await mobile.locator('input[type=file]').setInputFiles({
      name: 'sound.wav',
      mimeType: 'audio/wav',
      buffer: Buffer.from('RIFF1234WAVEtest'),
    });
    const [download] = await Promise.all([
      mobile.waitForEvent('download'),
      mobile.locator('[type=submit]').click(),
    ]);
    const clip = fs.readFileSync(await download.path());
    assert.equal(JSON.parse(clip).records.length, 1);
    assert.equal(requests.length, 0);
    await mobile.close();
    await act('import');
    await p
      .locator('#file')
      .setInputFiles({ name: 'mobile.json', mimeType: 'application/json', buffer: clip });
    await submit();
    await waitMain();
    await title('离线采集回读验证');
    await p.locator('.entry').filter({ hasText: 'sound.wav' }).click();
    await visible('audio[controls]');
    await act('status');
    await click('[data-tab=sources]');
    await click('button:text("复制 Gemini CLI 配置")');
    const mcp = JSON.parse(await p.evaluate(() => navigator.clipboard.readText()));
    assert.equal(mcp.mcpServers.verblore.httpUrl, url + '/mcp/gemini');
    await click('[data-tab=grants]');
    await visible('.grant-empty');
    await click('#grant-copy');
    const hookup = await p.evaluate(() => navigator.clipboard.readText());
    assert(hookup.includes('-mcp-login -mcp-client codex'));
    assert.doesNotMatch(hookup, /sk-verblore-|auth\/settings\.json|access_token/);
    await p.keyboard.press('Escape');
    assert.deepEqual(errors, []);
    console.log('Verified rich text, source grouping, revision restoration and model/inbox settings.');
    const project = '本次导入演示';
    const count = async (n) =>
      p.waitForFunction(
        (n) =>
          document.querySelector('#counter').textContent === String(n) &&
          !document.querySelector('#collection[aria-busy]'),
        n,
      );
    const create = async (source, titleText, date, tags) => {
      await act('save');
      await p.locator('#modal [name=project]').fill(project);
      await p.locator('#modal [name=source]').selectOption(source);
      await p.locator('#modal [name=text]').fill('决定使用本地存储并定期自检。' + titleText);
      await p.locator('#modal [name=title]').fill(titleText);
      await p.locator('#modal [name=date]').fill(date);
      await p.locator('#modal [name=tags]').fill(tags);
      await submit();
      await waitMain();
      await title(titleText);
      return await p.locator('.entry.selected').first().getAttribute('data-id');
    };
    const record = await create(
      'ChatGPT',
      '原始记录甲',
      '2023-03-05',
      '共用,平台甲,第壹,第贰,第叁,第肆,第伍,冷门词条',
    );
    await visible('.trace');
    await click('.trace summary');
    await visible('.trace:has-text("首次入库")');
    assert.match(await p.locator('.trace').innerText(), /2023年3月5日/);
    await act('edit');
    await p.locator('#modal [name=source]').selectOption('Gemini');
    await p.locator('#modal [name=date]').fill('2023-05-01');
    await submit();
    await waitMain();
    await visible('.facts:has-text("2023年5月1日")');
    await click('#msg-0 [data-action=remember]');
    await p.locator('[name=topic]').fill('存储经验');
    await p.locator('[name=type]').selectOption('knowledge');
    await p.locator('[name=statement]').fill('本地保存后需要定期自检。');
    await submit();
    await waitMain();
    await visible('.insight-stack [data-do=lock]');
    for (const action of ['lock', 'unlock']) {
      await click('.insight-stack [data-do=' + action + ']');
      await submit();
      await waitMain();
      await visible('.insight-stack [data-do=' + (action === 'lock' ? 'unlock' : 'lock') + ']');
    }
    await act('library');
    await visible('#modal [data-fact]');
    await p.keyboard.press('Escape');
    await act('status');
    await click('[data-tab=auto]');
    await visible('[data-pane=auto]');
    await p.keyboard.press('Escape');
    await create('Codex', '原始记录乙', '2023-01-12', '共用,平台乙');
    await create('DeepSeek', '原始记录丙', '', '另一组');
    await click('#groups [data-action=project][data-key="' + project + '"]');
    await count(3);
    await act('import');
    const destination = p.locator('#modal select[name=project]');
    assert.equal(await destination.inputValue(), project);
    await destination.selectOption('演示项目');
    await click('#paste-toggle');
    await p.locator('#paste-input').fill(pasted);
    assert.equal(await p.locator('#paste-project').inputValue(), '');
    await p.locator('#paste-project').selectOption('演示项目');
    await p.locator('#paste-review').filter({ hasText: '演示项目' }).waitFor();
    await click('#paste-toggle');
    assert.equal(await destination.inputValue(), '演示项目');
    await p.keyboard.press('Escape');
    assert.equal(await p.locator('.entry strong').first().textContent(), '原始记录甲');
    assert.equal(await p.locator('#groups .tag').count(), 5);
    assert.equal(await p.locator('#groups [data-action=source]').count(), 3);
    await act('tags');
    await p.locator('.catalog [type=search]').fill('冷门');
    await click('[data-label="冷门词条"]');
    await count(1);
    await click('#groups [data-action=tag][data-key="冷门词条"]');
    await count(3);
    for (const [x, n] of [
      ['Gemini', 1],
      ['Codex', 2],
    ]) {
      await click('#groups [data-action=source][data-key=' + x + ']');
      await count(n);
    }
    await act('filters');
    await p.locator('[name=channel]').selectOption('manual');
    await submit();
    await waitMain();
    await count(2);
    await click('#choices [data-source=Gemini]');
    await count(1);
    await title('原始记录乙');
    await act('projects');
    await visible('#impact [name=confirm]');
    await p.locator('#impact [name=confirm]').fill('本次导入');
    assert(await p.locator('#modal [type=submit]').isDisabled());
    await click('#dismiss');
    assert((await p.request.get(url + '/api/memories/' + record)).ok());
    await act('projects');
    await visible('#impact [name=confirm]');
    await p.locator('#impact [name=confirm]').fill(project);
    await click('#impact .retain summary');
    await p.locator('#impact input[type=checkbox]').check();
    assert(await p.locator('#modal [type=submit]').isDisabled());
    await p.locator('#impact textarea').fill('定期检查数据能否正常恢复。');
    await submit();
    await waitMain();
    await p.locator('#groups [data-key="' + project + '"]').waitFor({ state: 'detached' });
    await visible('#groups [data-key="保留的经验"]');
    assert.equal((await p.request.get(url + '/api/memories/' + record)).status(), 404);
    assert.equal(await p.locator('#choices button').count(), 0);
    assert.deepEqual(errors, []);
    console.log(
      'Verified date edits, tag search, source combinations, channel, lock/review and project deletion with a rewritten lesson.',
    );

    await testOverview(p, url);
    await p.setViewportSize({ width: 1280, height: 900 });
    const target = '云端 / 离线 & 演示';
    for (const mode of ['file', 'paste']) {
      await act('import');
      const name = '项目切换验证-' + mode;
      if (mode === 'file') {
        await destination.selectOption(target);
        await p.locator('#file').setInputFiles({
          name: name + '.txt', mimeType: 'text/plain', buffer: Buffer.from(name),
        });
      } else {
        await click('#paste-toggle');
        await p.locator('#paste-input').fill(JSON.stringify({
          verbloreCapture: 1, records: [{ ...sample, title: name, text: name }],
        }));
        await p.locator('#paste-project').selectOption(target);
      }
      await submit();
      await waitMain();
      await title(name);
      await act('edit');
      assert.equal(await p.locator('#modal input[name=project]').inputValue(), target);
      await p.keyboard.press('Escape');
    }

    // Verify manual refresh button + synced local referenced file links & preview modal.
    const accessKey = JSON.parse(fs.readFileSync(keyFile, 'utf8')).access_token;
    const localDocPath = '/Users/demo/.gemini/antigravity/brain/ref-session-01/verblore_arch.md';
    const syncRes = await p.request.post(url + '/api/sync/session', {
      headers: { Authorization: 'Bearer ' + accessKey, 'Content-Type': 'application/json' },
      data: {
        device: 'ui-test-mac',
        batch_key: 'ui-ref-file-1',
        client: 'Antigravity',
        session_id: 'ref-session-01',
        project: 'Verblore',
        title: '架构图与引用文件验证',
        messages: [
          { role: 'user', text: '请生成架构文档', at: '2026-12-16T15:30:00Z' },
          {
            role: 'assistant',
            text: '请查看完整文档：[verblore_arch.md](file://' + localDocPath + ')。',
            at: '2026-12-16T15:31:00Z',
          },
        ],
        files: [
          {
            path: localDocPath,
            name: 'verblore_arch.md',
            mime: 'text/markdown; charset=utf-8',
            data: Buffer.from('# Verblore 架构说明\n\n这是随会话上传的本地引用文档。').toString('base64'),
          },
        ],
      },
    });
    assert(syncRes.ok(), await syncRes.text());
    await p.locator('[data-action=refresh]').click();
    await p.locator('#notice').filter({ hasText: '已刷新' }).waitFor();
    await p.locator('.entry').filter({ hasText: '架构图与引用文件验证' }).first().click();
    await p.locator('.ref-files').filter({ hasText: '引用文件 · 1' }).waitFor();
    const inlineLink = p.locator('#reader .file-ref-link').filter({ hasText: 'verblore_arch.md' });
    await inlineLink.waitFor();
    await inlineLink.click();
    await p.locator('#modal.file-viewer').waitFor();
    await p.locator('#file-modal-content').filter({ hasText: '这是随会话上传的本地引用文档。' }).waitFor();
    await p.locator('#file-toggle-raw').click();
    await p.locator('#file-modal-content pre code').filter({ hasText: '# Verblore 架构说明' }).waitFor();
    const dlHref = await p.locator('#modal a[download]').getAttribute('href');
    assert(dlHref && dlHref.startsWith('/api/files/'));
    const dlRes = await p.request.get(url + dlHref);
    assert.equal(dlRes.status(), 200);
    assert((await dlRes.text()).includes('这是随会话上传的本地引用文档。'));
    await p.keyboard.press('Escape');
    await p.locator('#modal').waitFor({ state: 'hidden' });

    // Verify per-entry hover quick actions, Antigravity-style floating popover menu, and batch archive/delete.
    const quickOne = await p.request.post(url + '/api/memories', {
      headers: { Origin: url },
      data: { project: 'QuickOps', title: '快捷归档验证条目', text: '测试悬停快捷归档与撤销' },
    });
    assert(quickOne.ok(), await quickOne.text());
    const quickTwo = await p.request.post(url + '/api/memories', {
      headers: { Origin: url },
      data: { project: 'QuickOps', title: '菜单与批量清理条目', text: '测试单条更多菜单与批量删除' },
    });
    assert(quickTwo.ok(), await quickTwo.text());
    await p.locator('[data-action=refresh]').click();
    await p.locator('#notice').filter({ hasText: '已刷新' }).waitFor();
    await p.locator('#groups [data-action=project]').filter({ hasText: 'QuickOps' }).click();
    await p.locator('.entry').filter({ hasText: '快捷归档验证条目' }).waitFor();
    const row1 = p.locator('.entry').filter({ hasText: '快捷归档验证条目' }).first();
    await row1.hover();
    await row1.locator('[data-action=quick-archive]').click();
    await p.locator('#notice').filter({ hasText: '已归档' }).waitFor();
    await row1.waitFor({ state: 'detached' });
    // Undo via toast button restores immediately.
    await p.locator('#notice .notice-undo').click();
    await p.locator('.entry').filter({ hasText: '快捷归档验证条目' }).waitFor();
    // Open floating popover menu on a row and toggle favorite + move to another project + undo without opening the row first.
    const row2 = p.locator('.entry').filter({ hasText: '菜单与批量清理条目' }).first();
    await row2.hover();
    await row2.locator('[data-action=entry-menu]').click();
    await p.locator('#entry-popover:not([hidden])').waitFor();
    await p.locator('#entry-popover [data-op=favorite]').click();
    await p.locator('#notice').filter({ hasText: '已收藏' }).waitFor();
    await row2.hover();
    await row2.locator('[data-action=entry-menu]').click();
    await p.locator('#entry-popover [data-op=move]').click();
    await p.locator('#modal').filter({ hasText: '迁移到其他项目' }).waitFor();
    await p.locator('#move-project').selectOption({ label: '＋ 新建项目' });
    await p.locator('#move-new-project').fill('MovedDest');
    await submit();
    await waitMain();
    await p.locator('#notice').filter({ hasText: '已迁移到「MovedDest」' }).waitFor();
    await row2.waitFor({ state: 'detached' });
    await p.locator('#notice .notice-undo').click();
    await p.locator('.entry').filter({ hasText: '菜单与批量清理条目' }).waitFor();
    // Cross-client resume dialog: switch client & context depth, verify CLI/MCP/prompt copy.
    await p.locator('.entry').filter({ hasText: '菜单与批量清理条目' }).first().click();
    await p.locator('#reader [data-action=resume]').click();
    await p.locator('#modal.resume-dialog').waitFor();
    await p.waitForFunction(() => document.querySelector('#resume-prompt')?.value.includes('<verblore-evidence>'));
    assert(await p.locator('#resume-cli-cmd').innerText().then((t) => t.includes('verblore -resume')));
    await p.locator('#resume-client').selectOption('antigravity');
    await p.waitForFunction(() => document.querySelector('#resume-cli-cmd')?.textContent.includes('-mcp-client antigravity'));
    await p.locator('#resume-copy-cli').click();
    const cliCopied = await p.evaluate(() => navigator.clipboard.readText());
    assert(cliCopied.includes('-mcp-client antigravity'));
    await p.locator('#resume-turns').selectOption('0');
    await p.waitForFunction(() => document.querySelector('#resume-cli-cmd')?.textContent.includes('-resume-turns 0'));
    await p.locator('#modal button[type=submit]').click();
    await waitMain();
    const promptCopied = await p.evaluate(() => navigator.clipboard.readText());
    assert(promptCopied.includes('<verblore-evidence>') && promptCopied.includes('仅摘要模式'));

    // Batch select & batch move both rows to MovedDest, then batch delete them there.
    await p.locator('[data-action=batch-toggle]').click();
    await p.locator('#batch-bar:not([hidden])').waitFor();
    await p.locator('[data-action=batch-select-all]').click();
    await p.locator('#batch-bar').filter({ hasText: '已选 2 条' }).waitFor();
    await p.locator('[data-action=batch-move]').click();
    await p.locator('#modal').filter({ hasText: '迁移已选 2 条记忆' }).waitFor();
    await p.locator('#move-project').selectOption({ label: '＋ 新建项目' });
    await p.locator('#move-new-project').fill('MovedDest');
    await submit();
    await waitMain();
    await p.locator('#notice').filter({ hasText: '已迁移 2 条记忆到「MovedDest」' }).waitFor();
    await p.locator('#groups [data-action=project]').filter({ hasText: 'MovedDest' }).click();
    await p.locator('.entry').nth(1).waitFor();
    // Drag a memory row onto a sidebar project folder to migrate it, then undo via toast.
    const dragSource = p.locator('.entry').filter({ hasText: '快捷归档验证条目' }).first();
    const dragTarget = p.locator('#groups [data-action=project]').filter({ hasText: 'Verblore' }).first();
    await dragSource.dragTo(dragTarget);
    await p.locator('#notice').filter({ hasText: '已迁移到「Verblore」' }).waitFor();
    await dragSource.waitFor({ state: 'detached' });
    await p.locator('#notice .notice-undo').click();
    await p.locator('.entry').filter({ hasText: '快捷归档验证条目' }).waitFor();
    await p.locator('[data-action=batch-toggle]').click();
    await p.locator('[data-action=batch-select-all]').click();
    await p.locator('[data-action=batch-delete]').click();
    await p.locator('#modal').filter({ hasText: '删除已选 2 条记忆' }).waitFor();
    await submit();
    await waitMain();
    await p.locator('#notice').filter({ hasText: '已删除 2 条记忆' }).waitFor();

    assert.deepEqual(errors, []);
    console.log(
      'Verified browser import, search, copy, links, archive/delete, hover quick actions, popover menu, batch cleanup, filters, Markdown, escaping, refresh button, referenced files and responsive layout.',
    );
  } finally {
    await browser.close();
  }
}
(async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'verblore-ui-'));
  const listener = net.createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const port = listener.address().port;
  listener.close();
  const app = spawn(
    process.env.VERBLORE_UI_BINARY || './bin/verblore',
    ['-data', dir, '-port', String(port), '-ollama', ''],
    {
      stdio: ['ignore', 'ignore', 'pipe'],
    },
  );
  try {
    await Promise.race([
      once(app.stderr, 'data'),
      once(app, 'exit').then(() => {
        throw Error('server failed');
      }),
    ]);
    await test('http://127.0.0.1:' + port,path.join(dir,'auth/settings.json'));
  } finally {
    app.kill('SIGTERM');
    if (app.exitCode === null) await once(app, 'exit');
    fs.rmSync(dir, { recursive: true, force: true });
  }
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
