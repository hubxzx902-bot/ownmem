import { $, api, copyText, esc, ico, notify, shortDate, st } from './view.js';

export const SPACE_LABELS = {
  '': '待分类',
  work: '工作',
  personal: '个人',
  casual: '闲聊',
  vault: '私密',
};

const KIND_LABELS = {
  principle: '原则',
  goal: '目标',
  preference: '偏好',
  pattern: '模式',
  fact: '事实',
  decision: '决策',
};

const OUTCOME_LABELS = {
  pending: '进行中',
  validated: '符合预期',
  mixed: '好坏参半',
  regretted: '踩坑后悔',
  abandoned: '中止放弃',
};

let activeTab = 'constitution';
let activeSpace = '';
let activeDecisionFilter = '';
let cachedProfile = null;
let lastBrief = null;

export function spaceLabel(sp) {
  return SPACE_LABELS[sp || ''] || '待分类';
}

export async function openProfileView(tab) {
  if (tab) activeTab = tab;
  st.profileView = true;
  st.entityView = false;
  st.active = '';
  st.doc = null;
  st.topics = null;
  document.body.classList.add('profile-mode');
  document.body.classList.remove('entity-mode', 'reading');
  const reader = $('#reader');
  reader.setAttribute('aria-label', '自我档案与决策复盘');
  reader.innerHTML = `<div class="profile-page"><p class="help">正在加载自我档案…</p></div>`;
  try {
    const qs = activeSpace ? '?space=' + encodeURIComponent(activeSpace) : '';
    cachedProfile = await api('profile' + qs);
    renderProfile(reader);
  } catch (e) {
    reader.innerHTML = `<div class="profile-page"><p class="help">${esc(e.message)}</p></div>`;
  }
}

function renderProfile(reader) {
  const data = cachedProfile;
  if (!data) return;
  const stats = data.space_stats || {};
  const tabs = [
    ['constitution', `自我档案 (${(data.constitution || []).length})`],
    ['decisions', `决策复盘 (${(data.decisions || []).length}${data.due_count ? ' · 到期 ' + data.due_count : ''})`],
    ['brief', '决策简报（魔鬼代言人）'],
    ['spaces', `空间与分类${stats.unassigned ? ' · 待分 ' + stats.unassigned : ''}`],
  ];

  const spaceBar = ['', 'work', 'personal', 'casual', 'vault']
    .map(
      (sp) =>
        `<button type="button" class="pill${activeSpace === sp ? ' active' : ''}" data-profile-space="${esc(sp)}">${esc(sp ? SPACE_LABELS[sp] : '全部空间')}</button>`,
    )
    .join('');

  let pane = '';
  if (activeTab === 'constitution') pane = renderConstitutionPane(data);
  else if (activeTab === 'decisions') pane = renderDecisionsPane(data);
  else if (activeTab === 'brief') pane = renderBriefPane();
  else pane = renderSpacesPane(data);

  reader.innerHTML = `<div class="profile-page">
    <header class="profile-head">
      <div>
        <h2>${ico('Sparkles', 20)} 自我档案与决策外脑</h2>
        <p class="help">把「你锁定的原则」与「AI 归纳的习惯」分开呈现；记录每次重要决策的结果，让历史成为校准器而不是锁链。</p>
      </div>
      <div class="profile-head-actions">
        <button type="button" class="btn" data-profile-op="quick-capture">${ico('NotebookPen', 15)} 快捷速记 / 语音</button>
        <button type="button" class="btn primary" data-profile-op="new-statement">${ico('Plus', 15)} 声明原则 / 目标</button>
      </div>
    </header>
    <div class="profile-tabs">${tabs
      .map(([k, label]) => `<button type="button" class="tab-btn${activeTab === k ? ' active' : ''}" data-profile-tab="${k}">${esc(label)}</button>`)
      .join('')}</div>
    ${activeTab === 'constitution' || activeTab === 'decisions' ? `<div class="profile-spaces">${spaceBar}</div>` : ''}
    <div class="profile-body">${pane}</div>
  </div>`;

  bindProfileEvents(reader);
}

