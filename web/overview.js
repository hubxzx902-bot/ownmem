import { titles } from './knowledge.js';
import { ordered } from './library.js';
import { $, copyText, esc, ico, shortDate, sourceIcon, st } from './view.js';

const sections = {
  current: '已确认',
  inferred: '自动整理',
  profile: '偏好与目标',
  discussions: '相关讨论',
  pending: '待核对',
  history: '历史变更',
};
const reasons = { topic: '同一主题', tag: '共同标签', title: '标题相关', semantic: '内容相近' };

function discussionBlock(group) {
  const more = group.count > group.references.length;
  const label = more
    ? `共 ${group.count} 条，显示最近保存的 ${group.references.length} 条`
    : `${group.count} 条记忆`;
  return `<section class="topic-block discussion-block">
    <div class="discussion-meta"><span>${reasons[group.reason]}</span>${label}</div>
    <h3>${esc(group.name)}</h3>
    ${group.references
      .map(
        (r) => `<a href="#${esc(r.id)}/${r.seq}" title="${esc(r.title)}">
      ${sourceIcon(r.source)}<span>${esc(r.title)}</span>
      <small>${esc(r.source)} · ${shortDate(r.at) || '时间未知'}</small>${ico('ChevronRight', 15)}
    </a>`,
      )
      .join('')}
  </section>`;
}

function statements(items) {
  // Same words can be backed by several independent conversations.
  const groups = new Map();
  for (const item of items) {
    const key = JSON.stringify([item.type, item.statement, item.scope]);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(item);
  }
  return groups.values();
}

function evidence(item) {
  const at = shortDate(item.message_at || item.conversation_at, 'long');
  const where =
    item.start_seq === item.end_seq
      ? `第 ${item.end_seq + 1} 条消息`
      : `第 ${item.start_seq + 1}–${item.end_seq + 1} 条消息`;
  return `<a class="evidence-link" href="#${esc(item.memory)}/${item.end_seq}" title="${esc(item.title)} · ${where}">
    ${sourceIcon(item.source)}<span>${esc(item.source)}</span><span class="clip">${esc(item.title)}</span>
    <span>${at || '时间未知'}</span>${ico('ArrowRight', 14)}</a>`;
}

function statement(items, pending) {
  const entry = items[0];
  const locked = items.some((i) => i.locked);
  const editable =
    entry.status === 'confirmed' &&
    !locked &&
    items.length === 1 &&
    ['decision', 'preference', 'goal'].includes(entry.type);
  const review = pending
    ? `<div class="review-buttons">
    <button data-action="review" data-id="${esc(entry.id)}" data-review="confirm">核对并确认</button>
    <button data-action="review" data-id="${esc(entry.id)}" data-review="reject">否定</button>
    </div>`
    : '';
  return `<div class="topic-item">
    <p><span class="topic-type">${titles[entry.type]}</span>${esc(entry.statement)}</p>
    ${locked ? '<small>已锁定</small>' : ''}
    ${entry.status === 'superseded' ? '<small>已被替代</small>' : ''}
    ${entry.origin === 'rule' ? '<small>从用户原话识别</small>' : ''}
    ${entry.origin === 'model' ? '<small>模型候选提取</small>' : ''}
    ${entry.origin === 'auto' ? '<small>自动整理生效</small>' : ''}
    ${entry.origin === 'auto_confirmed' ? '<small>多次独立印证</small>' : ''}
    ${entry.support_count > 1 ? `<small>${entry.support_count} 次印证</small>` : ''}
    ${entry.stale ? '<small>可能过时</small>' : ''}
    ${entry.scope === 'global' ? '<small>跨项目偏好</small>' : ''}
    <div class="topic-links">
      <div>${items.map(evidence).join('')}</div>
      ${editable ? `<button data-action="revise" data-id="${esc(entry.id)}" aria-label="更新${esc(entry.topic)}">${ico('Pencil', 14)}更新${titles[entry.type]}</button>` : ''}
    </div>${review}
  </div>`;
}

function profileTopics() {
  return st.topics.flatMap((topic) => {
    const current = (topic.current || []).filter(
      (item) => item.type === 'preference' || item.type === 'goal',
    );
    if (!current.length) return [];
    // A goal and a decision can share a title. Only walk explicit replacements.
    const history = [];
    const versions = new Map((topic.history || []).map((item) => [item.id, item]));
    for (const item of current) {
      let prior = versions.get(item.supersedes);
      while (prior && prior.type === item.type && prior.scope === item.scope) {
        history.push(prior);
        versions.delete(prior.id);
        prior = versions.get(prior.supersedes);
      }
    }
    return [{ name: topic.name, current, history }];
  });
}

function topicBlock(topic, tab) {
  const items = topic[tab];
  if (!items?.length) return '';
  const previous = topic.history || [];
  const changes =
    tab === 'current' && previous.length
      ? `<details class="topic-changes"><summary>查看历史变更（${previous.length}）</summary>
       ${previous.map((x) => statement([x])).join('')}</details>`
      : '';
  const groups = tab === 'current' ? statements(items) : items.map((item) => [item]);
  return `<section class="topic-block"><h3>${esc(topic.name)}</h3>
    ${Array.from(groups, (g) => statement(g, tab === 'pending' || tab === 'inferred')).join('')}${changes}</section>`;
}

