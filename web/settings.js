import { clients, setup } from './connect.js';
import { $, api, esc, ico, copyText, notify, drawNav, st, logout } from './view.js';

const modal = $('#modal');
const actions = ['embedding', 'summary'];
const allFeatures = ['embedding', 'summary', 'reranker'];
const providers = { embedding: '向量检索', summary: '内容整理', reranker: '重排服务' };

function profileBar(key, activeName) {
  return `<div class="profile-bar">
  <select data-profile-select="${key}" aria-label="${providers[key]}已保存配置"></select>
  <button type="button" class="test" data-profile-add="${key}">+ 新建配置</button>
  <button type="button" class="test" data-profile-del="${key}">删除</button>
 </div>
 <div class="profile-name-wrap" data-profile-name-wrap="${key}">
  <label>配置名称<input autocomplete="off" name="${key}-profileName" maxlength="64" placeholder="例如：DeepSeek / SiliconFlow / 本地 Ollama" value="${esc(activeName || '')}"></label>
 </div>`;
}

function formatWorkerStatus(status) {
  if (!status) return '尚未收到本机 CLI Worker 上报。';
  const parts = [];
  if (status.last_at) {
    parts.push(`最近完成：${new Date(status.last_at).toLocaleString('zh-CN')}`);
    if (status.device) parts.push(`设备 ${status.device}`);
    if (status.backend) parts.push(`后端 ${status.backend}`);
  } else {
    parts.push('尚未收到本机 Worker 执行记录');
  }
  parts.push(`累计完成 ${status.completed || 0} 条`);
  if (status.pending_jobs) parts.push(`待整理 ${status.pending_jobs} 条（到期 ${status.due_jobs || 0}）`);
  if (status.last_error) parts.push(`最近异常：${status.last_error}`);
  return parts.join(' · ');
}

