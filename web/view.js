import { ordered, selectedSources, channelName } from './library.js';
import { cards } from './knowledge.js';
import { cleanReferences, renderProse } from './markdown.js';
export const $ = (selector) => document.querySelector(selector);
export function esc(value) {
  return String(value ?? '').replace(
    /[&<>"']/g,
    (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c],
  );
}
export const ico = (name, size = 18) =>
  `<svg class="glyph" aria-hidden="true" width="${size}" height="${size}"><use href="/icons.svg#${name}"></use></svg>`;
export const action = (name, icon, label, attrs = '') =>
  `<button class="icon" data-action="${name}" title="${label}" aria-label="${label}" ${attrs}>${ico(icon)}</button>`;
export const sourceIcon = (s) =>
  s === 'ChatGPT'
    ? `<svg class="gpt" viewBox="0 0 32 32" fill="none" aria-hidden="true">${[0, 60, 120, 180, 240, 300].map((a) => `<path d="M16 18.5 9.1 14.5V8.6a7.4 7.4 0 0 1 13.7-2.3" transform="rotate(${a} 16 16)" stroke="currentColor" stroke-width="1.95" stroke-linejoin="round"/>`).join('')}</svg>`
    : ico(
        { Codex: 'Boxes', Gemini: 'Sparkles', DeepSeek: 'Brain', Antigravity: 'Zap' }[s] || 'NotebookPen',
        16,
      );
const pages = { all: '全部记忆', favorites: '我的收藏', archive: '归档' };
export const initial = () => ({
  q: '',
  view: 'all',
  source: '',
  channel: '',
  tag: '',
  project: '',
  sort: 'newest',
  mode: '',
});
export const st = {
  filter: initial(),
  facets: null,
  hits: [],
  doc: null,
  topics: null,
  discussions: [],
  projectTab: 'current',
  active: '',
  seq: 0,
  mode: 'browse',
  rerank: '',
  total: 0,
};
let noticeTimer;
export async function api(path, method = 'GET', data, signal) {
  const file = data instanceof Blob;
  const r = await fetch('/api/' + path, {
    method,
    signal,
    headers:
      data && !(data instanceof FormData)
        ? { 'Content-Type': file ? 'application/octet-stream' : 'application/json' }
        : {},
    body: file || data instanceof FormData ? data : JSON.stringify(data),
  });
  const payload = await r.json();
  if (!r.ok) throw Error(payload.error || '操作失败');
  return payload;
}
export function notify(text) {
  clearTimeout(noticeTimer);
  $('#notice').textContent = text;
  $('#notice').hidden = false;
  noticeTimer = setTimeout(() => ($('#notice').hidden = true), 3400);
}
export async function copyText(text) {
  await navigator.clipboard.writeText(text);
  notify('已复制到剪贴板');
}
export const shortDate = (s, format) => {
  if (!s) return '';
  if (/^\d{4}-\d\d-\d\d$/.test(s)) {
    const [year, month, day] = s.split('-').map(Number);
    return `${year}年${month}月${day}日`;
  }
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return '';
  if (format === 'time')
    return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
  const yr = format === 'long' || d.getFullYear() !== new Date().getFullYear() ? d.getFullYear() + '年' : '';
  return yr + (d.getMonth() + 1) + '月' + d.getDate() + '日';
};
function highlight(text) {
  const q = st.filter.q.trim();
  if (!q) return esc(text);
  const pattern = q.replace(/[.*+?^{}$()|[\]\\]/g, '\\$&');
  return text
    .split(new RegExp('(' + pattern + ')', 'ig'))
    .map((part, i) => (i % 2 ? `<mark>${esc(part)}</mark>` : esc(part)))
    .join('');
}
function colorFor(key) {
  let n = 0;
  for (const c of key) n = (n * 31 + c.charCodeAt(0)) % 997;
  return 'tone' + (n % 6);
}
const precise = (s) =>
  !s ? '未知' : shortDate(s, 'long') + (s.length > 10 ? ' ' + shortDate(s, 'time') : '');
const writtenBy = (m) =>
  [m.writer && m.writer !== m.source ? m.writer : '', channelName(m.channel)].filter(Boolean).join(' · ');
function timeline(m) {
  const origin = {
    manual: '手动校正',
    message: '首条带时间的消息',
    source: '来源元数据',
    'codex-log': 'Codex 会话日志',
    'chatgpt-history': 'ChatGPT 历史记录',
    'antigravity-transcript': 'Antigravity 会话日志',
  }[m.time_source];
  return `<details class="trace"><summary>${m.channel ? esc(writtenBy(m)) : '保存详情'} ${ico('ChevronDown', 13)}</summary>
  <dl>${[
    ['原始来源', m.source],
    ['写入方式', channelName(m.channel)],
    ['写入客户端', m.writer],
    ['原始时间', precise(m.at)],
    ['时间依据', origin],
    ['来源更新', m.updated_at && m.updated_at !== m.at && precise(m.updated_at)],
    ['首次入库', precise(m.first_saved || m.saved)],
    ['最近保存', m.first_saved !== m.saved && precise(m.saved)],
  ]
    .filter(([, v]) => v)
    .map(([k, v]) => `<div><dt>${k}</dt><dd>${esc(v)}</dd></div>`)
    .join('')}</dl></details>`;
}
export function drawNav() {
  const f = st.facets,
    v = st.filter;
  if (!f) return;
  const nav = (key, label, icon, count, active, extra = '', tone = '') =>
    `<button class="nav-item ${active ? 'active' : ''}" data-action="${key}" ${extra} ${active ? 'aria-current="page"' : ''}>
   <span class="${tone}">${ico(icon, 18)}</span><span class="clip">${esc(label)}</span><small>${count}</small></button>`;
  const group = (label, inside, link = '') =>
    `<div class="group"><div class="caption"><span>${label}</span>${link}</div>${inside}</div>`;
  const projects = ordered(f.projects)
    .map(([key, n]) =>
      nav(
        'project',
        key,
        'Folder',
        n,
        v.project === key,
        `data-key="${esc(key)}"`,
        'folder ' + colorFor(key),
      ),
    )
    .join('');
  const facets = st.options || f,
    selected = selectedSources();
  const platforms = ordered(facets.sources);
  for (const k of selected) if (!platforms.some(([src]) => k === src)) platforms.push([k, 0]);
  const labels = ordered(facets.tags),
    top = labels.slice(0, 5);
  if (v.tag && !top.some(([key]) => key === v.tag)) top.splice(4, 1, [v.tag, facets.tags[v.tag] || 0]);
  const tags = top
    .map(
      ([key, n]) =>
        `<button data-action="tag" title="${esc(key)} · ${n} 条" aria-pressed="${v.tag === key}" class="tag ${v.tag === key ? 'selected' : ''}" data-key="${esc(key)}"><span>#</span><b class="clip">${esc(key)}</b></button>`,
    )
    .join('');
  const sources = platforms
    .map(
      ([
        key,
        n,
      ]) => `<button class="source-filter" data-action="source" data-key="${esc(key)}" aria-pressed="${selected.includes(key)}">
    ${sourceIcon(key)}<span class="clip">${esc(key)}</span><small>${n}</small>${selected.includes(key) ? ico('Check', 14) : ''}</button>`,
    )
    .join('');
  $('#groups').innerHTML =
    Object.entries(pages)
      .map(([k, name], i) =>
        nav(
          'page',
          name,
          ['Layers', 'Star', 'Archive'][i],
          f[k === 'archive' ? 'archived' : k],
          v.view === k && !v.project && !v.tag && !v.source && !v.channel,
          `data-key="${k}"`,
        ),
      )
      .join('') +
    nav('library', '结构化记忆', 'BookMarked', f.insights || 0, false) +
    (projects || f.archived
      ? group('项目', projects, '<button data-action="projects" aria-label="项目管理">管理</button>')
      : '') +
    (sources
      ? group(
          '记忆来源',
          `<div class="source-list">${sources}</div>`,
          selected.length ? '<button data-action="reset-source">清空</button>' : '<small>可多选</small>',
        )
      : '') +
    (tags
      ? group(
          labels.length > 5 ? '常用标签' : '标签',
          `<div class="tag-list">${tags}</div>`,
          labels.length > 5
            ? `<button data-action="tags">全部 ${labels.length} ${ico('ChevronRight', 12)}</button>`
            : '',
        )
      : '');
  drawStatus();
}
export function drawStatus() {
  const f = st.facets;
  const label = !f.model
    ? '全文检索'
    : f.parts > f.ready
      ? f.online
        ? '正在建立索引'
        : '等待向量模型'
      : f.parts
        ? '向量索引就绪'
        : '等待导入';
  $('#status').innerHTML =
    `<button data-action="status" id="dbinfo"><span class="dbicon">${ico('Database', 19)}</span><span><b>记忆库设置</b><small>${label}</small></span>${ico('Settings2', 17)}</button>`;
}
export function projectScope(f = st.filter) {
  return f.project && f.view === 'all' && !f.q && !f.source && !f.tag && !f.channel;
}
export function drawList() {
  const f = st.filter;
  const overview = $('.project-home');
  overview.hidden = !projectScope(f) || !st.total;
  overview.setAttribute('aria-current', String(st.topics !== null));
  $('#heading').textContent = f.q ? '搜索结果' : f.project || (f.tag ? '# ' + f.tag : pages[f.view]);
  $('#counter').textContent = st.total;
  $('#apply-nav').textContent = '查看 ' + st.total + ' 条记忆';
  $('[data-action=order]').hidden = Boolean(f.q);
  $('[data-action=filters]').classList.toggle('tinted', Boolean(f.source || f.channel || f.mode));
  const ranking = st.rerank === 'applied' ? ' · 本地重排' : st.rerank ? ' · 已回退' : '';
  $('#choices').innerHTML =
    (f.q ? `<span class="hint">${st.mode === 'hybrid' ? '混合检索' + ranking : '关键词检索'}</span>` : '') +
    ['project', 'tag', 'channel']
      .filter((k) => f[k] && (f.q || k === 'channel' || (k === 'tag' && f.project)))
      .map(
        (k) =>
          `<button data-action="removefilter" data-key="${k}">${esc(k === 'channel' ? channelName(f[k]) : f[k])} ${ico('X', 13)}</button>`,
      )
      .join('') +
    selectedSources()
      .map(
        (k) =>
          `<button data-action="removefilter" data-key="source" data-source="${esc(k)}">${esc(k)} ${ico('X', 13)}</button>`,
      )
      .join('');
  $('#entries').innerHTML =
    st.hits
      .map(
        (
          h,
        ) => `<button data-action="open" data-id="${h.id}" class="entry ${h.id === st.active ? 'selected' : ''}" aria-current="${h.id === st.active}">
    <span class="meta">${sourceIcon(h.source)} ${esc(h.source)} ${h.favorite ? `<span class="gold">${ico('Star', 13)}</span>` : ''}<time title="${esc('原始时间 ' + precise(h.at) + ' · 保存于 ' + precise(h.saved))}">${!f.q && f.sort === 'saved' ? '保存于 ' + shortDate(h.saved) : h.at ? shortDate(h.at) : '时间未知'}</time></span>
    <strong class="clip">${highlight(cleanReferences(h.title, true))}</strong>
    <span class="clip extract">${highlight(cleanReferences(h.preview, true).replace(/\*\*|#{1,6}\s|\s---\s/g, ' '))}</span>
    <span class="foot"><i class="${colorFor(h.project)}"></i><span class="clip">${esc(h.project)}</span>${h.match ? `<small>${{ insight: '已确认', title: '标题命中', text: '原文命中', metadata: '分类命中' }[h.field] || { structured: '已确认', context: '用户原话', semantic: '语义匹配', keyword: '关键词匹配', hybrid: '混合匹配' }[h.match]}</small>` : ''}</span>
  </button>`,
      )
      .join('') +
    (st.hits.length < st.total ? `<button class="btn more" data-action="more">加载更多</button>` : '');
  if (!st.total) {
    const empty = st.facets && !st.facets.all && !st.facets.archived;
    $('#entries').innerHTML =
      `<div class="nothing">${ico(empty ? 'BookOpen' : 'Search', 30)}<b>${empty ? '记忆库还是空的' : '没有找到相关记忆'}</b>
    <p>${empty ? '导入 ChatGPT 对话，或直接保存一段原文。' : '试试其他关键词，或返回全部记忆。'}</p>
    <button class="btn" data-action="${empty ? 'import' : 'page'}" data-key="all">${empty ? '导入对话' : '全部记忆'}</button></div>`;
  }
}
export function placeholder() {
  $('#reader').innerHTML = `<div class="welcome"><div class="paper">${ico('TextQuote', 42)}</div>
 <h2>${st.facets?.all ? '选择一条记忆' : '让原文随时可查'}</h2>
 <p>${st.facets?.all ? '在左侧选择结果，查看上下文与来源。' : '把散落在不同对话中的想法收在一起，<br>从项目、标签或一句记得的话开始找。'}</p>
 <button class="btn primary" data-action="save">${ico('Plus')} 保存记忆</button></div>`;
}
function provenance(m) {
  const sources = m.origins || [],
    versions = m.versions || [];
  if (sources.length < 2 && !versions.length) return '';
  return `<details class="source-details"><summary>${ico('Files', 16)}${sources.length} 个来源 · ${versions.length} 个其他版本 ${ico('ChevronDown', 14)}</summary>
 ${sources.map((o) => `<button data-action="origin" data-id="${esc(o.id)}">${sourceIcon(o.source)}${esc(o.source)} · ${esc(writtenBy(o))}<span class="clip">${esc(o.project)} / ${esc(o.file || o.title)}</span><small>${m.id === o.id ? '当前来源' : '查看原文'}</small></button>`).join('')}
 ${versions.map((v, i) => `<button data-action="version" data-index="${i}">${ico('Clock', 16)}${v.conflict ? '待核对' : '历史版本'}<span class="clip">${esc(v.title)}</span><small>${shortDate(v.revised || v.saved, 'long')}</small></button>`).join('')}</details>`;
}
function attachment(m) {
  const file = m.attachment;
  if (!file) return '';
  const src = '/api/attachments/' + m.id;
  let media = '';
  if (file.mime.startsWith('image/')) media = `<img loading="lazy" src="${src}" alt="${esc(file.name)}">`;
  if (file.mime.startsWith('audio/')) media = `<audio preload="metadata" controls src="${src}"></audio>`;
  return `<div class="file-preview">${media}<a download href="${src}?download=1">${ico('Download', 15)}${esc(file.name)} · ${Math.max(1, Math.ceil(file.bytes / 1024))} KB</a></div>`;
}
export function drawDoc(focus = false) {
  const m = st.doc;
  if (!m) {
    placeholder();
    return;
  }
  const full = m.messages[0]?.role !== 'excerpt',
    external = m.url && !m.url.includes('/c/sample-');
  const crumb = m.archived
    ? `<span class="clip">${esc(m.project)}</span>`
    : `<button class="clip project-crumb" data-action="overview" title="查看项目概览" aria-label="查看${esc(m.project)}的项目概览">${esc(m.project)}</button>`;
  const meta = `<span>${sourceIcon(m.source)} ${esc(m.source)}</span><i></i><span>${m.at ? precise(m.at) : '来源时间未知'}</span><i></i><span>${full ? m.count + ' 条消息' : '保存片段'}</span><i></i>${timeline(m)}`;
  $('#reader').innerHTML = `<div class="readbar">
  <button class="icon back" data-action="back" aria-label="返回列表">${ico('ArrowLeft')}</button>
  <span class="crumb">${ico(m.archived ? 'Archive' : 'Folder', 16)}${crumb} ${ico('ChevronRight', 14)} ${esc(m.kind)}</span>
  <span class="flex"></span>
  ${action('format', st.raw ? 'BookOpen' : 'FileText', st.raw ? '阅读模式' : '显示原文')}
  ${action('favorite', 'Star', m.favorite ? '取消收藏' : '收藏', m.favorite ? 'aria-pressed="true"' : 'aria-pressed="false"')}
  ${action('copy', 'Copy', '复制全部原文')}
  ${action('manage', 'Ellipsis', '更多操作')}
 </div>
 <article>
  <h2>${highlight(cleanReferences(m.title, true))}</h2>
  <div class="facts">${meta}${m.file ? '<span>' + esc(m.file) + '</span>' : ''}${external ? `<a href="${esc(m.url)}" target="_blank" rel="noopener noreferrer">原始链接 ${ico('ExternalLink', 13)}</a>` : ''}</div>
  <div class="labels">${m.tags.map((t) => `<button class="tag" data-action="tag" data-key="${esc(t)}"><span>#</span>${esc(t)}</button>`).join('')}<button data-action="edit" class="tag edit-tag" aria-label="编辑标题、项目与标签" title="编辑标题、项目与标签">${ico('Plus', 14)}${m.tags.length ? '' : '添加标签'}</button></div>
  ${provenance(m)}
  ${attachment(m)}
  ${m.insights?.length ? `<details class="insight-stack" open><summary>${ico('BookMarked', 16)}结构化记忆 · ${m.insights.length}</summary>${cards(m.insights, true)}</details>` : ''}
  ${m.summary ? `<details class="digest" open><summary>${ico('Sparkles', 16)} 提炼要点 · 模型生成</summary><div class="rich">${renderProse(m.summary, esc, 0, false)}</div></details>` : ''}
  <div class="thread">${m.messages
    .map((msg, i) => {
      const user = msg.role === 'user',
        name = user ? '我' : msg.role === 'assistant' ? m.source : '原文';
      return `<section id="msg-${i}" class="message ${st.seq === i && focus ? 'current' : ''}">
      <div class="by"><span class="avatar ${user ? 'me' : ''}">${user ? ico('UserRound', 16) : sourceIcon(m.source)}</span>
       <b>${esc(name)}</b><time title="${esc(precise(msg.at))}">${msg.at && shortDate(msg.at, 'long') !== shortDate(m.at, 'long') ? precise(msg.at) : shortDate(msg.at, 'time')}</time><span class="flex"></span>
       ${m.archived ? '' : action('remember', 'Bookmark', '从原文记录记忆', `data-index="${i}"`)}
       ${action('message', 'Copy', '复制这条原文', `data-index="${i}"`)}
       ${action('anchor', 'Link2', '复制定位链接', `data-index="${i}"`)}</div>
      <div class="prose ${st.raw ? 'plain' : 'rich'}">${renderProse(msg.text, highlight, st.seq === i && focus ? st.offset : 0, st.raw)}</div>
     </section>`;
    })
    .join('')}</div>
 </article>`;
  $('#reader').scrollTop = 0;
  if (focus)
    requestAnimationFrame(() => {
      const el = $('#passage mark') || $('#msg-' + st.seq + ' mark') || $('#passage') || $('#msg-' + st.seq);
      if (el)
        el.scrollIntoView({
          block: el.getBoundingClientRect().height > $('#reader').clientHeight * 0.65 ? 'start' : 'center',
        });
    });
}