function renderConstitutionPane(data) {
  const constit = data.constitution || [];
  const observed = data.observed || [];
  const card = (f, isObserved) => `<div class="profile-card${f.locked ? ' locked' : ''}">
    <div class="profile-card-top">
      <span class="badge kind-${esc(f.type)}">${esc(KIND_LABELS[f.type] || f.type)}</span>
      ${f.locked ? `<span class="badge lock-badge">${ico('ShieldCheck', 12)} 已锁定</span>` : ''}
      ${isObserved ? `<span class="badge">${f.status === 'candidate' ? '待核对' : 'AI 归纳'}</span>` : ''}
      <strong>${esc(f.topic)}</strong>
      <span class="flex"></span>
      <small class="help">${esc(f.project)} · ${shortDate(f.conversation_at || f.saved)}</small>
    </div>
    <p class="profile-stmt">${esc(f.statement)}</p>
    <div class="profile-card-actions">
      <button type="button" class="profile-btn subtle" data-profile-open="${esc(f.memory)}" data-seq="${f.end_seq || 0}">查看原文</button>
      ${
        isObserved
          ? `<button type="button" class="profile-btn accent" data-profile-review="${esc(f.id)}" data-decision="confirm-lock">认同并锁定</button>
             <button type="button" class="profile-btn" data-profile-override="${esc(f.id)}" data-type="${esc(f.type)}" data-topic="${esc(f.topic)}">改写推翻</button>
             <button type="button" class="profile-btn subtle" data-profile-review="${esc(f.id)}" data-decision="reject">驳回</button>`
          : `<button type="button" class="profile-btn" data-profile-override="${esc(f.id)}" data-type="${esc(f.type)}" data-topic="${esc(f.topic)}">更新推翻</button>
             <button type="button" class="profile-btn subtle" data-profile-review="${esc(f.id)}" data-decision="${f.locked ? 'unlock' : 'lock'}">${f.locked ? '解锁' : '锁定'}</button>`
      }
    </div>
  </div>`;

  return `<section class="profile-section">
      <h3>一、我定义并锁定的原则、目标与边界 <small class="help">（后台整理永不自动覆盖）</small></h3>
      ${constit.length ? constit.map((f) => card(f, false)).join('') : '<p class="help">还没有手动锁定的个人原则或目标，点击右上角「声明原则 / 目标」立即添加。</p>'}
    </section>
    <section class="profile-section">
      <h3>二、AI 从历史对话归纳的我 <small class="help">（审视、认同锁定或直接推翻）</small></h3>
      ${observed.length ? observed.map((f) => card(f, true)).join('') : '<p class="help">当前没有待审视的模型归纳项。</p>'}
    </section>`;
}

function renderDecisionsPane(data) {
  const list = (data.decisions || []).filter((d) => {
    if (!activeDecisionFilter) return true;
    if (activeDecisionFilter === 'due') return d.due;
    return d.review?.outcome_status === activeDecisionFilter;
  });
  const filters = [
    ['', `全部 (${(data.decisions || []).length})`],
    ['due', `到期待复盘 (${data.due_count || 0})`],
    ['pending', '进行中'],
    ['regretted', `踩坑后悔 (${data.regretted_count || 0})`],
    ['mixed', '好坏参半'],
    ['validated', `符合预期 (${data.validated_count || 0})`],
  ];
  const rows = list
    .map((d) => {
      const r = d.review || { outcome_status: 'pending' };
      const stClass = 'outcome-' + (r.outcome_status || 'pending');
      return `<div class="profile-card">
        <div class="profile-card-top">
          <span class="badge ${stClass}">${esc(OUTCOME_LABELS[r.outcome_status] || r.outcome_status)}</span>
          ${d.due ? '<span class="badge outcome-regretted">已到复盘日</span>' : ''}
          ${d.space ? `<span class="badge">${esc(spaceLabel(d.space))}</span>` : ''}
          <strong>${esc(d.insight.topic)}</strong>
          <span class="flex"></span>
          <small class="help">${esc(d.insight.project)} · ${shortDate(d.insight.conversation_at || d.insight.saved)}</small>
        </div>
        <p class="profile-stmt">${esc(d.insight.statement)}</p>
        ${r.assumptions?.length ? `<p class="help"><b>当时假设：</b>${esc(r.assumptions.join('；'))}</p>` : ''}
        ${r.expected_outcome ? `<p class="help"><b>预期结果：</b>${esc(r.expected_outcome)}</p>` : ''}
        ${r.actual_outcome ? `<p class="help"><b>实际结果：</b>${esc(r.actual_outcome)}</p>` : ''}
        ${r.lesson ? `<p class="help"><b>复盘教训：</b>${esc(r.lesson)}</p>` : ''}
        ${r.review_at ? `<p class="help"><b>复盘日期：</b>${esc(r.review_at)}</p>` : ''}
        <div class="profile-card-actions">
          <button type="button" class="profile-btn subtle" data-profile-open="${esc(d.insight.memory)}" data-seq="${d.insight.end_seq || 0}">查看原决策对话</button>
          <button type="button" class="profile-btn accent" data-decision-review="${esc(d.insight.id)}">记录结果 / 复盘</button>
        </div>
      </div>`;
    })
    .join('');

  return `<div class="profile-spaces">${filters
    .map(
      ([k, label]) =>
        `<button type="button" class="pill${activeDecisionFilter === k ? ' active' : ''}" data-decision-filter="${k}">${esc(label)}</button>`,
    )
    .join('')}</div>
    <section class="profile-section">${rows || '<p class="help">当前筛选下没有决策记录。</p>'}</section>`;
}