function provider(key, p, workerStatus) {
  const name = (field) => key + '-' + field;
  const isVector = key === 'embedding';
  const input = (field, label, hint, type = 'text') =>
    `<label>${label}<input autocomplete="off" name="${name(field)}" placeholder="${esc(hint)}" type="${type}" ${type === 'number' ? 'min="0" step="any"' : ''} value="${esc(p[field] || '')}"></label>`;
  const modeOpts = isVector
    ? { local: '本地 Ollama', external: '外部 API', off: '关闭' }
    : {
        local: '本地 Ollama',
        external: '外部 API',
        worker: '本机 CLI Worker（远端电脑 Codex / Antigravity 领单）',
        cli: '服务器本机 CLI（同机 Codex / Antigravity 直接执行）',
        off: '关闭',
      };
  const installCmd = `curl -fsSL ${location.origin}/install.sh | sh`;
  const winInstallCmd = `irm ${location.origin}/install.ps1 | iex`;
  const manualWorkerCmd = `verblore -worker-once -server ${location.origin}`;
  return `<section class="model-set" data-feature="${key}">
 <div class="set-title"><strong>${ico(isVector ? 'Layers' : 'Sparkles')}${providers[key]}</strong>
 <select name="${name('mode')}" aria-label="${providers[key]}提供方">${Object.entries(modeOpts)
   .map(
     ([value, title]) => `<option value="${value}" ${value === p.mode ? 'selected' : ''}>${title}</option>`,
   )
   .join('')}</select></div>
 <p class="help">${isVector ? '为未归档文本和搜索词生成向量。可保存多套配置随时切换，每次仅激活当前选中项。' : '用于自动整理与按需提炼要点。支持切换为本机 CLI Worker，直接复用已登录的 Codex 或 Antigravity CLI 免费整理。'}</p>
 ${profileBar(key, '')}
 <div class="pair" data-mode="local">
 ${input('base', 'Ollama 地址', 'http://127.0.0.1:11434')}
 ${input('model', '本地模型名', isVector ? 'qwen3-embedding:0.6b-q8_0' : 'qwen3:4b')}
 </div>
 <div class="fields" data-mode="external">
 <div class="pair">${input('externalBase', 'Base URL', 'https://example.com/v1')}
 ${input('externalModel', '模型 ID', '填写服务商提供的名称')}</div>
 <p class="help">使用 OpenAI 兼容格式，地址后自动追加 ${isVector ? '/embeddings' : '/chat/completions'}。</p>
 ${input('key', 'API Key', p.hasKey ? '已保存，留空不变。更换地址请重新输入' : '密钥保存在本机配置文件', 'password')}
 <label class="check" data-clear-key-wrap="${key}" ${p.hasKey ? '' : 'hidden'}><input name="${name('clearKey')}" type="checkbox">清除已保存的密钥</label>
 <div class="pair">${input('inputRate', '输入单价（元 / 百万 Token）', '按实际费率填写', 'number')}
 ${isVector ? '' : input('outputRate', '输出单价（元 / 百万 Token）', '按实际费率填写', 'number')}</div>
 ${isVector ? `<label class="check consent"><input name="confirm" type="checkbox">我同意将已有和未来的未归档文本片段、标题和搜索词发送至上述向量服务，启用后会重建索引。</label>` : '<p class="help">每次提炼会把选中的对话原文发送给上述服务。</p>'}
 </div>
 ${isVector ? '' : `<div class="fields" data-mode="worker">
 <p class="help">云端不发起外部整理 API 请求，实时同步的对话静默 5 分钟后自动排单，由任意一台已接入电脑上的 <code>codex</code> 或 <code>agy</code>（Antigravity CLI）领单整理并回写云端（双端自动探测与容错降级，仍支持锁定保护与一键撤销）。</p>
 <small id="worker-status" class="help" role="status">${esc(formatWorkerStatus(workerStatus))}</small>
 <p class="help">新设备一键接入（含 MCP、Hook 与 15 分钟本机 Worker 定时兜底）：</p>
 <button class="test" type="button" data-copy="${esc(installCmd)}">${ico('Copy', 15)} <code>${esc(installCmd)}</code></button>
 <button class="test" type="button" data-copy="${esc(winInstallCmd)}">${ico('Copy', 15)} <code>${esc(winInstallCmd)}</code></button>
 <p class="help">也可在已安装设备随时手动触发一次整理：</p>
 <button class="test" type="button" data-copy="${esc(manualWorkerCmd)}">${ico('Copy', 15)} <code>${esc(manualWorkerCmd)}</code></button>
 </div>
 <div class="fields" data-mode="cli">
 <p class="help">直接在当前 Verblore 所在服务器/主机上拉起已登录的 <code>codex</code> 或 <code>agy</code> CLI 执行后台结构化整理与空间分类（支持包含 <code>vault</code> 在内的全部空间，零整理 API 费，不依赖远程 Mac 开机）。</p>
 <label>CLI 后端优先级<input autocomplete="off" name="summary-cliBackend" placeholder="auto（默认优先 codex，自动降级 antigravity）" value="${esc(p.mode === 'cli' ? p.model || 'auto' : 'auto')}"></label>
 <small class="help" role="status">${esc(formatWorkerStatus(workerStatus))}</small>
 </div>`}
 <button type="button" class="test" data-probe="${key}">测试连接</button></section>`;
}
function formatRerankStatus(status) {
  const label = {
    off: '已关闭', idle: '已开启，尚未测试', running: '正在打分', ready: '上次连接测试通过',
    applied: '上次重排成功', busy: '服务繁忙', budget: '月预算不足', offline: '未连接', invalid: '评分无效', timeout: '上次请求超时',
  }[status.state] || status.state;
  return `已保存的配置 · ${label}${status.ms ? ' · ' + status.ms + ' 毫秒' : ''}${status.state === 'applied' ? ' · ' + status.candidates + ' 条' : ''}`;
}
function reranker(config, status) {
  const mode = config.mode || (config.enabled ? 'local' : 'off');
  const input = (field, text, hint, type = 'text') =>
    `<label>${text}<input autocomplete="off" name="reranker-${field}" placeholder="${esc(hint)}" type="${type}" ${type === 'number' ? 'min="0" step="any"' : ''} value="${esc(config[field] || '')}"></label>`;
  return `<section class="model-set" data-feature="reranker">
 <div class="set-title"><strong>${ico('Layers')}重排服务</strong>
 <select name="reranker-mode" aria-label="本地重排">
 <option value="off" ${mode === 'off' ? 'selected' : ''}>关闭</option>
 <option value="local" ${mode === 'local' ? 'selected' : ''}>本机 Qwen3</option>
 <option value="external" ${mode === 'external' ? 'selected' : ''}>外部 API（云端推荐）</option>
 </select></div>
 <p class="help">为主动混合检索的模糊问句重排前 15 条候选。可保存多套配置随时切换，每次仅激活当前选中项。</p>
 ${profileBar('reranker', '')}
 <div class="fields" data-mode="local">
 <details class="help rank-setup"><summary>在 Mac 上启动 Qwen3-Reranker-0.6B</summary>
 <p>在项目目录首次准备模型</p><code>sh scripts/reranker/prepare.sh</code>
 <p>需要重排时启动，按 Ctrl+C 停止</p>
 <code>.local/reranker/venv/bin/python scripts/reranker/serve.py --port <span id="rank-port"></span></code></details>
 <div class="pair">
 <label>127.0.0.1 端口<input name="reranker-port" type="number" min="1024" max="65535" required value="${config.port}"></label>
 <label>超时（毫秒）<input name="reranker-timeout" type="number" min="100" max="10000" required value="${config.timeout_ms}"></label>
 </div>
 </div>
 <div class="fields" data-mode="external">
 <div class="pair">${input('externalBase', 'Base URL', 'https://api.siliconflow.cn/v1')}
 ${input('externalModel', '模型 ID', 'Qwen/Qwen3-Reranker-0.6B')}</div>
 <p class="help">兼容标准 /rerank 接口（SiliconFlow / Jina / Cohere / DashScope 等）。</p>
 ${input('key', 'API Key', config.hasKey ? '已保存，留空不变。更换地址请重新输入' : '密钥保存在本机配置文件', 'password')}
 <label class="check" data-clear-key-wrap="reranker" ${config.hasKey ? '' : 'hidden'}><input name="reranker-clearKey" type="checkbox">清除已保存的密钥</label>
 <div class="pair">${input('inputRate', '输入单价（元 / 百万 Token）', '按实际费率填写', 'number')}
 <label>超时（毫秒）<input name="reranker-ext-timeout" type="number" min="100" max="10000" value="${config.timeout_ms || 4000}"></label></div>
 </div>
 <p id="rank-vector-off" class="help">向量检索已关闭。可单独测试连接，搜索时不会重排。</p>
 <small id="rerank-status" class="help" role="status">${formatRerankStatus(status)}</small>
 <p class="help">服务繁忙、超时或不可用时沿用原排序。</p>
 <button type="button" class="test" data-probe="reranker">测试连接</button></section>`;
}
function connectors(data) {
  const addr = location.origin + '/mcp';
  const snippets = clients.slice(0, 3);
  return `<div class="fields">
 <label class="check"><input type="checkbox" name="inbox" ${data.settings.inbox ? 'checked' : ''}>自动导入收件箱</label>
 <p class="help">将导出包、会话、方案或附件放入下方目录。按「来源 / 项目」分文件夹，文件写完后自动入库。仅扫描该目录，保留原文件。</p>
 <button class="address" type="button" data-copy="${esc(data.inbox)}">${esc(data.inbox)} ${ico('Copy', 15)}</button>
 ${data.imports.length ? '<h3>最近的自动导入</h3>' + data.imports.map((x) => `<div class="recent"><b>${esc(x.file)}</b><small>${esc(x.result)}</small></div>`).join('') : ''}
 <h3>连接 AI 客户端</h3><p class="help">以下 HTTP 配置适合支持 OAuth 的本机客户端。首次连接时在浏览器授权。Codex 可运行 <code>codex mcp login verblore</code>。需要自动记忆时，请到「MCP 授权」复制完整接入指令。</p>
 <button class="address" type="button" data-copy="${esc(addr)}">${esc(addr)} ${ico('Copy', 15)}</button>
 <div class="ports">${snippets.map(([title, config]) => `<button type="button" class="test" data-copy="${esc(config)}">复制 ${title} 配置</button>`).join('')}</div>
 <output id="copied" role="status"></output>
 <h3>浏览器和移动端</h3><p class="help">电脑可从扩展菜单保存选中文字。云端部署后可直接用手机浏览器打开「移动端在线速记」（支持语音直录、快捷指令与仅写令牌），也保留离线采集页。</p>
 <div class="ports"><a href="/mobile" target="_blank" rel="noopener">打开移动端速记 (/mobile)</a><a href="/capture.html" download="Verblore-采集.html">下载离线采集页</a><a href="/extension.zip" download>获取浏览器扩展</a></div>
 </div>`;
}
function transcribeSection(t) {
  const cfg = t || { mode: 'off' };
  const mode = cfg.mode || 'off';
  return `<section class="model-set" data-transcribe-box>
    <div class="set-title"><strong>${ico('Sparkles')}语音转写（音频速记）</strong>
    <select name="transcribe-mode" aria-label="语音转写模式">
      <option value="off" ${mode === 'off' ? 'selected' : ''}>关闭（仅保存原音频）</option>
      <option value="local" ${mode === 'local' ? 'selected' : ''}>本机 Whisper CLI（零费用 · 含私密录音）</option>
      <option value="worker" ${mode === 'worker' ? 'selected' : ''}>本机 Worker 领单转写（推荐云端 · 含私密录音）</option>
      <option value="external" ${mode === 'external' ? 'selected' : ''}>外部 Whisper API（仅非私密录音）</option>
    </select></div>
    <p class="help">为移动端语音速记与上传音频自动转写文字并入检索。<b>私密 (vault) 空间录音硬禁止外发外部转写 API</b>，仅走本机或 Worker 转写。</p>
    <div class="fields" data-transcribe-ext ${mode === 'external' ? '' : 'hidden'}>
      <div class="pair">
        <label>Base URL<input autocomplete="off" name="transcribe-externalBase" placeholder="https://api.openai.com/v1" value="${esc(cfg.externalBase || '')}"></label>
        <label>模型名<input autocomplete="off" name="transcribe-externalModel" placeholder="whisper-1" value="${esc(cfg.externalModel || '')}"></label>
      </div>
      <label>API Key<input autocomplete="off" type="password" name="transcribe-key" placeholder="${cfg.hasKey ? '已保存，留空不变' : '填写语音转写 API Key'}"></label>
      <label class="check" ${cfg.hasKey ? '' : 'hidden'}><input type="checkbox" name="transcribe-clearKey">清除已保存的转写密钥</label>
    </div>
    <label>语言提示（可选）<input autocomplete="off" name="transcribe-language" placeholder="zh（留空自动识别）" maxlength="16" value="${esc(cfg.language || '')}"></label>
  </section>`;
}
function grantPanel() {
  return `<div class="fields">
    <section class="model-set grant-start">
      <h3>连接新客户端</h3>
      <p class="help">将指令交给能访问本机的 Agent，首次连接时在浏览器确认。授权时可单独勾选允许访问的记忆空间（默认不含私密 vault）。</p>
      <div class="set-title">
        <select id="grant-client" aria-label="选择接入客户端">${clients.map(([name], i) => `<option value="${i}">${esc(name)}</option>`).join('')}</select>
        <button type="button" class="btn" id="grant-copy">${ico('Copy', 15)}复制接入指令</button>
      </div>
      <p id="grant-copy-result" role="status"></p>
    </section>
    <section class="model-set">
      <h3>移动端 / 快捷指令仅写令牌（只写不读）</h3>
      <p class="help">专供 <a href="/mobile" target="_blank" rel="noopener">/mobile</a> 或 iOS 快捷指令写入文字与语音。该令牌禁止调用任何读取、检索或删除接口，丢手机也不泄露历史记忆。</p>
      <div class="pair">
        <label>令牌名称<input id="wo-name" placeholder="例如：iPhone 快捷指令" maxlength="64" autocomplete="off"></label>
        <div class="pair-action"><button type="button" class="btn" id="wo-create">生成仅写令牌</button></div>
      </div>
      <div id="wo-output" class="fields" hidden></div>
    </section>
    <div class="set-title"><h3 id="grants-heading">已授权客户端</h3><button class="test" type="button" id="grants-refresh">刷新</button></div>
    <p class="help">可按设备精细控制允许访问的记忆空间（工作 / 个人 / 闲聊 / 私密）。撤销立即生效，其他授权不受影响。</p>
    <div id="grant-list" class="fields" aria-labelledby="grants-heading"></div>
    <p id="grant-status" role="status"></p>
    <p class="help">旧版通过访问密钥连接的客户端不在此列表中。迁移到浏览器授权后，请移除客户端的旧密钥引用。</p>
  </div>`;
}

