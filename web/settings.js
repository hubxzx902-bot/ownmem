import { clients } from './connect.js';
import { $, api, esc, ico, copyText, notify, drawNav, st } from './view.js';

const modal = $('#modal');
const actions = ['embedding', 'summary'];
const providers = { embedding: '向量检索', summary: '内容整理' };
function provider(key, p) {
  const name = (field) => key + '-' + field;
  const isVector = key === 'embedding';
  const input = (field, label, hint, type = 'text') =>
    `<label>${label}<input autocomplete="off" name="${name(field)}" placeholder="${esc(hint)}" type="${type}" ${type === 'number' ? 'min="0" step="any"' : ''} value="${esc(p[field] || '')}"></label>`;
  return `<section class="model-set" data-feature="${key}">
 <div class="set-title"><strong>${ico(isVector ? 'Layers' : 'Sparkles')}${providers[key]}</strong>
 <select name="${name('mode')}" aria-label="${providers[key]}提供方">${Object.entries({
   local: '本地 Ollama',
   external: '外部 API',
   off: '关闭',
 })
   .map(
     ([value, title]) => `<option value="${value}" ${value === p.mode ? 'selected' : ''}>${title}</option>`,
   )
   .join('')}</select></div>
 <p class="help">${isVector ? '为未归档文本和搜索词生成向量。关闭后仍可使用关键词检索。' : '仅在原文的「更多操作 → 提炼要点」中按需调用。不会改写原文。'}</p>
 <div class="pair" data-mode="local">
 ${input('base', 'Ollama 地址', 'http://127.0.0.1:11434')}
 ${input('model', '本地模型名', isVector ? 'qwen3-embedding:0.6b-q8_0' : 'qwen3:4b')}
 </div>
 <div class="fields" data-mode="external">
 <div class="pair">${input('externalBase', 'Base URL', 'https://example.com/v1')}
 ${input('externalModel', '模型 ID', '填写服务商提供的名称')}</div>
 <p class="help">使用 OpenAI 兼容格式，地址后自动追加 ${isVector ? '/embeddings' : '/chat/completions'}。</p>
 ${input('key', 'API Key', p.hasKey ? '已保存，留空不变。更换地址请重新输入' : '密钥保存在本机配置文件', 'password')}
 ${p.hasKey ? `<label class="check"><input name="${name('clearKey')}" type="checkbox">清除已保存的密钥</label>` : ''}
 <div class="pair">${input('inputRate', '输入单价（元 / 百万 Token）', '按实际费率填写', 'number')}
 ${isVector ? '' : input('outputRate', '输出单价（元 / 百万 Token）', '按实际费率填写', 'number')}</div>
 ${isVector ? `<label class="check consent"><input name="confirm" type="checkbox">我同意将已有和未来的未归档文本片段、标题和搜索词发送至上述向量服务，启用后会重建索引。</label>` : '<p class="help">每次提炼会把选中的对话原文发送给上述服务。</p>'}
 </div>
 <button type="button" class="test" data-probe="${key}">测试已保存的连接</button></section>`;
}
function reranker(config, status) {
  const label = {
    off: '已关闭', idle: '已开启，尚未测试', running: '正在打分', ready: '上次连接测试通过',
    applied: '上次重排成功', busy: '服务繁忙', offline: '未连接', invalid: '评分无效', timeout: '上次请求超时',
  }[status.state];
  return `<section class="model-set" data-feature="reranker">
 <div class="set-title"><strong>${ico('Layers')}本地重排</strong>
 <select name="reranker-mode" aria-label="本地重排">
 <option value="off">关闭</option><option value="local" ${config.enabled ? 'selected' : ''}>本机 Qwen3</option>
 </select></div>
 <p class="help">仅为主动混合检索的模糊问句重排。最多将 15 段短对话或命中片段与问题交给本机服务。自动召回和 Hook 不调用。</p>
 <div class="fields" data-mode="local">
 <details class="help rank-setup"><summary>在 Mac 上启动 Qwen3-Reranker-0.6B</summary>
 <p>在项目目录首次准备模型</p><code>sh scripts/reranker/prepare.sh</code>
 <p>需要重排时启动，按 Ctrl+C 停止</p>
 <code>.local/reranker/venv/bin/python scripts/reranker/serve.py --port <span id="rank-port"></span></code></details>
 <p id="rank-vector-off" class="help">向量检索已关闭。可单独测试连接，搜索时不会重排。</p>
 <div class="pair">
 <label>127.0.0.1 端口<input name="reranker-port" type="number" min="1024" max="65535" required value="${config.port}"></label>
 <label>超时（毫秒）<input name="reranker-timeout" type="number" min="100" max="5000" required value="${config.timeout_ms}"></label>
 </div>
 <small id="rerank-status" class="help" role="status">已保存的配置 · ${label}${status.ms ? ' · ' + status.ms + ' 毫秒' : ''}${status.state === 'applied' ? ' · ' + status.candidates + ' 条' : ''}</small>
 <p class="help">服务繁忙、超时或不可用时沿用原排序。</p>
 </div>
 <button type="button" class="test" data-probe="reranker">测试已保存的连接</button></section>`;
}
function connectors(data) {
  const addr = location.origin + '/mcp';
  const snippets = clients.slice(0, 3);
  return `<div class="fields">
 <label class="check"><input type="checkbox" name="inbox" ${data.settings.inbox ? 'checked' : ''}>自动导入收件箱</label>
 <p class="help">将导出包、会话、方案或附件放入下方目录。按「来源 / 项目」分文件夹，文件写完后自动入库。仅扫描该目录，保留原文件。</p>
 <button class="address" type="button" data-copy="${esc(data.inbox)}">${esc(data.inbox)} ${ico('Copy', 15)}</button>
 ${data.imports.length ? '<h3>最近的自动导入</h3>' + data.imports.map((x) => `<div class="recent"><b>${esc(x.file)}</b><small>${esc(x.result)}</small></div>`).join('') : ''}
 <h3>连接 AI 客户端</h3><p class="help">支持 Codex、Gemini CLI、Antigravity 等可连接本机 MCP 的客户端。</p>
 <button class="address" type="button" data-copy="${esc(addr)}">${esc(addr)} ${ico('Copy', 15)}</button>
 <div class="ports">${snippets.map(([title, config]) => `<button type="button" class="test" data-copy="${esc(config)}">复制 ${title} 配置</button>`).join('')}</div>
 <output id="copied" role="status"></output>
 <h3>浏览器和移动端</h3><p class="help">电脑可从扩展菜单保存选中文字。手机和平板可用离线采集页打包文字、图片和音频，传回本机导入。</p>
 <div class="ports"><a href="/capture.html" download="SuperSleep-采集.html">下载离线采集页</a><a href="/extension.zip" download>获取浏览器扩展</a></div>
 </div>`;
}
function automation({ bindings, jobs, failed }) {
  const toggle = (i, k, label, on) =>
    `<label class="check"><input type="checkbox" name="w${i}-${k}" ${on ? 'checked' : ''}>${label}</label>`;
  return `<div class="fields"><p class="help">仅绑定工作区会处理 Hook，不扫描其他项目。客户端还需要信任并加载 Hook。自动提炼只用本地模型。</p>
 ${
   bindings
     .map(
       (w, i) => `<section class="model-set"><h3>${esc(w.project)}</h3><p class="help">${esc(w.root)}</p>
 <label>别名<input name="w${i}-aliases" maxlength="400" value="${esc(w.aliases)}" placeholder="用逗号分隔"></label>
 ${toggle(i, 'recall', '按项目自动召回', w.recall)}
 ${toggle(i, 'capture', '对话结束后采集', w.capture)}
 ${toggle(i, 'extract', '异步生成候选记忆', w.extract)}
 <small class="help">${esc(w.result || '尚未收到采集事件')} ${w.event_at ? new Date(w.event_at).toLocaleString('zh-CN') : ''}</small></section>`,
     )
     .join('') || '<p>没有绑定的工作区。请先运行项目安装命令。</p>'
 }
 <p class="help">待处理 ${jobs - failed} · 失败 ${failed}。锁定和核对请打开左侧「结构化记忆」。</p></div>`;
}
export async function settings() {
  const auto = await api('automation');
  const data = await api('settings');
  const config = data.settings;
  modal.className = 'preferences';
  modal.innerHTML = `<form autocomplete="off">
 <header><h2 id="modalTitle">记忆库设置</h2><button type="button" class="icon close" aria-label="关闭窗口">${ico('X')}</button></header>
 <div class="tabs"><button type="button" data-tab="models">模型与用量</button><button type="button" data-tab="sources">采集与接入</button><button type="button" data-tab="auto">自动记忆</button></div>
 <div class="settings-main">
 <div data-pane="models" class="fields">
 <p class="help">${st.facets.all} 条未归档记忆 · ${st.facets.ready} / ${st.facets.parts} 个片段已向量化</p>
 ${actions.map((key) => provider(key, config[key])).join('')}
 ${reranker(config.reranker, data.rerank_status)}
 <div class="pair"><label>每月外部预算（元）<input type="number" name="monthly" min="0" max="100000" step="0.01" value="${config.monthly}"></label>
 <label>本月估算费用（元）<output>${Number(data.spent).toFixed(4)}</output></label></div>
 <p class="help">按设置的单价预留费用，超出预算不再发起请求。外部连接测试也会产生用量。密钥单独存放在本机 settings.json，备份不包含密钥。</p>
 </div>
 <div data-pane="sources" hidden>${connectors(data)}</div>
 <div data-pane="auto" hidden>${automation(auto)}</div>
 </div>
 <p role="alert" id="failure"></p>
 <footer><button type="button" class="btn close">取消</button><button type="submit" class="btn primary">保存设置</button></footer>
 </form>`;
  const form = modal.querySelector('form');
  const field = (name) => form.elements.namedItem(name);
  const list = (selector) => form.querySelectorAll(selector);
  const tab = (name) => {
    list('[data-tab]').forEach((t) => t.setAttribute('aria-pressed', String(name === t.dataset.tab)));
    list('[data-pane]').forEach((t) => (t.hidden = name !== t.dataset.pane));
    $('.settings-main').scrollTop = 0;
  };
  const modes = () => {
    list('.model-set[data-feature]').forEach((el) => {
      const mode = field(el.dataset.feature + '-mode').value;
      el.querySelectorAll('[data-mode]').forEach((t) => (t.hidden = t.dataset.mode !== mode));
      el.querySelector('[data-probe]').hidden = mode === 'off';
    });
    const disabled = field('reranker-mode').value === 'off';
    field('reranker-port').disabled = field('reranker-timeout').disabled = disabled;
    $('#rank-vector-off').hidden = field('embedding-mode').value !== 'off';
    $('#rank-port').textContent = field('reranker-port').value;
    const probe = form.querySelector('[data-probe=reranker]');
    probe.disabled = !config.reranker.enabled || Number(field('reranker-port').value) !== config.reranker.port ||
      Number(field('reranker-timeout').value) !== config.reranker.timeout_ms;
    probe.textContent = probe.disabled ? '保存设置后可测试连接' : '测试已保存的连接';
  };
  let busy = false;
  form.onchange = modes;
  modal.oncancel = (e) => {
    if (busy) e.preventDefault();
  };
  form.onclick = async (e) => {
    const b = e.target.closest('button[type=button]');
    if (!b || busy) return;
    if (b.classList.contains('close')) {
      modal.close();
      return;
    }
    if (b.dataset.tab) {
      tab(b.dataset.tab);
      return;
    }
    if (b.dataset.copy) {
      await copyText(b.dataset.copy);
      b.setAttribute('title', '已复制');
      $('#copied').textContent = '已复制到剪贴板';
      return;
    }
    if (b.dataset.probe) {
      busy = b.disabled = true;
      $('#failure').textContent = '';
      b.textContent = '连接中…';
      try {
        await api('settings/test', 'POST', { feature: b.dataset.probe });
        b.textContent = '连接正常';
        if (b.dataset.probe === 'reranker') $('#rerank-status').textContent = '测试通过，已核对模型和示例排序';
      } catch (err) {
        b.textContent = '重新测试';
        if (b.dataset.probe === 'reranker') $('#rerank-status').textContent = '连接测试失败，检索保留原排序';
        $('#failure').textContent = err.message;
      } finally {
        busy = b.disabled = false;
      }
    }
  };
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (busy) return;
    busy = true;
    const values = Object.fromEntries(new FormData(form));
    const payload = { monthly: Number(values.monthly), inbox: !!values.inbox, confirm: !!values.confirm };
    payload.reranker = values['reranker-mode'] === 'local'
      ? { enabled: true, port: Number(values['reranker-port']), timeout_ms: Number(values['reranker-timeout']) }
      : { ...config.reranker, enabled: false };
    for (const key of actions) {
      const v = (attr) => values[key + '-' + attr] || '';
      payload[key] = {
        mode: v('mode'),
        base: v('base'),
        model: v('model'),
        externalBase: v('externalBase'),
        externalModel: v('externalModel'),
        inputRate: Number(v('inputRate')),
        outputRate: Number(v('outputRate')),
        key: v('key'),
        clearKey: !!v('clearKey'),
      };
    }
    try {
      await api('settings', 'PUT', payload);
      for (const [i, w] of auto.bindings.entries()) {
        const change = { ...w, aliases: values['w' + i + '-aliases'] || '' };
        for (const key of ['recall', 'capture', 'extract']) change[key] = !!values['w' + i + '-' + key];
        if (JSON.stringify(change) !== JSON.stringify(w)) await api('automation', 'PUT', change);
      }
      modal.close();
      st.facets = await api('status');
      drawNav();
      notify('设置已保存');
    } catch (err) {
      $('#failure').textContent = err.message;
      tab('models');
    } finally {
      busy = false;
    }
  };
  tab('models');
  modes();
  modal.showModal();
}
