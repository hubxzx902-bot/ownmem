import { $, api, esc, ico, notify, st } from './view.js';

export const titles = {
  decision: '决定',
  preference: '偏好',
  fact: '事实',
  event: '事件',
  knowledge: '知识',
  goal: '目标',
};
const origins = {
  manual: '人工记录',
  explicit: '明确保存',
  reviewed: '人工确认',
  rule: '原话规则',
  model: '模型候选',
  auto: '自动整理',
  auto_confirmed: '多次印证',
};
const states = {
  confirmed: '已确认',
  inferred: '自动整理',
  candidate: '待确认',
  superseded: '已被替代',
  rejected: '已否定',
};

function controls(list) {
  return list.map(([name, label]) => `<button type="button" data-do="${name}">${label}</button>`).join('');
}
export function cards(facts, compact = false) {
  if (!facts?.length) return '';
  return facts
    .map((x) => {
      const state = !x.valid ? '依据已变化' : x.locked ? '已锁定' : x.stale ? '可能过时' : states[x.status];
      const active = (x.status === 'confirmed' || x.status === 'inferred') && x.valid;
      const actions = [];
      if (x.valid) actions.push(['source', '查看原文']);
      if ((x.status === 'candidate' || x.status === 'inferred') && x.valid) actions.push(['confirm', '确认']);
      if (x.locked) actions.push(['unlock', '解锁']);
      else {
        if (x.status === 'confirmed' && x.valid) actions.push(['lock', '锁定']);
        if (x.status !== 'superseded') actions.push(['reject', '否定']);
      }
      const location =
        x.start_seq === x.end_seq
          ? '第 ' + (x.end_seq + 1) + ' 条消息'
          : '第 ' + (x.start_seq + 1) + '–' + (x.end_seq + 1) + ' 条消息';
      const support = x.support_count > 1 ? ` · ${x.support_count} 次印证` : '';
      return `<section class="fact ${active ? 'active-fact' : ''}" data-fact="${esc(x.id)}">
    <div class="fact-heading"><span>${titles[x.type]}</span><strong>${esc(x.topic)}</strong><small>${state}</small></div>
    <p>${esc(x.statement)}</p>
    <div class="fact-note">${x.scope === 'global' ? '跨项目偏好 · ' : ''}${origins[x.origin] || '已记录'}${support} · ${esc(x.project)} · ${x.valid ? location : '请重新核实原文'}</div>
    <div class="fact-actions">${controls(actions)}</div>
    ${compact ? '' : `<small class="clip">${esc(x.title)}</small>`}
   </section>`;
    })
    .join('');
}
function panel(title, body, submit = '') {
  const dialog = $('#modal');
  dialog.className = 'knowledge-panel';
  dialog.innerHTML = `<form><header><h2 id="modalTitle">${esc(title)}</h2><button class="icon" type="button" aria-label="关闭窗口" id="k-close">${ico('X')}</button></header>
 ${body}<p id="failure" role="alert"></p>
 ${submit ? `<footer><button type="button" class="btn" id="k-cancel">取消</button><button class="btn primary" type="submit">${submit}</button></footer>` : ''}</form>`;
  dialog.oncancel = null;
  const close = () => dialog.close();
  $('#k-close').onclick = close;
  if (submit) $('#k-cancel').onclick = close;
  if (!dialog.open) dialog.showModal();
  return dialog.querySelector('form');
}
function submit(form, save) {
  form.onsubmit = async (ev) => {
    ev.preventDefault();
    const button = form.querySelector('button[type=submit]');
    if (button.disabled) return;
    button.disabled = true;
    try {
      await save(Object.fromEntries(new FormData(form)));
    } catch (e) {
      $('#failure').textContent = e.message;
    } finally {
      button.disabled = false;
    }
  };
}