function renderBriefPane() {
  return `<section class="profile-section brief-builder">
    <h3>打包决策简报（魔鬼代言人框架）</h3>
    <p class="help">Verblore 本身不做聊天，而是将你的现行原则、过往同类决策与踩坑结果、跨时间立场演变和反方线索一次打包，粘贴给任意外部大模型做深度推演。</p>
    <form id="brief-form" class="fields">
      <label>你正在权衡的决策问题<textarea name="question" rows="3" maxlength="512" required placeholder="例如：要不要把更多时间押注在独立产品上？或者要不要重仓某方向？">${esc(lastBrief?.question || '')}</textarea></label>
      <div class="space-checks">
        <span>纳入空间：</span>
        <label class="check"><input type="checkbox" name="sp" value="work" checked>工作</label>
        <label class="check"><input type="checkbox" name="sp" value="personal" checked>个人</label>
        <label class="check"><input type="checkbox" name="sp" value="casual" checked>闲聊</label>
        <label class="check"><input type="checkbox" name="sp" value="vault">私密（默认不纳入，按需勾选）</label>
      </div>
      <div class="profile-card-actions">
        <button type="submit" class="btn primary">生成决策简报</button>
        ${lastBrief ? '<button type="button" class="btn" id="copy-brief-btn">复制完整简报给外部 AI</button>' : ''}
      </div>
    </form>
    ${
      lastBrief
        ? `<div class="brief-result">
            <p class="help">已命中：现行原则 ${lastBrief.constitution?.length || 0} 条 · 历史决策 ${lastBrief.past_decisions?.length || 0} 条 · 立场演变 ${lastBrief.evolution?.length || 0} 条 · 冲突/反方线索 ${lastBrief.counter_evidence?.length || 0} 条 · 相关原文 ${lastBrief.supporting_hits?.length || 0} 条</p>
            <pre class="brief-pre">${esc(lastBrief.prompt_text || '')}</pre>
          </div>`
        : ''
    }
  </section>`;
}

function renderSpacesPane(data) {
  const s = data.space_stats || {};
  const projects = data.project_spaces || [];
  const rows = projects
    .map(
      (p) => `<div class="space-proj-row" data-space-proj="${esc(p.project)}">
        <div class="space-proj-name"><b>${esc(p.project)}</b><small class="help">${p.count || 0} 条</small></div>
        <select class="space-proj-select" aria-label="${esc(p.project)}默认空间">
          <option value="" ${!p.space ? 'selected' : ''}>未设定（由 CLI 逐条分类）</option>
          <option value="work" ${p.space === 'work' ? 'selected' : ''}>工作 (work)</option>
          <option value="personal" ${p.space === 'personal' ? 'selected' : ''}>个人 (personal)</option>
          <option value="casual" ${p.space === 'casual' ? 'selected' : ''}>闲聊 (casual)</option>
          <option value="vault" ${p.space === 'vault' ? 'selected' : ''}>私密 (vault · 禁外发第三方 API)</option>
        </select>
        <label class="check"><input type="checkbox" class="space-proj-noext" ${p.no_external ? 'checked' : ''}>禁外发第三方 API</label>
        <button type="button" class="test space-proj-save">保存</button>
      </div>`,
    )
    .join('');

  return `<section class="profile-section">
      <h3>空间分布与 CLI 智能分类</h3>
      <p class="help">工作 ${s.work || 0} · 个人 ${s.personal || 0} · 闲聊 ${s.casual || 0} · 私密 ${s.vault || 0} · <b>待分类 ${s.unassigned || 0}</b></p>
      <p class="help">存量历史记录默认保持「待分类」，不会粗暴一刀切。点击下方按钮将待分类记录批量排入整理队列，由本机/服务器 CLI（Codex / Antigravity）或整理模型逐条按语义归类；人工锁定的分类永不被覆写。</p>
      <div class="profile-card-actions">
        <button type="button" class="btn primary" id="classify-spaces-btn">用 CLI / 模型批量分类待分类记忆</button>
        <small id="classify-status" class="help" role="status"></small>
      </div>
    </section>
    <section class="profile-section">
      <h3>按项目设置默认空间与外发策略</h3>
      ${rows || '<p class="help">暂无项目。</p>'}
    </section>`;
}