function grantRows(items) {
  const date = (seconds) => new Date(seconds * 1000).toLocaleString('zh-CN', {
    year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false,
  });
  if (!items.length) return '<p class="grant-empty">还没有授权的客户端</p>';
  const allSp = [
    ['work', '工作'],
    ['personal', '个人'],
    ['casual', '闲聊'],
    ['vault', '私密'],
  ];
  return items.map((g) => {
    const permissions = g.scope.split(' ');
    const allowed = new Set(g.allowed_spaces || ['work', 'personal', 'casual']);
    const spaceChecks = allSp
      .map(
        ([k, label]) =>
          `<label class="check grant-sp-check"><input type="checkbox" data-grant-sp="${k}" ${allowed.has(k) ? 'checked' : ''}>${label}</label>`,
      )
      .join('');
    return `<section class="grant-row" data-grant="${esc(g.id)}">
      <div class="set-title"><strong>${esc(g.name)}${g.write_only ? ' <small class="badge">仅写不读</small>' : ''}</strong><button type="button" class="test revoke" data-revoke="ask">撤销</button></div>
      <p class="grant-details help"><span>${g.write_only ? '快捷写入专用' : permissions.includes('hooks') ? 'MCP 读写 · Hook 召回' : 'MCP 读写'}</span><span>${esc(g.resource)}</span></p>
      <div class="grant-spaces">${spaceChecks}<button type="button" class="test" data-grant-save-spaces="${esc(g.id)}">保存空间</button></div>
      <p class="grant-details grant-used"><span>${g.last_used ? '最近访问 ' + date(g.last_used) : '尚未访问'}</span><span>${permissions.includes('offline_access') ? '自动续期' : g.write_only ? '长期有效（可随时撤销）' : '到期后需重新授权'}</span></p>
      <p class="grant-details help"><span>授权于 ${date(g.created)}</span><span>有效至 ${date(g.expires)}</span></p>
      <div class="grant-confirm" hidden>
        <span>撤销后，此客户端需重新授权才能访问。</span>
        <div><button type="button" class="btn" data-revoke="cancel">取消</button>
        <button type="button" class="btn danger" data-revoke="confirm">确认撤销</button></div>
      </div>
    </section>`;
  }).join('');
}