function materials() {
  return `<section class="project-materials"><h3>${st.filter.sort === 'oldest' ? '早期资料' : '近期资料'}</h3>
    ${st.hits
      .slice(0, 5)
      .map(
        (h) => `<button data-action="open" data-id="${esc(h.id)}">
      ${sourceIcon(h.source)}<span class="clip">${esc(h.title)}</span>
      <small>${esc(h.source)} · ${st.filter.sort === 'saved' ? '保存于 ' + shortDate(h.saved) : shortDate(h.at) || '时间未知'}</small>
      ${ico('ChevronRight', 15)}</button>`,
      )
      .join('')}</section>`;
}

export function copyOverview() {
  const profile = st.projectTab === 'profile';
  const lines = [st.filter.project + (profile ? ' · 偏好与目标' : ' · 已确认的项目记忆')];
  for (const topic of profile ? profileTopics() : st.topics) {
    for (const group of statements(topic.current || [])) {
      lines.push('', `【${topic.name}】${group[0].statement}`);
      for (const x of group)
        lines.push(`${x.source} · ${x.title}  ${location.origin}/#${x.memory}/${x.end_seq}`);
    }
  }
  return copyText(lines.join('\n'));
}

export function drawOverview(tab = st.projectTab) {
  $('#reader').setAttribute('aria-label', '项目概览');
  const profile = profileTopics();
  const counts = { profile: profile.length, discussions: st.discussions.length };
  for (const key of ['current', 'inferred', 'pending', 'history'])
    counts[key] = st.topics.filter((t) => t[key]?.length).length;
  if (!Object.hasOwn(counts, tab) || !counts[tab]) {
    tab = counts.current
      ? 'current'
      : counts.inferred
        ? 'inferred'
        : counts.discussions
          ? 'discussions'
          : counts.pending
            ? 'pending'
            : 'current';
  }
  st.projectTab = tab;
  const tabs = Object.entries(sections)
    .filter(([k]) => counts[k])
    .map(
      ([k, label]) =>
        `<button data-action="project-tab" data-key="${k}" aria-pressed="${k === tab}">${label} <span>${counts[k]}</span></button>`,
    )
    .join('');
  const tags = ordered(st.options?.tags || {})
    .slice(0, 6)
    .map(
      ([tag]) =>
        `<button class="tag" data-action="tag" data-key="${esc(tag)}"><span>#</span>${esc(tag)}</button>`,
    )
    .join('');
  const sources = Object.keys(st.options?.sources || {}).length;
  const content =
    tab === 'discussions'
      ? st.discussions.map(discussionBlock).join('')
      : (tab === 'profile' ? profile : st.topics)
          .map((t) => topicBlock(t, tab === 'profile' ? 'current' : tab))
          .join('');
  const hint = {
    inferred: '由后台自动整理并已参与软召回，可一键确认为正式结论、否定或在设置中撤销。',
    discussions: `根据${st.total > 200 ? '最近保存的 200 条' : '项目内的'}记忆自动归类，仅供查找原文。`,
    pending: '这些内容尚未确认（或与已锁定结论冲突），请先核对原文。',
    history: '以下记录已被替代，仅供回顾。',
    profile: '这里只显示本项目已确认的偏好与目标。展开历史变更，可回看每次更新的依据。',
  }[tab];
  $('#reader').innerHTML = `<div class="readbar">
    <button class="icon back" data-action="back" aria-label="返回列表">${ico('ArrowLeft')}</button>
    <span class="crumb">${ico('BookOpen', 16)} 项目概览</span><span class="flex"></span>
    ${counts.current ? `<button class="btn copy-overview" data-action="copy-overview" title="仅复制已确认的内容和原文链接">${ico('Copy', 15)}${tab === 'profile' ? '复制偏好与目标' : '复制概览'}</button>` : ''}
  </div>
  <article class="project-summary">
    <h2>${esc(st.filter.project)}</h2>
    <div class="facts"><span>${st.total} 条记忆</span><i></i>${sources} 个来源<i></i>${counts.current} 个已确认主题</div>
    ${tags ? `<div class="labels">${tags}</div>` : ''}
    ${tabs ? `<div class="overview-tabs" role="group" aria-label="按主题状态查看">${tabs}</div>` : ''}
    ${hint ? `<p class="overview-hint">${hint}</p>` : ''}
    ${
      content ||
      `<div class="overview-empty"><strong>还没有已确认的结论</strong>
      <p>打开一条记忆，点击消息旁的书签记录决定、目标或偏好。</p></div>`
    }
    ${tab === 'current' || (!counts.current && tab === 'discussions') ? materials() : ''}
  </article>`;
  $('#reader').scrollTop = 0;
}
