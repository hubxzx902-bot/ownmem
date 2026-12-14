import { $, api, esc, ico, notify, st } from './view.js';

export const channels = {
  mcp: 'MCP',
  hook: '自动采集',
  manual: '手动保存',
  browser: '浏览器扩展',
  paste: '粘贴导入',
  capture: '离线采集包',
  file: '文件导入',
  inbox: '自动收件箱',
  unknown: '历史未标注',
};
export const channelName = (key) => channels[key] || channels.unknown;
export const ordered = (dict) =>
  Object.entries(dict || {}).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], 'zh-CN'));
export const selectedSources = () => st.filter.source.split(',').filter(Boolean);

export function tagPicker(browse) {
  const dialog = $('#modal');
  const tags = ordered(st.options?.tags || st.facets.tags);
  dialog.className = 'compact catalog';
  dialog.innerHTML = `<form><header><h2 id="modalTitle">全部标签 <small>${tags.length}</small></h2>
    <button type="button" class="icon" aria-label="关闭窗口">${ico('X')}</button></header>
    <input type="search" placeholder="查找标签" aria-label="查找标签" autofocus>
    <div class="catalog-list" role="group" aria-label="标签列表"></div>
    </form>`;
  const field = dialog.querySelector('input');
  const list = dialog.querySelector('.catalog-list');
  const render = () => {
    const q = field.value.trim().toLocaleLowerCase();
    list.innerHTML =
      tags
        .filter(([k]) => k.toLocaleLowerCase().includes(q))
        .map(
          ([k, n]) =>
            `<button type="button" data-label="${esc(k)}" aria-pressed="${st.filter.tag === k}">
        <span class="clip"># ${esc(k)}</span><small>${n}</small></button>`,
        )
        .join('') || '<p class="help">当前范围没有匹配的标签</p>';
  };
  field.oninput = render;
  dialog.querySelector('header button').onclick = () => dialog.close();
  dialog.querySelector('form').onsubmit = (ev) => {
    ev.preventDefault();
    list.querySelector('button')?.click();
  };
  list.onclick = (ev) => {
    const key = ev.target.closest('button')?.dataset.label;
    if (!key) return;
    dialog.close();
    browse({ ...st.filter, tag: key === st.filter.tag ? '' : key });
  };
  render();
  dialog.showModal();
}

export async function projects(afterChange) {
  const dialog = $('#modal');
  const all = await api('projects');
  if (!all.length) return notify('暂无可管理的项目');
  dialog.className = 'project-manager';
  dialog.innerHTML = `<form>
    <header><h2 id="modalTitle">项目管理</h2><button type="button" class="icon" aria-label="关闭窗口">${ico('X')}</button></header>
    <label>选择项目<select id="project-choice"><option value="">请选择项目</option>
      ${all.map((p) => `<option value="${esc(p.name)}" ${p.name === st.filter.project ? 'selected' : ''}>${esc(p.name)} · ${p.count} 条</option>`).join('')}
    </select></label>
    <div id="impact"></div>
    <p id="failure" role="alert"></p>
    <footer><button type="button" class="btn" id="dismiss">取消</button>
      <button type="submit" class="btn primary danger" disabled>删除整个项目</button></footer>
    </form>`;
  const form = dialog.querySelector('form');
  const select = $('#project-choice'),
    impact = $('#impact'),
    submit = form.querySelector('[type=submit]');
  let preview,
    request = 0,
    busy = false;
  dialog.oncancel = (e) => {
    if (busy) e.preventDefault();
  };
  const close = () => {
    if (!busy) dialog.close();
  };
  form.querySelector('header button').onclick = $('#dismiss').onclick = close;
  const validate = () => {
    submit.disabled =
      busy ||
      !preview ||
      preview.project !== select.value ||
      form.elements.confirm?.value !== preview.project ||
      [...impact.querySelectorAll('textarea:enabled')].some(
        (el) => !el.value.trim() || el.value.trim() === preview.lessons[Number(el.dataset.index)].text.trim(),
      );
  };
  const refresh = async () => {
    const seq = ++request;
    const project = select.value;
    preview = null;
    submit.disabled = true;
    $('#failure').textContent = '';
    impact.innerHTML = project
      ? '<p class="help">正在检查项目内容…</p>'
      : '<p class="help">选择后预览删除范围，包含这个项目的全部来源和归档记录。</p>';
    if (!project) return;
    try {
      const p = await api('projects/preview', 'POST', { project });
      if (seq !== request || !form.isConnected) return;
      preview = p;
      impact.innerHTML = `<div class="impact-stats">
        ${[
          ['来源记录', p.records],
          ['其中已归档', p.archived],
          ['消息', p.messages],
          ['结构化记忆', p.insights],
          ['历史版本', p.versions],
          ['独占附件', p.files - p.shared],
        ]
          .map(([name, n]) => `<div><b>${n}</b><span>${name}</span></div>`)
          .join('')}
        </div>
        <p class="help">按原始来源计数，含合并展示的记录。${p.shared ? `其他项目仍引用的 ${p.shared} 份附件将保留。` : ''}${p.bindings ? `同时解除 ${p.bindings} 个工作区绑定。` : ''}${p.locked ? `包含 ${p.locked} 条锁定记忆。` : ''}</p>
        ${
          p.lessons.length
            ? `<details class="retain"><summary>可保留的通用经验 · ${p.lessons.length}</summary>
          <p class="help">勾选后请改写，去掉业务细节和身份信息。仅将新文字存入「保留的经验」。</p>
          ${p.lessons
            .map(
              (
                l,
                i,
              ) => `<label class="check"><input type="checkbox" data-index="${i}"><span>${esc(l.text)}</span></label>
              <textarea data-index="${i}" aria-label="改写第 ${i + 1} 条经验" maxlength="600" placeholder="写下可独立复用的经验" hidden disabled></textarea>`,
            )
            .join('')}
          </details>`
            : ''
        }
        <p class="warning">将永久删除「${esc(project)}」的全部记忆、要点及索引，无法撤销。原始文件、外部平台和已有备份会保留。</p>
        <label>输入项目名「${esc(project)}」确认<input name="confirm" autocomplete="off" spellcheck="false" required></label>`;
    } catch (e) {
      if (seq === request && form.isConnected) {
        impact.textContent = '';
        $('#failure').textContent = e.message;
      }
    }
  };
  select.onchange = refresh;
  impact.oninput = validate;
  impact.onchange = (ev) => {
    if (ev.target.type === 'checkbox') {
      const area = impact.querySelector(`textarea[data-index="${ev.target.dataset.index}"]`);
      area.disabled = area.hidden = !ev.target.checked;
      if (!area.hidden) area.focus();
    }
    validate();
  };
  form.onsubmit = async (e) => {
    e.preventDefault();
    validate();
    if (submit.disabled) return;
    const { project, token, lessons } = preview;
    const keep = [...impact.querySelectorAll('textarea:enabled')].map((el) => ({
      id: lessons[Number(el.dataset.index)].id,
      text: el.value.trim(),
    }));
    busy = true;
    submit.disabled = select.disabled = true;
    try {
      await api('projects/delete', 'POST', { project, confirm: form.elements.confirm.value, token, keep });
      dialog.close();
      await afterChange(null, true);
      notify(`已删除「${project}」${keep.length ? `，保留 ${keep.length} 条经验` : ''}`);
    } catch (ex) {
      if (form.isConnected) {
        if (ex.message.includes('重新预览')) await refresh();
        $('#failure').textContent = ex.message;
      }
    } finally {
      busy = false;
      select.disabled = false;
      validate();
    }
  };
  dialog.showModal();
  await refresh();
}