function automation({ bindings, jobs, failed }, health, events, config, projects) {
  const toggle = (i, k, label, on) =>
    `<label class="check"><input type="checkbox" name="w${i}-${k}" ${on ? 'checked' : ''}>${label}</label>`;
  const eventLabels = {
    auto_add: '自动新增', auto_reinforce: '证据印证', auto_promote: '自动升为已确认',
    auto_supersede: '自动替换旧结论', conflict: '与锁定项冲突', auto_dedupe: '重复合并',
  };
  const eventList = (events || []).slice(0, 12).map((ev) => `<div class="recent">
    <div><b>${esc(eventLabels[ev.action] || ev.action)}${ev.topic ? ' · ' + esc(ev.topic) : ''}</b>
    <small>${esc(ev.project)}${ev.statement ? ' · ' + esc(ev.statement.slice(0, 60)) : ''}${ev.reason ? '（' + esc(ev.reason) + '）' : ''}</small></div>
    ${ev.reverted ? '<small>已撤销</small>' : `<button type="button" class="test" data-revert="${ev.id}">撤销</button>`}
  </div>`).join('');
  const projectOpts = (projects || [])
    .map((p) => `<option value="${esc(p.name)}">${esc(p.name)}（${p.count} 条）</option>`)
    .join('');
  return `<div class="fields"><p class="help">支持本地 Hook、跨设备增量同步（<code>verblore -sync</code>）以及导入/网页摘录自动入队整理。开启「自动整理与乐观合并」后，新记忆可自动生效并支持下方一键撤销。</p>
 <label class="check"><input type="checkbox" name="autoRouteProject" ${config?.autoRouteProject ? 'checked' : ''}>本项目未命中时，自动识别其他项目的匹配记忆（用于打通网页版与 Agent 分类不一致；仅在单一项目高置信命中时生效并标注 <code>[项目名]</code>）</label>
 ${health ? `<section class="model-set"><h3>记忆健康度与长期维护</h3>
  <p class="help">热记忆 ${health.memories_hot} · 冷层 ${health.memories_cold} · 已归档 ${health.memories_archived}${health.memories_auto_archived ? `（含自动归档 ${health.memories_auto_archived}）` : ''}；已确认 ${health.insights_confirmed}（锁定 ${health.insights_locked}）· 自动整理 ${health.insights_inferred} · 待核对 ${health.insights_candidate} · 过时 ${health.insights_stale}</p>
  <p class="help">语义索引：${health.insights_embedded} / ${health.insights_active} 条活跃结论已向量化 · Int8 内存缓存 ${health.vector_cache_items} 条（${health.vector_cache_kb} KB）</p>
  <p class="help">本次运行：Hook 命中 ${health.hook_hits}/${health.hook_calls}（语义 ${health.hook_semantic_hits}）· 自动召回 ${health.auto_recall_hits}/${health.auto_recall_calls}（语义 ${health.auto_semantic_hits}）· 自动整理 ${health.consolidate_runs} 次</p>
  ${health.worker && (health.worker.enabled || health.worker.completed > 0) ? `<p class="help">本机 CLI Worker：${esc(formatWorkerStatus(health.worker))}</p>` : ''}
  ${health.backup_enabled ? `<p class="help">自动${health.backup_encrypted ? '加密' : '明文'}备份：每 ${health.backup_interval_hours} 小时快照，已保留 ${health.backup_count}/${health.backup_keep} 份${health.backup_last_at ? `（最近 ${esc(new Date(health.backup_last_at).toLocaleString('zh-CN'))}，${Math.max(1, Math.round((health.backup_last_bytes || 0) / 1024))} KB）` : '（等待首次备份）'}${health.backup_last_error ? ` · 最近异常：${esc(health.backup_last_error)}` : ''}</p>` : ''}
  <div class="pair"><label>历史记忆补跑自动整理<select id="backfill-project"><option value="">全部未整理项目</option>${projectOpts}</select></label>
  <div class="pair-action"><button type="button" class="test" id="run-backfill">入队补跑自动整理</button></div></div>
  <small id="backfill-status" class="help" role="status"></small>
  <div class="pair"><label>历史线索按项目补跑<select id="entity-backfill-project"><option value="">全部项目</option>${projectOpts}</select></label>
  <div class="pair-action"><button type="button" class="test" id="run-entity-rules">规则回填（免费）</button><button type="button" class="test" id="run-entity-model">模型发现新线索</button></div></div>
  <small id="entity-backfill-status" class="help" role="status"></small>
  <button type="button" class="test" id="run-compact">立即运行冷热归档与简报刷新</button>
  <small id="compact-status" class="help" role="status"></small></section>` : ''}
 ${eventList ? `<section class="model-set"><h3>近期自动变更（支持一键回滚）</h3><div id="event-list">${eventList}</div></section>` : ''}
 ${
   bindings
     .map(
       (w, i) => `<section class="model-set"><h3>${esc(w.project)}</h3><p class="help">${esc(w.root)}</p>
 <label>别名<input name="w${i}-aliases" maxlength="400" value="${esc(w.aliases)}" placeholder="用逗号分隔"></label>
 ${toggle(i, 'recall', '按项目自动召回', w.recall)}
 ${toggle(i, 'capture', '对话结束后采集', w.capture)}
 ${toggle(i, 'extract', '异步整理结构化记忆', w.extract)}
 <small class="help">${esc(w.result || '尚未收到采集事件')} ${w.event_at ? new Date(w.event_at).toLocaleString('zh-CN') : ''}</small></section>`,
     )
     .join('') || '<p>没有绑定的工作区。请先运行项目安装命令。</p>'
 }
 <p class="help">待处理 ${jobs - failed} · 失败 ${failed}。锁定和核对请打开左侧「结构化记忆」。</p></div>`;
}
export async function settings() {
  const [auto, data, health, events, projects] = await Promise.all([
    api('automation'),
    api('settings'),
    api('health/memory').catch(() => null),
    api('insights/events?limit=12').catch(() => []),
    api('projects').catch(() => []),
  ]);
  let config = data.settings;
  modal.className = 'preferences';
  modal.innerHTML = `<form autocomplete="off">
 <header><h2 id="modalTitle">记忆库设置</h2><button type="button" class="icon close" aria-label="关闭窗口">${ico('X')}</button></header>
 <div class="tabs"><button type="button" data-tab="models">模型与用量</button><button type="button" data-tab="sources">采集与接入</button><button type="button" data-tab="auto">自动记忆</button><button type="button" data-tab="grants">MCP 授权</button></div>
 <div class="settings-main">
 <div data-pane="models" class="fields">
 <p id="models-facets" class="help">${st.facets.all} 条未归档记忆 · ${st.facets.ready} / ${st.facets.parts} 个片段已向量化</p>
 ${actions.map((key) => provider(key, config[key], key === 'summary' ? data.worker_status : null)).join('')}
 <label class="check"><input type="checkbox" name="autoConsolidate" ${config.autoConsolidate ? 'checked' : ''}>启用自动整理与乐观合并（允许后台使用本地、外部或本机 CLI Worker 自动写入生效记忆、印证升级与替换未锁定旧结论，所有变更可一键撤销）</label>
 ${reranker(config.reranker, data.rerank_status)}
 ${transcribeSection(config.transcribe)}
 <div class="pair"><label>每月外部预算（元）<input type="number" name="monthly" min="0" max="100000" step="0.01" value="${config.monthly}"></label>
 <label>本月估算费用（元）<output id="monthly-spent">${Number(data.spent).toFixed(4)}</output></label></div>
 <p class="help">按设置的单价预留费用，超出预算不再发起请求。外部连接测试也会产生用量。密钥单独存放在本机 settings.json，备份不包含密钥。</p>
 </div>
 <div data-pane="sources" hidden>${connectors(data)}</div>
 <div data-pane="auto" hidden>${automation(auto, health, events, config, projects)}</div>
 <div data-pane="grants" hidden>${grantPanel()}</div>
 </div>
 <p role="alert" id="failure"></p>
 <p role="status" id="saved-status"></p>
 <footer><button type="button" id="logout">退出登录</button><button type="button" class="btn close">关闭</button><button type="submit" class="btn primary">保存设置</button></footer>
 </form>`;
  const form = modal.querySelector('form');
  const field = (name) => form.elements.namedItem(name);
  const list = (selector) => form.querySelectorAll(selector);
  const rows = $('#grant-list'), status = $('#grant-status'), refresh = $('#grants-refresh');

  function makeFallbackProfile(feature, src) {
    const mode =
      src.mode === 'local' || src.mode === 'external'
        ? src.mode
        : feature === 'reranker' && src.enabled
          ? 'local'
          : 'external';
    return {
      id: `p_${feature}_init`,
      name:
        mode === 'local'
          ? `本地 · ${src.model || (feature === 'embedding' ? 'qwen3-embedding:0.6b-q8_0' : feature === 'summary' ? 'qwen3:4b' : 'Qwen3-Reranker-0.6B')}`
          : src.externalModel || src.externalBase || '默认配置',
      mode,
      base: src.base || 'http://127.0.0.1:11434',
      model: src.model || (feature === 'embedding' ? 'qwen3-embedding:0.6b-q8_0' : 'qwen3:4b'),
      externalBase: src.externalBase || '',
      externalModel: src.externalModel || '',
      key: '',
      hasKey: !!src.hasKey,
      clearKey: false,
      inputRate: Number(src.inputRate) || 0,
      outputRate: Number(src.outputRate) || 0,
      port: Number(src.port) || 17838,
      timeout_ms: Number(src.timeout_ms) || (mode === 'external' ? 4000 : 2000),
    };
  }

  function initProfileState(feature, savedList, activeID, src) {
    const cloned = (savedList || []).map((p) => ({
      ...p,
      key: '',
      clearKey: false,
      hasKey: !!p.hasKey,
    }));
    if (!cloned.length) {
      cloned.push(makeFallbackProfile(feature, src));
    }
    const active = cloned.some((p) => p.id === activeID) ? activeID : cloned[0].id;
    return { list: cloned, active };
  }

  const profileState = {
    embedding: initProfileState('embedding', config.profiles?.embedding, config.profiles?.activeEmbedding, config.embedding),
    summary: initProfileState('summary', config.profiles?.summary, config.profiles?.activeSummary, config.summary),
    reranker: initProfileState('reranker', config.profiles?.reranker, config.profiles?.activeReranker, config.reranker),
  };

  function getActiveProfile(feature) {
    const stFeat = profileState[feature];
    return stFeat.list.find((p) => p.id === stFeat.active) || stFeat.list[0];
  }

  function labelForProfile(p) {
    const tag = p.mode === 'local' ? '本地' : '外部';
    const title = (p.name || '').trim() || (p.mode === 'local' ? p.model || '本地配置' : p.externalModel || p.externalBase || '未命名配置');
    return `[${tag}] ${title}`;
  }

  function renderProfileSelect(feature) {
    const stFeat = profileState[feature];
    const sel = form.querySelector(`[data-profile-select="${feature}"]`);
    const delBtn = form.querySelector(`[data-profile-del="${feature}"]`);
    if (!sel) return;
    sel.innerHTML = stFeat.list
      .map((p) => `<option value="${esc(p.id)}" ${p.id === stFeat.active ? 'selected' : ''}>${esc(labelForProfile(p))}</option>`)
      .join('');
    if (delBtn) delBtn.disabled = stFeat.list.length <= 1;
  }

  function captureFormToProfile(feature) {
    const p = getActiveProfile(feature);
    if (!p) return;
    const mode = field(feature + '-mode')?.value;
    if (mode === 'local' || mode === 'external') {
      p.mode = mode;
    }
    const nameVal = (field(feature + '-profileName')?.value || '').trim();
    if (nameVal) p.name = nameVal;
    if (feature === 'reranker') {
      p.externalBase = (field('reranker-externalBase')?.value || '').trim();
      p.externalModel = (field('reranker-externalModel')?.value || '').trim();
      p.inputRate = Number(field('reranker-inputRate')?.value || 0);
      p.port = Number(field('reranker-port')?.value || 17838);
      p.timeout_ms = Number(mode === 'local' ? field('reranker-timeout')?.value || 2000 : field('reranker-ext-timeout')?.value || 4000);
    } else {
      p.base = (field(feature + '-base')?.value || '').trim();
      p.model = (field(feature + '-model')?.value || '').trim();
      p.externalBase = (field(feature + '-externalBase')?.value || '').trim();
      p.externalModel = (field(feature + '-externalModel')?.value || '').trim();
      p.inputRate = Number(field(feature + '-inputRate')?.value || 0);
      if (feature === 'summary') {
        p.outputRate = Number(field('summary-outputRate')?.value || 0);
      }
    }
    p.key = (field(feature + '-key')?.value || '').trim();
    const clearEl = field(feature + '-clearKey');
    p.clearKey = !!(clearEl && clearEl.checked);
    renderProfileSelect(feature);
  }

  function applyProfileToForm(feature, p, keepOffMode = false) {
    if (!p) return;
    const curMode = field(feature + '-mode')?.value;
    if (!(keepOffMode && (curMode === 'off' || curMode === 'worker'))) {
      field(feature + '-mode').value = p.mode === 'local' ? 'local' : 'external';
    }
    field(feature + '-profileName').value = p.name || '';
    if (feature === 'reranker') {
      field('reranker-externalBase').value = p.externalBase || '';
      field('reranker-externalModel').value = p.externalModel || '';
      field('reranker-inputRate').value = p.inputRate || '';
      field('reranker-port').value = p.port || 17838;
      field('reranker-timeout').value = p.timeout_ms || 2000;
      field('reranker-ext-timeout').value = p.timeout_ms || 4000;
    } else {
      field(feature + '-base').value = p.base || 'http://127.0.0.1:11434';
      field(feature + '-model').value = p.model || (feature === 'embedding' ? 'qwen3-embedding:0.6b-q8_0' : 'qwen3:4b');
      field(feature + '-externalBase').value = p.externalBase || '';
      field(feature + '-externalModel').value = p.externalModel || '';
      field(feature + '-inputRate').value = p.inputRate || '';
      if (feature === 'summary') {
        field('summary-outputRate').value = p.outputRate || '';
      }
    }
    const keyInput = field(feature + '-key');
    keyInput.value = p.key || '';
    const hasSavedKey = !!(p.hasKey && !p.clearKey);
    keyInput.placeholder = hasSavedKey || p.key ? '已保存，留空不变。更换地址请重新输入' : '密钥保存在本机配置文件';
    const clearWrap = form.querySelector(`[data-clear-key-wrap="${feature}"]`);
    const clearInput = field(feature + '-clearKey');
    if (clearWrap && clearInput) {
      clearWrap.hidden = !p.hasKey;
      clearInput.checked = !!p.clearKey;
    }
    renderProfileSelect(feature);
    modes();
  }
  async function refreshGrants() {
    if (refresh.disabled) return;
    refresh.disabled = true;
    try {
      const items = await api('auth/grants');
      rows.innerHTML = grantRows(items);
      form.querySelector('#grants-heading').textContent = '已授权客户端 · ' + items.length;
    } catch (err) {
      rows.textContent = err.message;
    } finally {
      refresh.disabled = false;
    }
  }
  const tab = (name) => {
    list('[data-tab]').forEach((t) => t.setAttribute('aria-pressed', String(name === t.dataset.tab)));
    list('[data-pane]').forEach((t) => (t.hidden = name !== t.dataset.pane));
    $('.settings-main').scrollTop = 0;
    const grants = name === 'grants';
    form.querySelector('footer button[type=submit]').hidden = grants;
    if (grants) refreshGrants();
  };
  const readProvider = (key) => {
    const v = (attr) => field(key + '-' + attr)?.value || '';
    return {
      mode: v('mode'),
      base: v('base'),
      model: v('model'),
      externalBase: v('externalBase'),
      externalModel: v('externalModel'),
      inputRate: Number(v('inputRate')) || 0,
      outputRate: key === 'summary' ? Number(v('outputRate')) || 0 : 0,
      key: v('key'),
      clearKey: !!field(key + '-clearKey')?.checked,
    };
  };
  const readReranker = () => {
    const rMode = field('reranker-mode')?.value || 'off';
    if (rMode === 'local') {
      return {
        ...config.reranker,
        mode: 'local',
        enabled: true,
        port: Number(field('reranker-port')?.value) || 0,
        timeout_ms: Number(field('reranker-timeout')?.value) || 0,
      };
    }
    if (rMode === 'external') {
      return {
        ...config.reranker,
        mode: 'external',
        enabled: true,
        timeout_ms: Number(field('reranker-ext-timeout')?.value || 4000),
        externalBase: field('reranker-externalBase')?.value || '',
        externalModel: field('reranker-externalModel')?.value || '',
        key: field('reranker-key')?.value || '',
        clearKey: !!field('reranker-clearKey')?.checked,
        inputRate: Number(field('reranker-inputRate')?.value || 0),
      };
    }
    return { ...config.reranker, mode: 'off', enabled: false };
  };
  const rerankerChanged = () => {
    const cur = readReranker();
    const savedMode = config.reranker.mode || (config.reranker.enabled ? 'local' : 'off');
    if (cur.mode !== savedMode) return true;
    if (cur.mode === 'local') {
      return cur.port !== config.reranker.port || cur.timeout_ms !== config.reranker.timeout_ms;
    }
    if (cur.mode === 'external') {
      return (
        cur.externalBase.trim().replace(/\/+$/, '') !== (config.reranker.externalBase || '') ||
        cur.externalModel.trim() !== (config.reranker.externalModel || '') ||
        cur.timeout_ms !== config.reranker.timeout_ms ||
        cur.inputRate !== (Number(config.reranker.inputRate) || 0) ||
        Boolean(cur.key.trim()) ||
        Boolean(cur.clearKey)
      );
    }
    return false;
  };
  const resetProbe = (feat) => {
    const btn = form.querySelector(`[data-probe="${feat}"]`);
    if (btn && !busy) btn.textContent = '测试连接';
  };
  const modes = () => {
    list('.model-set[data-feature]').forEach((el) => {
      const feat = el.dataset.feature;
      const mode = field(feat + '-mode').value;
      const hideProfile = mode === 'off' || mode === 'worker' || mode === 'cli';
      el.querySelectorAll('[data-mode]').forEach((t) => (t.hidden = t.dataset.mode !== mode));
      el.querySelector('[data-probe]').hidden = hideProfile;
      const nameWrap = el.querySelector(`[data-profile-name-wrap="${feat}"]`);
      if (nameWrap) nameWrap.hidden = hideProfile;
      const pBar = el.querySelector('.profile-bar');
      if (pBar) pBar.hidden = hideProfile;
    });
    const tMode = field('transcribe-mode')?.value || 'off';
    const tExt = form.querySelector('[data-transcribe-ext]');
    if (tExt) tExt.hidden = tMode !== 'external';
    const rMode = field('reranker-mode').value;
    field('reranker-port').disabled = field('reranker-timeout').disabled = rMode !== 'local';
    $('#rank-vector-off').hidden = field('embedding-mode').value !== 'off' || rMode === 'off';
    $('#rank-port').textContent = field('reranker-port').value;
  };
  let busy = false;
  form.oninput = (e) => {
    $('#saved-status').textContent = '';
    const featCard = e.target.closest('.model-set[data-feature]');
    if (featCard) resetProbe(featCard.dataset.feature);
    if (e.target.name === 'reranker-port') {
      $('#rank-port').textContent = field('reranker-port').value;
    }
  };
  form.onchange = (e) => {
    $('#saved-status').textContent = '';
    const sel = e.target.closest('[data-profile-select]');
    if (sel) {
      const feat = sel.dataset.profileSelect;
      captureFormToProfile(feat);
      profileState[feat].active = sel.value;
      applyProfileToForm(feat, getActiveProfile(feat));
      resetProbe(feat);
      return;
    }
    const featCard = e.target.closest('.model-set[data-feature]');
    if (featCard) {
      if (e.target.name === featCard.dataset.feature + '-profileName' || e.target.name === featCard.dataset.feature + '-mode') {
        captureFormToProfile(featCard.dataset.feature);
      }
      resetProbe(featCard.dataset.feature);
    }
    modes();
  };
  modal.oncancel = (e) => {
    if (busy) e.preventDefault();
  };
  form.onclick = async (e) => {
    const b = e.target.closest('button[type=button]');
    if (!b || busy) return;
    if (b.dataset.profileAdd) {
      const feat = b.dataset.profileAdd;
      captureFormToProfile(feat);
      const curMode = field(feat + '-mode').value;
      const nextMode = curMode === 'local' ? 'local' : 'external';
      const fresh = {
        id: 'p_new_' + Date.now().toString(36) + '_' + Math.random().toString(36).slice(2, 6),
        name: '',
        mode: nextMode,
        base: 'http://127.0.0.1:11434',
        model: feat === 'embedding' ? 'qwen3-embedding:0.6b-q8_0' : 'qwen3:4b',
        externalBase: '',
        externalModel: '',
        key: '',
        hasKey: false,
        clearKey: false,
        inputRate: 0,
        outputRate: 0,
        port: 17838,
        timeout_ms: nextMode === 'external' ? 4000 : 2000,
      };
      profileState[feat].list.push(fresh);
      profileState[feat].active = fresh.id;
      applyProfileToForm(feat, fresh);
      resetProbe(feat);
      $('#saved-status').textContent = '';
      field(feat + '-profileName')?.focus();
      return;
    }
    if (b.dataset.profileDel) {
      const feat = b.dataset.profileDel;
      const stFeat = profileState[feat];
      if (stFeat.list.length <= 1) return;
      stFeat.list = stFeat.list.filter((p) => p.id !== stFeat.active);
      stFeat.active = stFeat.list[0].id;
      applyProfileToForm(feat, stFeat.list[0]);
      resetProbe(feat);
      $('#saved-status').textContent = '';
      return;
    }
    if (b.id === 'logout') {
      busy = b.disabled = true;
      try {
        await logout();
      } catch (err) {
        $('#failure').textContent = err.message;
        busy = b.disabled = false;
      }
      return;
    }
    if (b.classList.contains('close')) {
      modal.close();
      return;
    }
    if (b.dataset.tab) {
      tab(b.dataset.tab);
      return;
    }
    if (b === refresh) {
      status.textContent = '';
      await refreshGrants();
      return;
    }
    if (b.id === 'grant-copy') {
      const result = form.querySelector('#grant-copy-result');
      try {
        await copyText(setup(Number($('#grant-client').value)));
        result.textContent = '已复制接入指令，请粘贴到目标客户端。';
      } catch {
        result.textContent = '无法访问剪贴板，请从首页「接入 Agent」手动复制。';
      }
      return;
    }
    if (b.id === 'wo-create') {
      busy = b.disabled = true;
      const out = form.querySelector('#wo-output');
      try {
        const res = await api('auth/grants/write-only', 'POST', {
          name: form.querySelector('#wo-name')?.value?.trim() || '移动端快捷写入',
          allowed_spaces: ['work', 'personal', 'casual', 'vault'],
        });
        out.hidden = false;
        out.innerHTML = `<p class="help"><b>令牌仅显示这一次，请立即复制保存：</b></p>
          <button type="button" class="address" data-copy="${esc(res.token)}">${esc(res.token)} ${ico('Copy', 15)}</button>
          <p class="help">手机浏览器打开 <a href="/mobile" target="_blank" rel="noopener">${esc(location.origin + '/mobile')}</a> 粘贴此令牌即可免登录速记，或用于 iOS 快捷指令 POST <code>${esc(location.origin + '/api/capture/quick')}</code>。</p>`;
        await refreshGrants();
      } catch (err) {
        status.textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
      return;
    }
    if (b.dataset.grantSaveSpaces) {
      const row = b.closest('[data-grant]');
      const spaces = [...row.querySelectorAll('[data-grant-sp]:checked')].map((el) => el.dataset.grantSp);
      busy = b.disabled = true;
      try {
        await api('auth/grants/' + encodeURIComponent(b.dataset.grantSaveSpaces), 'PATCH', { allowed_spaces: spaces });
        status.textContent = '已更新该客户端的可见空间。';
        notify('已更新授权空间');
      } catch (err) {
        status.textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
      return;
    }
    if (b.dataset.revoke) {
      const row = b.closest('[data-grant]');
      const confirmation = row.querySelector('.grant-confirm');
      const ask = row.querySelector('.revoke');
      if (b.dataset.revoke !== 'confirm') {
        ask.hidden = b.dataset.revoke === 'ask';
        confirmation.hidden = !ask.hidden;
        (ask.hidden ? confirmation.querySelector('button') : ask).focus();
        return;
      }
      busy = b.disabled = true;
      try {
        await api('auth/grants/' + encodeURIComponent(row.dataset.grant), 'DELETE');
        status.textContent = '已撤销 ' + row.querySelector('strong').textContent + ' 的访问权限。';
        await refreshGrants();
        refresh.focus();
      } catch (err) {
        status.textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
      return;
    }
    if (b.id === 'run-backfill') {
      busy = b.disabled = true;
      const out = $('#backfill-status');
      const project = $('#backfill-project')?.value || '';
      out.textContent = '正在入队…';
      try {
        const rep = await api('maintenance/extract', 'POST', { project });
        out.textContent = rep.queued
          ? `已入队 ${rep.queued} 条记忆（跳过已有结论或排队中 ${rep.skipped} 条），后台将按月预算逐步自动整理。`
          : `没有需要补跑的记忆（跳过 ${rep.skipped} 条）。`;
      } catch (err) {
        out.textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
      return;
    }
    if (b.id === 'run-entity-rules' || b.id === 'run-entity-model') {
      busy = b.disabled = true;
      const out = $('#entity-backfill-status');
      const project = $('#entity-backfill-project')?.value || '';
      const mode = b.id === 'run-entity-model' ? 'model' : 'rules';
      out.textContent = mode === 'model' ? '正在规则回填并入队模型抽取…' : '正在扫描历史记忆…';
      try {
        const rep = await api('entities/backfill', 'POST', { project, mode });
        if (mode === 'model') {
          out.textContent = rep.queued
            ? `规则扫描 ${rep.scanned} 条、新增 ${rep.linked} 处关联；已入队 ${rep.queued} 条模型线索补抽（跳过已扫描或排队中 ${rep.skipped} 条），后台将按月预算逐步处理。`
            : `规则扫描 ${rep.scanned} 条、新增 ${rep.linked} 处关联；没有待模型补抽的记忆（跳过 ${rep.skipped} 条）。`;
        } else {
          out.textContent = `规则回填完成：扫描 ${rep.scanned} 条记忆，新增 ${rep.linked} 处线索关联（0 Token）。`;
        }
      } catch (err) {
        out.textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
      return;
    }
    if (b.id === 'run-compact') {
      busy = b.disabled = true;
      const out = $('#compact-status');
      out.textContent = '整理中…';
      try {
        const rep = await api('maintenance/compact', 'POST', {});
        out.textContent = `完成：自动归档 ${rep.auto_archived} · 冷归档 ${rep.cold_demoted} · 去重合并 ${rep.deduplicated} · 标记过时 ${rep.stale_marked} · 更新简报 ${rep.briefs_updated}`;
      } catch (err) {
        out.textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
      return;
    }
    if (b.dataset.revert) {
      busy = b.disabled = true;
      try {
        await api('insights/events/' + encodeURIComponent(b.dataset.revert) + '/revert', 'POST', {});
        b.replaceWith(Object.assign(document.createElement('small'), { textContent: '已撤销' }));
        notify('已撤销该自动变更');
      } catch (err) {
        $('#failure').textContent = err.message;
      } finally {
        busy = false;
      }
      return;
    }
    if (b.dataset.copy) {
      await copyText(b.dataset.copy);
      b.setAttribute('title', '已复制');
      const copiedEl = $('#copied');
      if (copiedEl) copiedEl.textContent = '已复制到剪贴板';
      notify('已复制到剪贴板');
      return;
    }
    if (b.dataset.probe) {
      const feat = b.dataset.probe;
      busy = b.disabled = true;
      $('#failure').textContent = '';
      $('#saved-status').textContent = '';
      b.textContent = '连接中…';
      const body = { feature: feat, profileId: profileState[feat]?.active || '' };
      const monthlyRaw = field('monthly')?.value;
      if (monthlyRaw !== '' && monthlyRaw !== undefined && Number.isFinite(Number(monthlyRaw))) {
        body.monthly = Number(monthlyRaw);
      }
      if (feat === 'reranker') {
        body.reranker = readReranker();
      } else {
        body.provider = readProvider(feat);
      }
      try {
        await api('settings/test', 'POST', body);
        b.textContent = '连接正常';
        if (feat === 'reranker') {
          $('#rerank-status').textContent = rerankerChanged()
            ? '测试通过，已核对模型和示例排序（当前配置尚未保存）'
            : '测试通过，已核对模型和示例排序';
        }
        if ((feat === 'reranker' ? body.reranker.mode : body.provider.mode) === 'external') {
          api('settings')
            .then((fresh) => {
              const out = $('#monthly-spent');
              if (out && fresh) out.textContent = Number(fresh.spent).toFixed(4);
            })
            .catch(() => {});
        }
      } catch (err) {
        b.textContent = '重新测试';
        if (feat === 'reranker') $('#rerank-status').textContent = '连接测试失败，检索保留原排序';
        $('#failure').textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
    }
  };
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (busy || !form.querySelector('[data-pane=grants]').hidden) return;
    busy = true;
    const submitBtn = form.querySelector('footer button[type=submit]');
    submitBtn.disabled = true;
    submitBtn.textContent = '保存中…';
    $('#failure').textContent = '';
    $('#saved-status').textContent = '';
    for (const feat of allFeatures) captureFormToProfile(feat);
    const values = Object.fromEntries(new FormData(form));
    const serializeProfiles = (feat) =>
      profileState[feat].list.map((p) => ({
        id: p.id,
        name: p.name || '',
        mode: p.mode || 'external',
        base: p.base || '',
        model: p.model || '',
        externalBase: p.externalBase || '',
        externalModel: p.externalModel || '',
        key: p.key || '',
        clearKey: !!p.clearKey,
        inputRate: Number(p.inputRate) || 0,
        outputRate: Number(p.outputRate) || 0,
        port: Number(p.port) || 0,
        timeout_ms: Number(p.timeout_ms) || 0,
      }));
    const payload = {
      monthly: Number(values.monthly),
      inbox: !!values.inbox,
      autoConsolidate: !!values.autoConsolidate,
      autoRouteProject: !!values.autoRouteProject,
      confirm: !!values.confirm,
      profiles: {
        embedding: serializeProfiles('embedding'),
        activeEmbedding: profileState.embedding.active,
        summary: serializeProfiles('summary'),
        activeSummary: profileState.summary.active,
        reranker: serializeProfiles('reranker'),
        activeReranker: profileState.reranker.active,
      },
      reranker: readReranker(),
      transcribe: {
        mode: values['transcribe-mode'] || 'off',
        externalBase: (values['transcribe-externalBase'] || '').trim(),
        externalModel: (values['transcribe-externalModel'] || '').trim(),
        key: (values['transcribe-key'] || '').trim(),
        clearKey: !!values['transcribe-clearKey'],
        language: (values['transcribe-language'] || '').trim(),
      },
    };
    for (const key of actions) {
      payload[key] = readProvider(key);
      if (key === 'summary' && payload[key].mode === 'cli') {
        payload[key].model = (values['summary-cliBackend'] || 'auto').trim();
      }
    }
    try {
      const saved = await api('settings', 'PUT', payload);
      for (const [i, w] of auto.bindings.entries()) {
        const change = { ...w, aliases: values['w' + i + '-aliases'] || '' };
        for (const key of ['recall', 'capture', 'extract']) change[key] = !!values['w' + i + '-' + key];
        if (JSON.stringify(change) !== JSON.stringify(w)) {
          await api('automation', 'PUT', change);
          auto.bindings[i] = change;
        }
      }
      const fresh = await api('settings').catch(() => null);
      config = fresh?.settings || saved;
      profileState.embedding = initProfileState('embedding', config.profiles?.embedding, config.profiles?.activeEmbedding, config.embedding);
      profileState.summary = initProfileState('summary', config.profiles?.summary, config.profiles?.activeSummary, config.summary);
      profileState.reranker = initProfileState('reranker', config.profiles?.reranker, config.profiles?.activeReranker, config.reranker);
      for (const feat of allFeatures) {
        applyProfileToForm(feat, getActiveProfile(feat), true);
      }
      if (field('confirm')) field('confirm').checked = false;
      if (fresh) {
        const out = $('#monthly-spent');
        if (out) out.textContent = Number(fresh.spent).toFixed(4);
        const rStatus = $('#rerank-status');
        if (rStatus && fresh.rerank_status) rStatus.textContent = formatRerankStatus(fresh.rerank_status);
        const wStatus = $('#worker-status');
        if (wStatus && fresh.worker_status) wStatus.textContent = formatWorkerStatus(fresh.worker_status);
      }
      st.facets = await api('status');
      const facetsEl = $('#models-facets');
      if (facetsEl) {
        facetsEl.textContent = `${st.facets.all} 条未归档记忆 · ${st.facets.ready} / ${st.facets.parts} 个片段已向量化`;
      }
      drawNav();
      $('#saved-status').textContent = '设置已保存';
      notify('设置已保存');
    } catch (err) {
      $('#failure').textContent = err.message;
      tab('models');
    } finally {
      submitBtn.disabled = false;
      submitBtn.textContent = '保存设置';
      busy = false;
    }
  };
  for (const feat of allFeatures) {
    applyProfileToForm(feat, getActiveProfile(feat), true);
  }
  tab('models');
  modes();
  modal.showModal();
}