function openQuickCaptureModal() {
  const modal = $('#modal');
  modal.className = 'dialog';
  const mobileURL = location.origin + '/mobile';
  let mediaRecorder = null;
  let chunks = [];
  let recordedBlob = null;
  modal.innerHTML = `<form autocomplete="off">
    <header><h2 id="modalTitle">快捷速记 / 语音记录</h2><button type="button" class="icon close" aria-label="关闭">${ico('X')}</button></header>
    <div class="fields">
      <div class="pair">
        <label>所属空间<select name="space">
          <option value="personal" selected>个人 (personal)</option>
          <option value="work">工作 (work)</option>
          <option value="casual">闲聊 (casual)</option>
          <option value="vault">私密 (vault)</option>
        </select></label>
        <label>记录类型<select name="type">
          <option value="">随手记 / 聊天片段</option>
          <option value="principle">锁定一条个人原则</option>
          <option value="decision">记录一条重要决策</option>
          <option value="goal">记录阶段目标</option>
          <option value="pattern">记录行为模式</option>
        </select></label>
      </div>
      <div class="pair">
        <label>标题（可选）<input name="title" maxlength="120" placeholder="可留空自动截取首句"></label>
        <label>项目（可选）<input name="project" maxlength="60" placeholder="留空自动识别"></label>
      </div>
      <label>内容<textarea name="text" rows="5" placeholder="粘贴手机 AI 聊天、随手想法，或点击下方直接录一段语音…"></textarea></label>
      <div class="quick-media-row">
        <button type="button" class="btn" id="qc-rec-btn">开始语音直录</button>
        <input type="file" name="file" id="qc-file" accept="audio/*,image/*,.pdf" aria-label="选择音频图片或PDF" />
      </div>
      <audio id="qc-audio" controls hidden></audio>
      <p class="help quick-mobile-tip">手机端访问同一地址可添加到主屏幕：<button type="button" class="profile-btn subtle" id="qc-copy-mobile">${ico('Copy', 13)} 复制手机端速记地址</button></p>
      <p role="alert" id="qc-err"></p>
    </div>
    <footer><button type="button" class="btn close">取消</button><button type="submit" class="btn primary">保存</button></footer>
  </form>`;

  const stopRec = () => {
    if (mediaRecorder && mediaRecorder.state === 'recording') {
      try {
        mediaRecorder.stop();
      } catch {
        /* ignore */
      }
    }
  };
  modal.querySelectorAll('.close').forEach((b) => (b.onclick = () => { stopRec(); modal.close(); }));
  modal.onclose = stopRec;
  modal.querySelector('#qc-copy-mobile').onclick = () =>
    copyText(mobileURL, '已复制手机端速记地址（手机浏览器打开即可添加到桌面）');

  const recBtn = modal.querySelector('#qc-rec-btn');
  const audioEl = modal.querySelector('#qc-audio');
  const errEl = modal.querySelector('#qc-err');
  recBtn.onclick = async () => {
    errEl.textContent = '';
    if (mediaRecorder && mediaRecorder.state === 'recording') {
      mediaRecorder.stop();
      recBtn.textContent = '开始语音直录';
      recBtn.classList.remove('danger');
      return;
    }
    if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === 'undefined') {
      errEl.textContent = '当前浏览器不支持麦克风直录，可直接选择音频文件上传。';
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      chunks = [];
      recordedBlob = null;
      const mime = MediaRecorder.isTypeSupported('audio/mp4') ? 'audio/mp4' : 'audio/webm';
      mediaRecorder = new MediaRecorder(stream, { mimeType: mime });
      mediaRecorder.ondataavailable = (ev) => {
        if (ev.data && ev.data.size > 0) chunks.push(ev.data);
      };
      mediaRecorder.onstop = () => {
        stream.getTracks().forEach((t) => t.stop());
        recordedBlob = new Blob(chunks, { type: mime });
        recordedBlob.name = `voice-${Date.now()}.${mime.includes('mp4') ? 'm4a' : 'webm'}`;
        audioEl.src = URL.createObjectURL(recordedBlob);
        audioEl.hidden = false;
      };
      mediaRecorder.start();
      recBtn.textContent = '停止录音';
      recBtn.classList.add('danger');
    } catch (e) {
      errEl.textContent = '无法开启麦克风：' + e.message;
    }
  };

  modal.querySelector('form').onsubmit = async (ev) => {
    ev.preventDefault();
    stopRec();
    const f = ev.target;
    errEl.textContent = '';
    const text = f.text.value.trim();
    const picked = modal.querySelector('#qc-file').files?.[0] || recordedBlob || null;
    if (!text && !picked) {
      errEl.textContent = '请输入内容或录制/选择一段语音。';
      return;
    }
    try {
      if (picked) {
        const fd = new FormData();
        fd.append('space', f.space.value);
        if (f.type.value) fd.append('type', f.type.value);
        if (f.title.value.trim()) fd.append('title', f.title.value.trim());
        if (f.project.value.trim()) fd.append('project', f.project.value.trim());
        if (text) fd.append('text', text);
        fd.append('file', picked, picked.name || 'voice.webm');
        await api('capture/quick', 'POST', fd);
      } else {
        await api('capture/quick', 'POST', {
          space: f.space.value,
          type: f.type.value,
          title: f.title.value.trim(),
          project: f.project.value.trim(),
          text,
        });
      }
      modal.close();
      notify(picked?.type?.startsWith('audio/') ? '已保存语音，后台将自动转写并整理' : '已保存到记忆库');
      await openProfileView(activeTab);
    } catch (e) {
      errEl.textContent = e.message;
    }
  };
  modal.showModal();
}

