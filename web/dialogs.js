import { channels, selectedSources } from './library.js';
import { bindPaste, parsePaste } from './connect.js';
import { renderProse } from './markdown.js';
import { settings } from './settings.js';
import { $, st, esc, api, notify, copyText, ico, sourceIcon } from './view.js';

const dialog = $('#modal');
const options = (values, current) =>
  values
    .map((x) => `<option value="${esc(x)}" ${current === x ? 'selected' : ''}>${esc(x)}</option>`)
    .join('');
const sources = [
  '手动保存',
  'ChatGPT',
  'Codex',
  'Gemini',
  'DeepSeek',
  'Antigravity',
  'NotebookLM',
  'Claude',
  '网页',
  '移动端',
  '文档',
  '图片',
  '音频',
  'Markdown',
  '其他',
];
const choice = (name, icon, label, extra = '') =>
  `<button type="button" class="choice" value="${name}">${ico(icon)}${label}${extra}</button>`;
const footer = (label) =>
  `<footer><button type="button" value="cancel" class="btn">取消</button><button type="submit" class="btn primary">${label}</button></footer>`;
function frame(title, body, small = false) {
  dialog.className = small ? 'compact' : '';
  dialog.innerHTML = `<form><header><h2 id="modalTitle">${title}</h2><button type="button" value="cancel" class="icon" aria-label="关闭窗口">${ico('X')}</button></header>${body}
 <p id="failure" role="alert"></p></form>`;
  if (!dialog.open) dialog.showModal();
}
function projectInput(project) {
  return `<label>项目<input name="project" value="${esc(project)}" placeholder="未分类" list="known" maxlength="60"></label>
 <datalist id="known">${options(Object.keys(st.facets.projects))}</datalist>`;
}
function dateParts(at) {
  if (!at) return ['', ''];
  if (at.length === 10) return [at, ''];
  const d = new Date(at);
  if (!Number.isFinite(d.valueOf())) return ['', ''];
  const local = new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString();
  return [local.slice(0, 10), local.slice(11, 19)];
}
function saveForm(edit, target = st.doc) {
  const m = edit
    ? target
    : {
        title: '',
        tags: [],
        project: st.filter.project,
        source: selectedSources().length === 1 ? st.filter.source : '',
      };
  const [date, clock] = dateParts(m.at);
  return `<label>标题<input name="title" placeholder="${edit ? '记忆标题' : '留空时取原文第一行'}" value="${esc(m.title)}" maxlength="240" ${edit ? 'required' : ''} autofocus></label>
 ${edit ? '' : '<label>原文<textarea name="text" placeholder="粘贴对话片段、实施计划或研究记录…" rows="5" required></textarea></label>'}
 <div class="pair"><label>原始来源<select name="source">${edit ? '' : '<option value="">自动识别链接</option>'}${options(sources, m.source)}</select></label>
 ${edit ? projectInput(m.project) : `<label>场景<select name="kind">${options(['研究', '开发', '日常'])}</select></label>`}</div>
 <div class="${edit ? '' : 'pair'}">${edit ? '' : projectInput(m.project)}<label>标签<input name="tags" value="${esc(m.tags.join('，'))}" placeholder="用逗号分隔"></label></div>
 <div class="pair"><label>原始日期（可选）<input type="date" name="date" value="${esc(date)}"></label>
 <label>当地时间（可选）<input type="time" name="clock" step="1" value="${esc(clock)}"></label></div>
 <p class="help">不知道时间可以留空。首次入库时间由系统单独记录。</p>
 ${edit ? '' : '<label>原始链接（可选）<input type="url" name="url" placeholder="https://"></label>'}
 ${footer(edit ? '保存修改' : '保存记忆')}`;
}
function error(e) {
  $('#failure').textContent = e.message;
}
export async function showDialog(type, actions) {
  const f = st.facets,
    m = actions.memory || st.doc,
    q = st.filter;
  let batches = [];
  switch (type) {
    case 'import':
      frame(
        '导入对话与资料',
        `<div class="prompt-row">
        <button type="button" class="test" id="import-prompt" disabled>${ico('Copy', 15)}<span aria-live="polite">复制 AI 导出提示词</span></button>
        <button type="button" class="test" id="paste-toggle" aria-expanded="false" aria-controls="paste-panel">${ico('TextQuote', 15)}粘贴 JSON</button>
        </div>
        <div id="paste-panel" hidden>
        <label>AI 返回的 JSON<textarea rows="4" id="paste-input" spellcheck="false" placeholder="在这里粘贴完整的 Verblore JSON，支持带代码围栏的回复"></textarea></label>
        <label>目标项目<select id="paste-project"><option value="">保留 JSON 中的项目</option>${options(Object.keys(f.projects))}</select></label>
        <div class="help" id="paste-review" role="status"></div>
        </div>
        <div class="import-fields"><div class="pair"><label><span id="source-caption">数据来源</span><select name="source"><option value="">自动识别</option>${options(sources.slice(1))}</select></label>
        <label>目标项目<select name="project"><option value="">自动识别或未分类</option>${options(Object.keys(f.projects), q.project)}<option value="" data-new>＋ 新建项目</option></select></label></div>
        <label hidden>新项目名称<input id="new-project" maxlength="60" placeholder="输入项目名称"></label>
        <label class="drop">${ico('CloudUpload', 30)}<b id="filename">选择文件或拖到这里</b><small>对话导出包、文档、图片或音频 · 支持多选</small>
        <input type="file" id="file" multiple accept=".zip,.json,.jsonl,.zst,.ndjson,.md,.markdown,.txt,.html,.htm,.pdf,.docx,.csv,.png,.jpg,.jpeg,.gif,.webp,.wav,.mp3,.m4a,.aac,.flac,.ogg,.oga,.opus,.webm" aria-label="选择导出文件"></label>
        <label class="choose-dir">${ico('Folder', 15)} 选择项目或笔记本文件夹<input id="folder" type="file" webkitdirectory multiple></label>
        <div id="pending-files" hidden></div>\n        <p class="help" id="supported"></p>
        <label><span id="kind-caption">保存场景</span><select name="kind">${options(['研究', '开发', '日常'])}</select></label>
        <p class="help" id="rule"></p>
        <label id="note-field" hidden>搜索说明或转录文本（可选）<textarea name="note" rows="2" placeholder="描述这批附件，以后可以直接搜索…"></textarea></label>
        <p class="help">原文一致的记录合并展示，保留各来源。单个附件上限 64 MB，导入总量上限 512 MB。</p></div>${footer('开始导入')}`,
      );
      bindPaste(actions.pastedText);
      const dest = $('#modal select[name=project]');
      const newProject = $('#new-project');
      dest.onchange = () => {
        const create = dest.selectedOptions[0].hasAttribute('data-new');
        newProject.parentElement.hidden = !create;
        if (create) newProject.focus();
      };
      const updateRule = () => {
        const src = $('#modal select[name=source]').value;
        $('#supported').textContent =
          {
            ChatGPT: '官方 ZIP 或 conversations.json，导入当前分支。',
            Codex: '会话 JSONL / JSONL.ZST、Markdown 对话、实施计划。按项目导入时跳过代码。',
            Gemini: 'Takeout 中 Gemini Apps 的 MyActivity.html / JSON、ZIP 和 Gemini CLI 会话。',
            DeepSeek: '导出 ZIP、chat_sessions 中的 JSON，支持当前分支和旧版对话。',
            Antigravity: '导出的 Markdown 对话、实施计划、任务清单、复盘与结构化 JSON。',
            NotebookLM: '笔记、来源、导出的 Markdown、TXT、DOCX、PDF、音频和资料文件夹。',
            文档: 'Markdown、TXT、CSV、DOCX、PDF。',
          }[src] || '支持 ChatGPT、Codex、Gemini、DeepSeek、Antigravity、NotebookLM。';
        $('#rule').textContent =
          $('#modal select[name=kind]').value === '开发'
            ? '保留需求、关键讨论和方案，跳过围栏代码与工具消息。'
            : '保留自然语言问答和文字材料，跳过隐藏消息与工具调用。';
      };
      updateRule();
      $('#modal select[name=kind]').onchange = () => {
        updateRule();
      };
      $('#modal select[name=source]').onchange = (e) => {
        $('#modal select[name=kind]').value = ['Codex', 'Antigravity'].includes(e.target.value)
          ? '开发'
          : '研究';
        updateRule();
      };
      const drawFiles = () => {
        const files = batches.flatMap((b) => b.files);
        $('#source-caption').textContent = files.length ? '下一批来源' : '数据来源';
        $('#kind-caption').textContent = files.length ? '下一批场景' : '保存场景';
        $('#note-field').hidden = !files.some(
          (v) => /^(image|audio)\//.test(v.type) || /\.(?:docx|pdf|m4a|opus|webm)$/i.test(v.name),
        );
        $('#filename').textContent = files.length
          ? '已选 ' + files.length + ' 个文件 · 点击继续添加'
          : '选择文件或拖到这里';
        const container = $('#pending-files');
        container.hidden = !files.length;
        container.innerHTML = batches
          .map(
            (set, i) => `<div class="batch">
          <div class="batch-name"><strong class="clip">${esc(set.name)}</strong><small>${set.files.length} 份</small></div>
          <select aria-label="第 ${i + 1} 批来源" data-provider="${i}"><option value="">自动识别</option>${options(sources.slice(1), set.source)}</select>
          <select aria-label="第 ${i + 1} 批场景" data-scene="${i}">${options(['研究', '开发', '日常'], set.kind)}</select>
          <button type="button" class="icon" data-remove="${i}" aria-label="移除此批">${ico('X', 15)}</button>
          </div>`,
          )
          .join('');
        container.querySelectorAll('[data-remove]').forEach(
          (b) =>
            (b.onclick = (ev) => {
              ev.stopPropagation();
              batches.splice(Number(b.dataset.remove), 1);
              drawFiles();
            }),
        );
        container.querySelectorAll('[data-provider]').forEach(
          (el) =>
            (el.onchange = () => {
              const set = batches[Number(el.dataset.provider)];
              set.source = el.value;
              set.kind = ['Codex', 'Antigravity'].includes(set.source) ? '开发' : '研究';
              drawFiles();
            }),
        );
        container
          .querySelectorAll('[data-scene]')
          .forEach((el) => (el.onchange = () => (batches[Number(el.dataset.scene)].kind = el.value)));
      };
      const setFile = (x) => {
        if (!x?.length) return;
        const files = Array.from(x);
        const folder = files[0].webkitRelativePath?.split('/')[0];
        const src = $('#modal select[name=source]').value;
        batches.push({
          files,
          name: folder || files[0].name + (files.length > 1 ? ' 等' : ''),
          source: src,
          kind: $('#modal select[name=kind]').value,
        });
        $('#failure').textContent = '';
        drawFiles();
      };
      $('#file').onchange = (e) => {
        setFile(e.target.files);
        e.target.value = '';
      };
      $('#folder').onchange = (e) => {
        const selected = Array.from(e.target.files).filter(
          (f) =>
            (!/(^|\/)(?:\.|node_modules\/|vendor\/|dist\/|target\/|build\/)/i.test(f.webkitRelativePath) &&
              /\.(?:md|markdown|txt|pdf|docx|csv|jsonl|jsonl\.zst|ndjson|jpe?g|gif|webp|png|wav|mp3|m4a|aac|flac|ogg|opus|webm|resolved)$/i.test(
                f.name,
              )) ||
            (/^(?:conversations(?:[-_]\d+)?|MyActivity|session[-_].*|notebook|notes|sources)\.json$/i.test(
              f.name,
            ) &&
              !f.webkitRelativePath
                .split('/')
                .some((p) => p.startsWith('.') || ['vendor', 'node_modules'].includes(p))),
        );
        if (!selected.length) {
          $('#failure').textContent = '未找到支持的项目资料';
          return;
        }
        setFile(selected);
        e.target.value = '';
        if (dest.selectedIndex === 0) {
          const folder = selected[0].webkitRelativePath.split('/')[0];
          if (Object.hasOwn(f.projects, folder)) dest.value = folder;
          else {
            dest.selectedIndex = dest.options.length - 1;
            newProject.value = folder;
            dest.onchange();
          }
        }
      };
      $('.drop').ondragover = (e) => {
        e.preventDefault();
        $('.drop').classList.add('hover');
      };
      $('.drop').ondragleave = () => $('.drop').classList.remove('hover');
      $('.drop').ondrop = (e) => {
        e.preventDefault();
        $('.drop').classList.remove('hover');
        setFile(e.dataTransfer.files);
      };
      break;
    case 'save':
    case 'edit':
      frame(type === 'edit' ? '编辑记忆信息' : '保存记忆', saveForm(type === 'edit', m));
      $('#modal [name=date]').onchange = (ev) => {
        if (!ev.target.value) $('#modal [name=clock]').value = '';
      };
      break;
    case 'filters':
      frame(
        '筛选记忆',
        `<label>来源<select name="source"><option value="">全部来源</option>${q.source.includes(',') ? `<option selected value="${esc(q.source)}">${esc(q.source.replaceAll(',', '、'))}</option>` : ''}${options([...new Set([...Object.keys(f.sources), ...sources])], q.source)}</select></label>
   <label>写入方式<select name="channel"><option value="">全部方式</option>${Object.entries(channels)
     .map(
       ([k, v]) =>
         `<option value="${k}" ${q.channel === k ? 'selected' : ''}>${v}${st.options?.channels[k] ? ' · ' + st.options.channels[k] : ''}</option>`,
     )
     .join('')}</select></label>
   <label>检索方式<select name="mode"><option value="">混合检索</option><option value="keyword" ${q.mode ? 'selected' : ''}>仅关键词</option></select></label>
   <p class="help">可在侧栏多选来源。向量未就绪或浏览归档时使用关键词检索。</p>${footer('应用筛选')}`,
        true,
      );
      break;
    case 'order':
      frame(
        '排序方式',
        [
          ['newest', '原始时间 · 从新到旧'],
          ['oldest', '原始时间 · 从旧到新'],
          ['saved', '最近保存优先'],
        ]
          .map(([k, v]) => choice(k, 'Clock', v, q.sort === k ? ico('Check') : ''))
          .join(''),
        true,
      );
      break;
    case 'status':
      return settings();
    case 'summary': {
      const { settings: cfg } = await api('settings');
      const p = cfg.summary;
      if (p.mode === 'off') {
        notify('请在设置中启用内容整理模型');
        return;
      }
      frame(
        '提炼要点',
        `<p class="help">${p.mode === 'external' ? '本次将把当前对话的文字发送到 ' + esc(p.externalBase) + '，可能产生费用。' : '使用本地 Ollama 处理当前对话。'}原文会保留，生成的要点单独展示。</p><p>${esc(p.mode === 'external' ? p.externalModel : p.model)}</p>${footer('开始提炼')}`,
      );
      break;
    }
    case 'version': {
      const version = m.versions[Number(actions.index)];
      const rows = await api('memories/' + m.id + '/versions/' + version.hash);
      frame(
        version.conflict ? '待核对的版本' : '历史版本',
        `<p class="help">${esc(version.title)} · ${esc(version.revised || version.saved)}</p>
      ${version.hasFile ? `<a href="/api/attachments/${m.id}?version=${version.hash}" download>下载此版本附件</a>` : ''}
      <div class="versions-body">${rows.map((x) => `<section><b>${x.role === 'user' ? '我' : esc(m.source)}</b><p class="prose">${esc(x.text)}</p></section>`).join('')}</div>
      <p class="help">设为当前版本后，现有正文会转入历史，旧的提炼要点将失效。</p>${footer('设为当前版本')}`,
      );
      break;
    }
    case 'manage':
      frame(
        '记忆操作',
        choice('resume', 'MessagesSquare', '跨端续聊（Codex / Antigravity）') +
          choice('edit', 'Pencil', '编辑标题、项目与标签') +
          choice('move', 'FolderOpen', '迁移到其他项目') +
          (!m.archived ? choice('derive', 'BookMarked', '提取结构化记忆') : '') +
          (!m.archived ? choice('summary', 'Sparkles', m.summary ? '重新提炼要点' : '提炼要点') : '') +
          (m.summary ? choice('unsummarize', 'X', '移除要点') : '') +
          choice('link', 'Link2', '复制本地链接') +
          choice('archive', m.archived ? 'ArchiveRestore' : 'Archive', m.archived ? '移出归档' : '归档') +
          choice('remove', 'Trash2', '删除记忆'),
        true,
      );
      break;
    case 'resume': {
      if (!m?.id) return;
      const defaultClient = m.source === 'Codex' ? 'antigravity' : 'codex';
      let loadTimer = null;
      let loadSeq = 0;
      frame(
        '跨端续聊',
        `<div id="resume-meta" class="resume-meta">正在整理会话上下文…</div>
        <div class="pair">
          <label>目标客户端<select id="resume-client">
            <option value="codex" ${defaultClient === 'codex' ? 'selected' : ''}>Codex</option>
            <option value="antigravity" ${defaultClient === 'antigravity' ? 'selected' : ''}>Antigravity</option>
            <option value="generic">通用网页 AI（Gemini / ChatGPT / Claude）</option>
          </select></label>
          <label>上下文范围<select id="resume-turns">
            <option value="6" selected>最近 6 轮原文 + 摘要（默认）</option>
            <option value="12">最近 12 轮原文 + 摘要</option>
            <option value="0">仅交接摘要与关键结论</option>
          </select></label>
        </div>
        <label>补充下一步指令（可选）<input id="resume-note" maxlength="300" placeholder="例如：接着补完单测并验证边界情况，先不要改表结构"></label>
        <div id="resume-cli-card" class="resume-card">
          <div class="resume-card-head">
            <b>方式一：一键拉起新会话（CLI）</b>
            <button type="button" class="btn small" id="resume-copy-cli">${ico('Copy', 14)}复制命令</button>
          </div>
          <code id="resume-cli-cmd" class="resume-cmd"></code>
          <p id="resume-cli-tip" class="help"></p>
        </div>
        <div id="resume-mcp-card" class="resume-card">
          <div class="resume-card-head">
            <b>方式二：在已接入 MCP 的对话中直接续聊</b>
            <button type="button" class="btn small" id="resume-copy-mcp">${ico('Copy', 14)}复制口令</button>
          </div>
          <code id="resume-mcp-cmd" class="resume-cmd"></code>
        </div>
        <label>方式三：完整续聊提示词（可直接粘贴到任意 AI）<textarea id="resume-prompt" class="resume-prompt" rows="8" readonly></textarea></label>
        <footer><button type="button" value="cancel" class="btn">关闭</button><button type="submit" class="btn primary">${ico('Copy', 15)}复制续聊提示词</button></footer>`,
      );
      dialog.className = 'resume-dialog';
      const clientEl = $('#resume-client');
      const turnsEl = $('#resume-turns');
      const noteEl = $('#resume-note');
      const metaEl = $('#resume-meta');
      const cliCard = $('#resume-cli-card');
      const cliCmdEl = $('#resume-cli-cmd');
      const cliTipEl = $('#resume-cli-tip');
      const mcpCard = $('#resume-mcp-card');
      const mcpCmdEl = $('#resume-mcp-cmd');
      const promptEl = $('#resume-prompt');

      const refreshBundle = async () => {
        const seq = ++loadSeq;
        const client = clientEl.value;
        const turns = Number(turnsEl.value);
        const note = noteEl.value.trim();
        $('#failure').textContent = '';
        try {
          const b = await api('memories/' + encodeURIComponent(m.id) + '/resume', 'POST', {
            client,
            recent_turns: turns,
            summary_only: turns === 0,
            note,
          });
          if (seq !== loadSeq) return;
          const pills = [
            b.device ? `设备：${b.device}` : '',
            `${b.project || '未分类'}`,
            b.git_branch
              ? `分支：${b.git_branch}${b.git_dirty ? `（${b.git_dirty}未提交）` : ''}`
              : '',
            b.artifacts?.length ? `含 ${b.artifacts.length} 份计划文档` : '',
            b.thread_count > 1 ? `任务线第 ${b.thread_count} 段` : '',
            b.messages?.length
              ? `附带 ${b.messages.length}/${b.message_count} 条原文`
              : `仅摘要（共 ${b.message_count} 条）`,
            b.insights?.length ? `${b.insights.length} 条关键结论` : '',
            b.workspace ? `工作区：${b.workspace}` : '',
          ].filter(Boolean);
          metaEl.innerHTML = `<div class="resume-title">${sourceIcon(b.source)}<strong class="clip">${esc(b.title)}</strong></div>
            <div class="resume-pills">${pills.map((p) => `<span>${esc(p)}</span>`).join('')}</div>`;
          promptEl.value = b.prompt || '';
          const showClientCards = client === 'codex' || client === 'antigravity';
          cliCard.hidden = !showClientCards;
          mcpCard.hidden = !showClientCards;
          if (showClientCards) {
            cliCmdEl.textContent = client === 'antigravity' ? b.commands?.antigravity || '' : b.commands?.codex || '';
            cliTipEl.textContent =
              client === 'antigravity'
                ? '在 Antigravity 终端内运行将直接创建带上下文的新会话；在普通系统终端运行会自动复制到剪贴板。'
                : '在终端运行将在项目目录直接拉起一条已带上下文的 Codex 新会话。';
            mcpCmdEl.textContent = b.commands?.mcp || '';
          }
        } catch (ex) {
          if (seq === loadSeq) error(ex);
        }
      };

      clientEl.onchange = refreshBundle;
      turnsEl.onchange = refreshBundle;
      noteEl.oninput = () => {
        clearTimeout(loadTimer);
        loadTimer = setTimeout(refreshBundle, 240);
      };
      $('#resume-copy-cli').onclick = async () => {
        if (!cliCmdEl.textContent) return;
        await copyText(cliCmdEl.textContent);
        notify('已复制一键拉起命令');
      };
      $('#resume-copy-mcp').onclick = async () => {
        if (!mcpCmdEl.textContent) return;
        await copyText(mcpCmdEl.textContent);
        notify('已复制 MCP 续聊口令');
      };
      await refreshBundle();
      break;
    }
    case 'preview-file': {
      const file = (m?.files || []).find((x) => x.id === actions.fileId);
      if (!file) {
        notify('未找到该引用文件');
        return;
      }
      const url = '/api/files/' + encodeURIComponent(file.id);
      const isText = file.mime.startsWith('text/');
      const isMarkdown = file.mime.startsWith('text/markdown') || /\.(md|markdown)$/i.test(file.name);
      const isImage = file.mime.startsWith('image/');
      const isAudio = file.mime.startsWith('audio/');
      const sizeText =
        !file.bytes || file.bytes < 1024
          ? (file.bytes || 0) + ' B'
          : file.bytes < 1024 * 1024
            ? Math.ceil(file.bytes / 1024) + ' KB'
            : (file.bytes / (1024 * 1024)).toFixed(1) + ' MB';
      let body = `<div class="file-modal-bar">
        <span class="file-modal-meta clip" title="${esc(file.path || file.name)}">${esc(file.path || file.name)} · ${esc(sizeText)}${actions.fragment ? ' ' + esc(actions.fragment) : ''}</span>
        <span class="flex"></span>
        ${isMarkdown ? '<button type="button" class="btn small" id="file-toggle-raw">显示原文</button>' : ''}
        ${isText ? '<button type="button" class="btn small" id="file-copy-text">复制全文</button>' : ''}
        <a class="btn small primary" download href="${url}?download=1">${ico('Download', 14)}下载</a>
      </div>`;
      let rawText = '';
      if (isImage) {
        body += `<div class="file-modal-media"><img src="${url}" alt="${esc(file.name)}"></div>`;
      } else if (isAudio) {
        body += `<div class="file-modal-media"><audio controls src="${url}"></audio></div>`;
      } else if (isText) {
        const res = await fetch(url);
        if (res.status === 401) {
          location.reload();
          return;
        }
        if (!res.ok) throw Error('无法加载文件内容');
        rawText = await res.text();
        body += `<div id="file-modal-content" class="file-modal-body">${
          isMarkdown
            ? `<div class="rich">${renderProse(rawText, esc, 0, false)}</div>`
            : `<pre class="file-modal-code" tabindex="0"><code>${esc(rawText)}</code></pre>`
        }</div>`;
      } else {
        body += `<p class="help">此文件类型（${esc(file.mime)}）暂不支持页内预览，可直接下载查看。</p>`;
      }
      frame(esc(file.name), body);
      dialog.className = 'file-viewer';
      if (isText) {
        let showRaw = !isMarkdown;
        const toggleBtn = $('#file-toggle-raw');
        const contentBox = $('#file-modal-content');
        if (toggleBtn && contentBox) {
          toggleBtn.onclick = () => {
            showRaw = !showRaw;
            toggleBtn.textContent = showRaw ? '阅读模式' : '显示原文';
            contentBox.innerHTML = showRaw
              ? `<pre class="file-modal-code" tabindex="0"><code>${esc(rawText)}</code></pre>`
              : `<div class="rich">${renderProse(rawText, esc, 0, false)}</div>`;
          };
        }
        const copyBtn = $('#file-copy-text');
        if (copyBtn) copyBtn.onclick = () => copyText(rawText);
      }
      break;
    }
    case 'move':
    case 'batch-move': {
      const isBatch = type === 'batch-move';
      const ids = actions.ids || [];
      if (isBatch && !ids.length) return;
      const currentProject = isBatch ? '' : m?.project || '未分类';
      const known = Object.keys(f?.projects || {});
      const list = [...new Set([...known, '未分类'])];
      const preferred = list.find((p) => p !== currentProject) || '';
      const opts =
        list
          .map(
            (p) =>
              `<option value="${esc(p)}" ${p === preferred ? 'selected' : ''}>${esc(p)}${p === currentProject ? '（当前）' : ''}${f?.projects?.[p] ? ' · ' + f.projects[p] + ' 条' : ''}</option>`,
          )
          .join('') + `<option value="" data-new ${!preferred ? 'selected' : ''}>＋ 新建项目</option>`;
      const desc = isBatch
        ? `<p class="help">将已选的 <b>${ids.length}</b> 条记忆（含关联的结构化结论与交接记录）迁移到目标项目。</p>`
        : `<p class="help">将「${esc(m.title)}」从「<b>${esc(currentProject)}</b>」迁移到目标项目。</p>`;
      frame(
        isBatch ? `迁移已选 ${ids.length} 条记忆` : '迁移到其他项目',
        `${desc}<label>目标项目<select name="project" id="move-project">${opts}</select></label>
        <label id="move-new-wrap" hidden>新项目名称<input id="move-new-project" maxlength="60" placeholder="输入项目名称"></label>${footer('确认迁移')}`,
        true,
      );
      const sel = $('#move-project');
      const wrap = $('#move-new-wrap');
      const input = $('#move-new-project');
      const syncNew = () => {
        const isNew = Boolean(sel.selectedOptions[0]?.hasAttribute('data-new'));
        wrap.hidden = !isNew;
        input.required = isNew;
        if (isNew) input.focus();
      };
      sel.onchange = syncNew;
      syncNew();
      break;
    }
    case 'remove':
      frame(
        '删除这条记忆？',
        `<p class="warning">将删除「${esc(m.title)}」在当前来源的原文、附件、版本和索引，其他来源会保留。无法撤销。${!m.id.startsWith('m_') ? '再次导入同一会话也会跳过。' : ''}</p>${footer('确认删除')}`,
        true,
      );
      $('[type=submit]').classList.add('danger');
      break;
    case 'batch-remove': {
      const count = (actions.ids || []).length;
      if (!count) return;
      frame(
        `删除已选 ${count} 条记忆？`,
        `<p class="warning">将永久删除这 ${count} 条记忆的原文、附件、版本和索引，无法撤销。自动采集的会话会写入删除记录，避免下次同步复活。</p>${footer('确认批量删除')}`,
        true,
      );
      $('[type=submit]').classList.add('danger');
      break;
    }
    case 'purge-auto-archived': {
      const count = f?.auto_archived || 0;
      if (!count) return;
      frame(
        `清空 ${count} 条自动归档？`,
        `<p class="warning">将永久删除全部 ${count} 条由系统自动归档的一次性低价值对话，无法撤销，并阻止同一会话再次同步入库。手动归档的记忆不受影响。</p>${footer('确认清空')}`,
        true,
      );
      $('[type=submit]').classList.add('danger');
      break;
    }
    default:
      return;
  }
  const form = $('#modal form');
  let busy = false;
  dialog.oncancel = (e) => {
    if (busy) e.preventDefault();
  };
  form.onclick = async (e) => {
    const b = e.target.closest('button[type=button]');
    if (!b || !b.value || busy) return;
    const v = b.value;
    try {
      if (v === 'cancel') {
        dialog.close();
        return;
      }
      if (type === 'order') {
        dialog.close();
        await actions.browse({ ...q, sort: v });
        return;
      }
      if (v === 'mcp' || v === 'link') {
        await copyText(location.origin + (v === 'mcp' ? '/mcp' : '/#' + m.id));
        dialog.close();
        return;
      }
      if (v === 'derive') {
        const settings = await api('settings');
        const local_model = settings.settings.summary.mode === 'local';
        await api('memories/' + m.id + '/extract', 'POST', { local_model });
        dialog.close();
        await actions.afterChange(m.id);
        notify(local_model ? '规则提取完成，本地模型候选已排队' : '已按原文规则提取');
        return;
      }
      if (v === 'unsummarize') {
        await api('memories/' + m.id + '/summary', 'DELETE');
        dialog.close();
        await actions.afterChange(m.id);
        return;
      }
      if (v === 'archive') {
        busy = true;
        await api('memories/' + m.id, 'PATCH', { archived: !m.archived });
        dialog.close();
        await actions.afterChange(null);
        notify(m.archived ? '已移出归档' : '已归档，不再参与默认检索');
        return;
      }
      await showDialog(v, actions);
    } catch (ex) {
      error(ex);
    } finally {
      busy = false;
    }
  };
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (busy) return;
    const payload = Object.fromEntries(new FormData(form));
    const submit = $('#modal button[type=submit]');
    if (!submit) return;
    const old = submit.textContent;
    submit.disabled = busy = true;
    submit.textContent = '处理中…';
    $('#failure').textContent = '';
    try {
      if (typeof payload.tags === 'string')
        payload.tags = payload.tags
          .split(/[,，]/)
          .map((t) => t.trim())
          .filter(Boolean);
      if (type === 'save' || type === 'edit') {
        const [day, clock] = dateParts(type === 'edit' ? m.at : '');
        if (payload.date !== day || payload.clock !== clock) {
          if (!payload.date && payload.clock) throw Error('填写具体时刻时，请选择原始日期');
          payload.occurred_at = payload.clock
            ? new Date(payload.date + 'T' + payload.clock).toISOString()
            : payload.date;
        }
        delete payload.date;
        delete payload.clock;
      }
      if (type === 'filters') {
        dialog.close();
        await actions.browse({ ...q, ...payload });
      } else if (type === 'import') {
        const body = new FormData();
        if (!$('#paste-panel').hidden) {
          const bundle = parsePaste($('#paste-input').value);
          const project = $('#paste-project').value;
          if (project) for (const record of bundle.records) record.project = project;
          body.append('via', 'paste');
          body.append(
            'file',
            new File([JSON.stringify(bundle)], 'verblore.json', { type: 'application/json' }),
          );
          for (const key of Object.keys(payload)) delete payload[key];
        } else {
          if (!batches.length) throw Error('请选择文件或粘贴 JSON');
          if ($('#modal select[name=project] option[data-new]:checked')) {
            payload.project = $('#new-project').value.trim();
            if (!payload.project) throw Error('请输入新项目名称');
          }
          body.append('note', payload.note || '');
          delete payload.note;
          if (
            batches.reduce((sum, set) => sum + set.files.reduce((n, f) => n + f.size, 0), 0) >
            512 * 1024 * 1024
          )
            throw Error('文件总量超过 512 MB，请分批导入');
          for (const set of batches)
            for (const f of set.files) {
              body.append('provider', set.source);
              body.append('scene', set.kind);
              if (f.webkitRelativePath) body.append('relative', f.webkitRelativePath);
              body.append('modified', String(f.lastModified));
              body.append('file', f);
            }
        }
        const c = await api('transcripts?' + new URLSearchParams(payload), 'POST', body);
        dialog.close();
        await actions.afterChange(c.id, true);
        notify(
          `新增 ${c.added - c.merged} · 合并 ${c.merged} · 更新 ${c.updated} · 待核对 ${c.conflicts} · 跳过 ${c.skipped + c.empty + c.removed}`,
        );
      } else if (type === 'version') {
        const v = m.versions[Number(actions.index)];
        await api('memories/' + m.id + '/versions/' + v.hash + '/use', 'POST', {});
        dialog.close();
        await actions.afterChange(m.id, true);
        notify('版本已切换');
      } else if (type === 'summary') {
        await api('memories/' + m.id + '/summary', 'POST', {});
        dialog.close();
        await actions.afterChange(m.id === st.active ? m.id : st.active || null);
        notify('要点已生成');
      } else if (type === 'save') {
        const c = await api('memories', 'POST', payload);
        dialog.close();
        await actions.afterChange(c.id, true);
        notify(c.skipped ? '已存在相同片段，未重复保存' : '记忆已保存');
      } else if (type === 'edit') {
        await api('memories/' + m.id, 'PATCH', payload);
        dialog.close();
        if (!actions.memory || m.id === st.active) await actions.afterChange(m.id, true);
        else await actions.afterChange(st.active || null);
        notify('修改已保存');
      } else if (type === 'move') {
        const sel = $('#move-project');
        const target = sel.selectedOptions[0]?.hasAttribute('data-new')
          ? $('#move-new-project').value.trim()
          : (payload.project || '').trim();
        if (!target) throw Error('请输入目标项目名称');
        if (target === (m.project || '未分类')) throw Error('请选择其他目标项目');
        const prevProject = m.project || '未分类';
        await api('memories/' + m.id, 'PATCH', { project: target });
        dialog.close();
        const movedOutActive = m.id === st.active && st.filter.project && st.filter.project !== target;
        await actions.afterChange(movedOutActive ? null : st.active || null);
        notify(`已迁移到「${target}」`, {
          label: '撤销',
          onClick: async () => {
            await api('memories/' + encodeURIComponent(m.id), 'PATCH', { project: prevProject });
            await actions.afterChange(st.active || null);
            notify(`已迁回「${prevProject}」`);
          },
        });
      } else if (type === 'batch-move') {
        const ids = actions.ids || [];
        const sel = $('#move-project');
        const target = sel.selectedOptions[0]?.hasAttribute('data-new')
          ? $('#move-new-project').value.trim()
          : (payload.project || '').trim();
        if (!target) throw Error('请输入目标项目名称');
        const res = await api('memories/batch', 'POST', { action: 'move', ids, project: target });
        dialog.close();
        if (actions.onDone) actions.onDone();
        const movedOutActive = st.active && ids.includes(st.active) && st.filter.project && st.filter.project !== target;
        await actions.afterChange(movedOutActive ? null : st.active || null);
        notify(`已迁移 ${res.affected} 条记忆到「${target}」`);
      } else if (type === 'remove') {
        await api('memories/' + m.id, 'DELETE');
        dialog.close();
        const nextKeep = m.id === st.active ? null : st.active || null;
        await actions.afterChange(nextKeep);
        notify('已删除记忆');
      } else if (type === 'batch-remove') {
        const ids = actions.ids || [];
        const res = await api('memories/batch', 'POST', { action: 'delete', ids });
        dialog.close();
        if (actions.onDone) actions.onDone();
        const nextKeep = st.active && !ids.includes(st.active) ? st.active : null;
        await actions.afterChange(nextKeep);
        notify(`已删除 ${res.affected} 条记忆`);
      } else if (type === 'resume') {
        const text = $('#resume-prompt')?.value || '';
        if (!text) throw Error('续聊提示词尚未就绪');
        await copyText(text);
        notify('已复制跨端续聊提示词');
        dialog.close();
      } else if (type === 'purge-auto-archived') {
        const res = await api('memories/purge-auto-archived', 'POST', {});
        dialog.close();
        await actions.afterChange(null);
        notify(`已清空 ${res.deleted} 条自动归档记忆`);
      }
    } catch (ex) {
      error(ex);
    } finally {
      submit.disabled = busy = false;
      submit.textContent = old;
    }
  };
}