function existing(list, topic, type, scope, project) {
  const norm = (t) => t.replace(/\s/g, '').toLowerCase();
  return list.find(
    (x) =>
      x.status === 'confirmed' &&
      x.scope === scope &&
      x.type === type &&
      norm(x.topic) === norm(topic) &&
      (scope === 'global' || x.project === project),
  );
}
function replacing(x) {
  if (!x) return '';
  if (x.locked) return `<p class="warning">该主题已锁定。请在原文中解锁后再替代。</p>`;
  return `<label class="check consent"><input type="checkbox" name="supersedes" value="${esc(x.id)}" required>替代原结论并保留历史「${esc(x.statement)}」</label>`;
}
export async function createInsight(idx, done) {
  const m = st.doc;
  const list = await api('insights?project=' + encodeURIComponent(m.project));
  const previous = idx > 0 && m.messages[idx - 1].role === 'assistant' && m.messages[idx].role === 'user';
  const form = panel(
    '从原文记录记忆',
    `<p class="help">关联「${esc(m.title)}」第 ${idx + 1} 条消息。请把用户决定和助手建议分开。</p>
 <div class="pair"><label>类型<select name="type">${Object.entries(titles)
   .map(([k, v]) => `<option value="${k}">${v}</option>`)
   .join('')}</select></label>
 <label>主题<input name="topic" required maxlength="80" placeholder="例如：同步策略"></label></div>
 <label>记忆内容<textarea name="statement" required rows="4" maxlength="500">${esc(m.messages[idx].role === 'user' && m.messages[idx].text.length <= 240 ? m.messages[idx].text : '')}</textarea></label>
 ${idx > 0 ? `<label class="check"><input type="checkbox" name="previous" ${previous ? 'checked' : ''}>将上一条消息也作为依据</label>` : ''}
 <label class="check" id="k-global" hidden><input type="checkbox" name="global">明确允许跨项目使用这条偏好</label>
 <label class="check"><input name="locked" type="checkbox">锁定这条记忆，解锁前不允许替代</label>
 <div id="replace"></div>`,
    '确认记录',
  );
  const update = () => {
    const v = Object.fromEntries(new FormData(form));
    $('#k-global').hidden = v.type !== 'preference';
    const scope = v.type === 'preference' && v.global ? 'global' : 'project';
    $('#replace').innerHTML = replacing(existing(list, v.topic, v.type, scope, m.project));
  };
  form.oninput = (ev) => {
    if (['topic', 'type', 'global'].includes(ev.target.name)) update();
  };
  submit(form, async (v) => {
    await api('memories/' + m.id + '/insights', 'POST', {
      type: v.type,
      topic: v.topic,
      statement: v.statement,
      locked: !!v.locked,
      scope: v.type === 'preference' && v.global ? 'global' : 'project',
      start_seq: idx - (v.previous ? 1 : 0),
      end_seq: idx,
      status: 'confirmed',
      supersedes: v.supersedes || '',
    });
    $('#modal').close();
    await done(m.id);
    notify('已关联原文并保存');
  });
}
export function reviseFact(x, done) {
  const label = titles[x.type];
  const global = x.scope === 'global';
  const form = panel(
    '更新' + label,
    `<b>${esc(x.topic)}</b>
     <div class="review-quote"><b>原${label}</b><p>${esc(x.statement)}</p></div>
     <label>新${label}<textarea name="statement" autofocus rows="4" maxlength="500" required>${esc(x.statement)}</textarea></label>
     <p class="help">确认后，新内容将作为一条手动记忆保存在「${esc(x.project)}」，从本次确认起生效。原文和旧${label}仍可在历史中查看。</p>
     <label class="check"><input type="checkbox" name="locked">${global ? '锁定新偏好并允许跨项目召回' : '锁定新' + label + '，解锁前不允许替代'}</label>`,
    '确认更新',
  );
  submit(form, async (values) => {
    await api('insights/' + x.id + '/revision', 'POST', {
      project: x.project,
      statement: values.statement,
      locked: !!values.locked,
    });
    $('#modal').close();
    await done();
    notify(label + '已更新，原记录已保留');
  });
}

export async function reviewFact(x, action, done) {
  if (action === 'source') {
    $('#modal').close();
    location.hash = x.memory + '/' + x.start_seq;
    requestAnimationFrame(() => $('#msg-' + x.start_seq)?.scrollIntoView({ block: 'center' }));
    return;
  }
  const names = { confirm: '确认记忆', reject: '否定记忆', lock: '锁定记忆', unlock: '解锁记忆' };
  const list = action === 'confirm' ? await api('insights?project=' + encodeURIComponent(x.project)) : [];
  const current = existing(list, x.topic, x.type, x.scope, x.project);
  const src = await api('memories/' + x.memory);
  const evidence = src.messages
    .slice(x.start_seq, x.end_seq + 1)
    .map(
      (msg) =>
        `<div class="review-quote"><b>${msg.role === 'user' ? '用户' : msg.role === 'assistant' ? '助手' : '材料'}</b><p>${esc(msg.text)}</p></div>`,
    )
    .join('');
  const form = panel(
    names[action],
    `<b>${esc(x.topic)}</b><p>${esc(x.statement)}</p>
  <div class="review-source">${x.valid ? evidence : '原始依据已变化，不能确认。'}</div>
  ${replacing(current)}${action === 'reject' ? '<p class="help">否定后停止使用这条结论，仍保留原始消息。</p>' : ''}`,
    names[action],
  );
  submit(form, async (v) => {
    await api('insights/' + x.id + '/review', 'POST', { action, supersedes: v.supersedes || '' });
    $('#modal').close();
    await done(x.memory);
    notify('记忆状态已更新');
  });
}

export async function library(done) {
  const list = await api('insights');
  const form = panel(
    '结构化记忆',
    `<p class="help">已确认和自动整理的记忆均可参与召回（已锁定优先，可在设置中一键撤销自动变更）。点击原文核对上下文。</p>
 <div class="pair"><label>项目<select id="fact-project"><option value="">全部项目</option>${[...new Set(list.map((x) => x.project))].map((n) => `<option>${esc(n)}</option>`).join('')}</select></label>
 <label>状态<select id="fact-state"><option value="">全部状态</option><option value="candidate">待确认</option><option value="inferred">自动整理</option><option value="confirmed">已确认</option><option value="locked">已锁定</option><option value="superseded">历史</option></select></label></div>
 <div class="fact-list"></div>`,
  );
  const render = () => {
    const status = $('#fact-state').value,
      project = $('#fact-project').value;
    const subset = list.filter(
      (x) =>
        (!project || x.project === project) &&
        (!status || (status === 'locked' ? x.locked : status === x.status)),
    );
    $('.fact-list').innerHTML =
      cards(subset) ||
      '<p class="help">暂无记录。点击原文消息旁的书签按钮，或在更多操作中选择「提取结构化记忆」。</p>';
  };
  if (st.filter.project && list.some((x) => x.project === st.filter.project))
    $('#fact-project').value = st.filter.project;
  form.onchange = render;
  form.onclick = (e) => {
    const btn = e.target.closest('[data-do]');
    if (!btn) return;
    const item = list.find((x) => x.id === btn.closest('[data-fact]').dataset.fact);
    reviewFact(item, btn.dataset.do, async () => {
      await done(st.active);
      await library(done);
    }).catch((err) => ($('#failure').textContent = err.message));
  };
  render();
}