function openStatementModal(defaults = {}) {
  const modal = $('#modal');
  modal.className = 'dialog';
  const isOverride = Boolean(defaults.supersedes);
  modal.innerHTML = `<form autocomplete="off">
    <header><h2 id="modalTitle">${isOverride ? '改写并推翻旧结论' : '声明我的原则 / 目标 / 模式'}</h2><button type="button" class="icon close" aria-label="关闭">${ico('X')}</button></header>
    <div class="fields">
      <div class="pair">
        <label>类型<select name="type">
          <option value="principle" ${defaults.type === 'principle' || !defaults.type ? 'selected' : ''}>长期原则 / 底线 (principle)</option>
          <option value="goal" ${defaults.type === 'goal' ? 'selected' : ''}>阶段目标 (goal)</option>
          <option value="preference" ${defaults.type === 'preference' ? 'selected' : ''}>个人偏好 (preference)</option>
          <option value="pattern" ${defaults.type === 'pattern' ? 'selected' : ''}>已知行为模式/偏误 (pattern)</option>
          <option value="fact" ${defaults.type === 'fact' ? 'selected' : ''}>背景事实 (fact)</option>
        </select></label>
        <label>所属空间<select name="space">
          <option value="personal" selected>个人 (personal)</option>
          <option value="work">工作 (work)</option>
          <option value="casual">闲聊 (casual)</option>
          <option value="vault">私密 (vault · 仅授权端可见)</option>
        </select></label>
      </div>
      <label>主题<input name="topic" required maxlength="80" value="${esc(defaults.topic || '')}" placeholder="例如：投资杠杆底线 / 2027 职业重心"></label>
      <label>清晰陈述<textarea name="statement" rows="4" required maxlength="500" placeholder="写下你确认的原则、目标或要推翻旧惯性的新声明"></textarea></label>
      <label class="check"><input type="checkbox" name="locked" checked>锁定（后台整理永不自动覆盖）</label>
      ${isOverride ? `<p class="help">将替代旧条目 <code>${esc(defaults.supersedes)}</code>，旧条目会保留在历史演变时间线中。</p>` : ''}
      <p role="alert" id="stmt-err"></p>
    </div>
    <footer><button type="button" class="btn close">取消</button><button type="submit" class="btn primary">保存声明</button></footer>
  </form>`;
  modal.querySelectorAll('.close').forEach((b) => (b.onclick = () => modal.close()));
  modal.querySelector('form').onsubmit = async (ev) => {
    ev.preventDefault();
    const f = ev.target;
    const errEl = modal.querySelector('#stmt-err');
    errEl.textContent = '';
    try {
      await api('profile/statement', 'POST', {
        type: f.type.value,
        space: f.space.value,
        topic: f.topic.value.trim(),
        statement: f.statement.value.trim(),
        locked: f.locked.checked,
        supersedes: defaults.supersedes || '',
      });
      modal.close();
      notify(isOverride ? '已更新并推翻旧条目' : '已写入自我档案并锁定');
      await openProfileView('constitution');
    } catch (e) {
      errEl.textContent = e.message;
    }
  };
  modal.showModal();
}

function openDecisionReviewModal(item) {
  const modal = $('#modal');
  const r = item.review || {};
  modal.className = 'dialog';
  modal.innerHTML = `<form autocomplete="off">
    <header><h2 id="modalTitle">决策复盘 · ${esc(item.insight.topic)}</h2><button type="button" class="icon close" aria-label="关闭">${ico('X')}</button></header>
    <div class="fields">
      <p class="help"><b>原决策：</b>${esc(item.insight.statement)}</p>
      <div class="pair">
        <label>结果状态<select name="outcome_status">
          ${Object.entries(OUTCOME_LABELS)
            .map(([k, label]) => `<option value="${k}" ${(r.outcome_status || 'pending') === k ? 'selected' : ''}>${label}</option>`)
            .join('')}
        </select></label>
        <label>复盘日期<input type="date" name="review_at" value="${esc(r.review_at || '')}"></label>
      </div>
      <label>当时依赖的关键假设（每行一条）<textarea name="assumptions" rows="2">${esc((r.assumptions || []).join('\n'))}</textarea></label>
      <label>当时预期结果<input name="expected_outcome" maxlength="400" value="${esc(r.expected_outcome || '')}"></label>
      <label>实际发生的结果<textarea name="actual_outcome" rows="3" maxlength="500" placeholder="后来真实发生了什么？">${esc(r.actual_outcome || '')}</textarea></label>
      <label>提炼教训<textarea name="lesson" rows="2" maxlength="400" placeholder="下次遇到类似抉择时，你想提醒自己什么？">${esc(r.lesson || '')}</textarea></label>
      <label class="check"><input type="checkbox" name="promote_lesson">同时把这条教训升格为已锁定的个人原则（进入自我档案与决策简报）</label>
      <p role="alert" id="rev-err"></p>
    </div>
    <footer><button type="button" class="btn close">取消</button><button type="submit" class="btn primary">保存复盘</button></footer>
  </form>`;
  modal.querySelectorAll('.close').forEach((b) => (b.onclick = () => modal.close()));
  modal.querySelector('form').onsubmit = async (ev) => {
    ev.preventDefault();
    const f = ev.target;
    const errEl = modal.querySelector('#rev-err');
    errEl.textContent = '';
    const assumptions = f.assumptions.value
      .split('\n')
      .map((s) => s.trim())
      .filter(Boolean);
    try {
      await api('decisions/' + encodeURIComponent(item.insight.id) + '/review', 'POST', {
        outcome_status: f.outcome_status.value,
        review_at: f.review_at.value,
        assumptions,
        expected_outcome: f.expected_outcome.value.trim(),
        actual_outcome: f.actual_outcome.value.trim(),
        lesson: f.lesson.value.trim(),
        promote_lesson: f.promote_lesson.checked,
        promote_type: 'principle',
      });
      modal.close();
      notify('已保存决策复盘');
      await openProfileView('decisions');
    } catch (e) {
      errEl.textContent = e.message;
    }
  };
  modal.showModal();
}

function bindProfileEvents(reader) {
  reader.querySelectorAll('[data-profile-tab]').forEach((b) => {
    b.onclick = () => {
      activeTab = b.dataset.profileTab;
      renderProfile(reader);
    };
  });
  reader.querySelectorAll('[data-profile-space]').forEach((b) => {
    b.onclick = () => {
      activeSpace = b.dataset.profileSpace;
      openProfileView(activeTab);
    };
  });
  reader.querySelectorAll('[data-decision-filter]').forEach((b) => {
    b.onclick = () => {
      activeDecisionFilter = b.dataset.decisionFilter;
      renderProfile(reader);
    };
  });
  reader.querySelectorAll('[data-profile-op="quick-capture"]').forEach((b) => {
    b.onclick = () => openQuickCaptureModal();
  });
  reader.querySelectorAll('[data-profile-op="new-statement"]').forEach((b) => {
    b.onclick = () => openStatementModal();
  });
  reader.querySelectorAll('[data-profile-override]').forEach((b) => {
    b.onclick = () =>
      openStatementModal({
        supersedes: b.dataset.profileOverride,
        type: b.dataset.type,
        topic: b.dataset.topic,
      });
  });
  reader.querySelectorAll('[data-profile-review]').forEach((b) => {
    b.onclick = async () => {
      const id = b.dataset.profileReview;
      const dec = b.dataset.decision;
      try {
        if (dec === 'confirm-lock') {
          await api('insights/' + encodeURIComponent(id) + '/review', 'POST', { decision: 'confirm', locked: true });
          notify('已认同并锁定为个人原则');
        } else {
          await api('insights/' + encodeURIComponent(id) + '/review', 'POST', { decision: dec });
          notify('已更新状态');
        }
        await openProfileView(activeTab);
      } catch (e) {
        notify(e.message);
      }
    };
  });
  reader.querySelectorAll('[data-decision-review]').forEach((b) => {
    b.onclick = () => {
      const item = (cachedProfile?.decisions || []).find((d) => d.insight.id === b.dataset.decisionReview);
      if (item) openDecisionReviewModal(item);
    };
  });
  reader.querySelectorAll('[data-profile-open]').forEach((b) => {
    b.onclick = () => {
      st.profileView = false;
      document.body.classList.remove('profile-mode');
      location.hash = '#' + b.dataset.profileOpen + '/' + (b.dataset.seq || 0);
    };
  });
  const briefForm = reader.querySelector('#brief-form');
  if (briefForm) {
    briefForm.onsubmit = async (ev) => {
      ev.preventDefault();
      const q = briefForm.question.value.trim();
      const spaces = [...briefForm.querySelectorAll('input[name="sp"]:checked')].map((el) => el.value);
      try {
        lastBrief = await api('decision/brief', 'POST', { question: q, spaces });
        renderProfile(reader);
      } catch (e) {
        notify(e.message);
      }
    };
  }
  const copyBrief = reader.querySelector('#copy-brief-btn');
  if (copyBrief && lastBrief?.prompt_text) {
    copyBrief.onclick = () => copyText(lastBrief.prompt_text, '已复制决策简报（含魔鬼代言人框架），可直接粘贴给外部 AI');
  }
  const classifyBtn = reader.querySelector('#classify-spaces-btn');
  if (classifyBtn) {
    classifyBtn.onclick = async () => {
      classifyBtn.disabled = true;
      const out = reader.querySelector('#classify-status');
      try {
        const res = await api('spaces/classify', 'POST', { limit: 200 });
        if (out) out.textContent = `已将 ${res.queued || 0} 条待分类记忆排入整理队列，等待本机/服务器 CLI 或模型自动归类。`;
        notify(`已排入 ${res.queued || 0} 条空间分类任务`);
      } catch (e) {
        if (out) out.textContent = e.message;
      } finally {
        classifyBtn.disabled = false;
      }
    };
  }
  reader.querySelectorAll('.space-proj-row').forEach((row) => {
    const btn = row.querySelector('.space-proj-save');
    if (!btn) return;
    btn.onclick = async () => {
      const project = row.dataset.spaceProj;
      const space = row.querySelector('.space-proj-select').value;
      const noExternal = row.querySelector('.space-proj-noext').checked;
      btn.disabled = true;
      try {
        await api('projects/space', 'PUT', { project, space, no_external: noExternal });
        notify(`已保存项目「${project}」的空间配置`);
        await openProfileView('spaces');
      } catch (e) {
        notify(e.message);
      } finally {
        btn.disabled = false;
      }
    };
  });
}
