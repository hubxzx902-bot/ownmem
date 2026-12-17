import { tagPicker, projects, selectedSources } from './library.js';
import { createInsight, reviewFact, reviseFact, library } from './knowledge.js';
import { drawOverview, copyOverview } from './overview.js';
import { loadEntities, handleEntityAction } from './entities.js';
import { openProfileView } from './profile.js';
import {
  $,
  api,
  copyText,
  copyTextAsync,
  drawDoc,
  drawHandoffs,
  drawList,
  drawNav,
  drawStatus,
  drawSyncStrip,
  esc,
  formatHandoffBlock,
  ico,
  initial,
  notify,
  placeholder,
  projectScope,
  st,
} from './view.js';
import { showDialog } from './dialogs.js';
import { quickCopy, connectionDialog, isMemoryPaste } from './connect.js';

document.querySelectorAll('[data-icon]').forEach((el) => (el.innerHTML = ico(el.dataset.icon)));
if (/win|linux/i.test(navigator.platform || navigator.userAgent) && !/mac|iphone|ipad/i.test(navigator.userAgent)) {
  const kbd = $('.search kbd');
  if (kbd) kbd.textContent = 'Ctrl K';
}
let timer,
  searchNo = 0,
  readNo = 0,
  controller;
function closeEntryMenu() {
  const pop = $('#entry-popover');
  if (!pop || pop.hidden) {
    st.menuId = '';
    return;
  }
  pop.hidden = true;
  pop.replaceChildren();
  st.menuId = '';
  document.querySelectorAll('.entry.menu-open').forEach((el) => {
    el.classList.remove('menu-open');
    const b = el.querySelector('[data-action="entry-menu"]');
    if (b) b.setAttribute('aria-expanded', 'false');
  });
}
function openEntryMenu(id, anchor) {
  const pop = $('#entry-popover');
  if (!pop) return;
  if (st.menuId === id && !pop.hidden) {
    closeEntryMenu();
    return;
  }
  const h = st.hits.find((x) => x.id === id);
  if (!h) return;
  closeEntryMenu();
  st.menuId = id;
  const item = (op, icon, label, danger = false) =>
    `<button type="button" role="menuitem" class="popover-item${danger ? ' danger' : ''}" data-action="entry-op" data-op="${op}" data-id="${esc(id)}">${ico(icon, 15)}<span>${label}</span></button>`;
  pop.innerHTML =
    item('resume', 'MessagesSquare', '跨端续聊') +
    item('favorite', 'Star', h.favorite ? '取消收藏' : '收藏') +
    item('edit', 'Pencil', '编辑标题、项目与标签') +
    item('move', 'FolderOpen', '迁移到其他项目') +
    (!h.archived ? item('derive', 'BookMarked', '提取结构化记忆') : '') +
    (!h.archived ? item('summary', 'Sparkles', '提炼要点') : '') +
    item('link', 'Link2', '复制本地链接') +
    '<div class="popover-sep" role="separator"></div>' +
    item('archive', h.archived ? 'ArchiveRestore' : 'Archive', h.archived ? '移出归档' : '归档') +
    item('remove', 'Trash2', '删除记忆', true);
  pop.hidden = false;
  const rect = anchor.getBoundingClientRect();
  const pw = pop.offsetWidth || 184;
  const ph = pop.offsetHeight || 220;
  let left = rect.right - pw;
  if (left < 8) left = Math.max(8, rect.left);
  if (left + pw > window.innerWidth - 8) left = window.innerWidth - pw - 8;
  let top = rect.bottom + 4;
  if (top + ph > window.innerHeight - 8 && rect.top - ph - 4 >= 8) {
    top = rect.top - ph - 4;
  }
  pop.style.left = Math.round(left) + 'px';
  pop.style.top = Math.round(top) + 'px';
  const row = anchor.closest('.entry');
  if (row) row.classList.add('menu-open');
  anchor.setAttribute('aria-expanded', 'true');
}
async function quickArchiveMemory(id) {
  const h = st.hits.find((x) => x.id === id) || (st.doc?.id === id ? st.doc : null);
  if (!h) return;
  const targetArchived = !h.archived;
  await api('memories/' + encodeURIComponent(id), 'PATCH', { archived: targetArchived });
  const keepId = id === st.active ? null : st.active || null;
  await afterChange(keepId);
  notify(
    targetArchived ? '已归档，不再参与默认检索' : '已移出归档（保留不再自动归档）',
    {
      label: '撤销',
      onClick: async () => {
        await api('memories/' + encodeURIComponent(id), 'PATCH', { archived: !targetArchived });
        await afterChange(st.active || null);
        notify(targetArchived ? '已恢复到主列表' : '已重新归档');
      },
    },
  );
}
async function toggleFavoriteById(id) {
  const h = st.hits.find((x) => x.id === id);
  const current = st.doc?.id === id ? st.doc.favorite : h?.favorite;
  if (current === undefined) return;
  const next = !current;
  await api('memories/' + encodeURIComponent(id), 'PATCH', { favorite: next });
  if (st.doc?.id === id) st.doc.favorite = next;
  if (st.filter.view === 'favorites' && !next) {
    await afterChange(id === st.active ? null : st.active || null);
    return;
  }
  st.hits.filter((x) => x.id === id).forEach((x) => (x.favorite = next));
  const pos = $('#reader').scrollTop;
  await refresh();
  drawList();
  if (st.doc?.id === id) {
    drawDoc(st.focus);
    $('#reader').scrollTop = pos;
  }
  notify(next ? '已收藏' : '已取消收藏');
}
function hashTarget() {
  const parts = location.hash.slice(1).split('/');
  if (parts[0] === 'profile') {
    return { profile: true, tab: parts[1] || '' };
  }
  if (parts[0] === 'entity' && parts[1]) {
    try {
      return { entity: decodeURIComponent(parts[1]) };
    } catch {
      return {};
    }
  }
  if (parts[0] === 'project' && parts[1]) {
    try {
      return { project: decodeURIComponent(parts[1]), tab: parts[2] };
    } catch {
      return {};
    }
  }
  return { id: parts[0], seq: Number(parts[1]) || 0, offset: Number(parts[2]) || 0, focus: parts.length > 1 };
}
function resetReader() {
  st.active = '';
  st.doc = null;
  st.topics = null;
  st.discussions = [];
  $('#reader').setAttribute('aria-label', '原文阅读');
  $('.project-home').setAttribute('aria-current', 'false');
}
async function openDoc(id, seq = 0, focus = false, navigate = false, offset = 0) {
  const no = ++readNo;
  if (!id) {
    resetReader();
    placeholder();
    return;
  }
  try {
    const m = await api('memories/' + encodeURIComponent(id));
    if (no !== readNo) return;
    resetReader();
    st.doc = m;
    st.active = id;
    st.seq = seq;
    st.offset = offset;
    st.raw = false;
    st.focus = focus;
    if (navigate) {
      const url = '#' + id + (focus ? '/' + seq + (offset ? '/' + offset : '') : '');
      if (location.hash !== url) history.pushState({}, '', url);
      $('#shell').classList.add('reading');
    }
    document.querySelectorAll('.entry').forEach((el) => {
      const selected = el.dataset.id === id;
      el.classList.toggle('selected', selected);
      el.setAttribute('aria-current', String(selected));
    });
    drawDoc(focus);
  } catch (e) {
    if (no === readNo) {
      notify(e.message);
      placeholder();
      resetReader();
      clearLocation();
    }
  }
}
async function load(prefer = null, more = false, focusLink = false, revealProject = false) {
  const no = ++searchNo;
  const reader = more ? readNo : ++readNo;
  controller?.abort();
  controller = new AbortController();
  $('#collection').setAttribute('aria-busy', 'true');
  $('#apply-nav').disabled = true;
  try {
    const p = new URLSearchParams(st.filter);
    if (more) p.set('offset', st.hits.length);
    const { project, view, source, tag, channel } = st.filter;
    const scope = new URLSearchParams({ project, view, source, tag, channel }).toString();
    const showOverview = !more && !focusLink && !prefer && projectScope();
    const showHandoffs = !more && !st.filter.q && st.filter.view !== 'archive';
    const [data, options, topics, discussions, handoffData] = await Promise.all([
      api('memories?' + p, 'GET', undefined, controller.signal),
      st.optionsScope === scope ? null : api('filters?' + scope, 'GET', undefined, controller.signal),
      showOverview
        ? api(
            'projects/overview?project=' + encodeURIComponent(project),
            'GET',
            undefined,
            controller.signal,
          ).catch((err) => {
            if (err.name === 'AbortError') throw err;
            if (no === searchNo) notify('项目概览暂不可用，可以继续查看原文');
            return null;
          })
        : null,
      showOverview
        ? api(
            'projects/discussions?project=' + encodeURIComponent(project),
            'GET',
            undefined,
            controller.signal,
          ).catch((err) => {
            if (err.name === 'AbortError') throw err;
            if (no === searchNo) notify('相关讨论暂不可用，仍可查看项目结论');
            return [];
          })
        : [],
      showHandoffs
        ? api(
            'handoffs/recent?limit=3&project=' + encodeURIComponent(project || ''),
            'GET',
            undefined,
            controller.signal,
          ).catch((err) => {
            if (err.name === 'AbortError') throw err;
            return null;
          })
        : null,
    ]);
    if (no !== searchNo) return;
    if (handoffData) {
      st.handoffs = handoffData.handoffs || [];
      st.aliasSuggestions = handoffData.alias_suggestions || [];
    } else if (!more) {
      st.handoffs = [];
      st.aliasSuggestions = [];
    }
    drawHandoffs();
    if (options) {
      st.options = options;
      st.optionsScope = scope;
      drawNav();
    }
    st.hits = more ? st.hits.concat(data.hits) : data.hits;
    st.mode = data.mode;
    if (!more) st.rerank = data.rerank;
    st.total = data.total;
    if (topics && st.total && reader === readNo) {
      const wasOpen = st.topics !== null;
      const position = wasOpen ? $('#reader').scrollTop : 0;
      resetReader();
      st.topics = topics;
      st.discussions = discussions;
      drawList();
      drawOverview();
      $('#reader').scrollTop = position;
      if (revealProject || !wasOpen) $('#shell').classList.add('reading');
      if ($('#shell').classList.contains('reading')) projectLocation();
      return;
    }
    const hit = st.hits.find((it) => it.id === prefer) || st.hits[0];
    const target = hashTarget();
    const keepCurrent = prefer && prefer === st.active && !st.hits.some((it) => it.id === prefer);
    const id = focusLink ? target.id : keepCurrent ? prefer : hit?.id;
    drawList();
    if (!more && reader === readNo) {
      $('#entries').scrollTop = 0;
      await openDoc(
        id,
        focusLink ? target.seq : hit?.seq,
        focusLink ? target.focus : Boolean(st.filter.q),
        false,
        focusLink ? target.offset : hit?.offset,
      );
      if (showOverview) clearLocation();
      if (prefer) $('.entry.selected')?.scrollIntoView({ block: 'nearest' });
    }
  } catch (err) {
    if (err.name !== 'AbortError') notify(err.message);
  } finally {
    if (no === searchNo) {
      $('#collection').removeAttribute('aria-busy');
      $('#apply-nav').disabled = false;
    }
  }
}
function projectLocation() {
  const tab = st.projectTab === 'current' ? '' : '/' + st.projectTab;
  history.replaceState({}, '', '#project/' + encodeURIComponent(st.filter.project) + tab);
}
async function refresh() {
  const [facets, syncStatus] = await Promise.all([
    api('status'),
    api('sync/status').catch(() => null),
  ]);
  st.facets = facets;
  if (syncStatus) st.syncStatus = syncStatus;
  st.optionsScope = null;
  drawNav();
  drawSyncStrip();
}
async function manualRefresh(btn) {
  if (btn?.disabled) return;
  if (btn) {
    btn.disabled = true;
    btn.classList.add('spinning');
  }
  const readerScroll = $('#reader').scrollTop;
  const activeBefore = st.active;
  const inOverview = st.topics !== null;
  try {
    await refresh();
    await load(inOverview ? null : activeBefore || null, false, false, false);
    if (!inOverview && activeBefore && st.active === activeBefore) {
      $('#reader').scrollTop = readerScroll;
    }
    notify('已刷新');
  } finally {
    if (btn) {
      btn.classList.remove('spinning');
      btn.disabled = false;
    }
  }
}
function clearLocation() {
  history.replaceState({}, '', location.pathname);
  $('#shell').classList.remove('reading');
}
function toggleNav(open) {
  $('#shell').classList.toggle('show-nav', open);
  $('#shade').hidden = !open;
  $('#apply-nav').hidden = !open || !st.filter.source;
}
async function browse(filter = {}, multiple = false, tab = 'current') {
  st.entityView = false;
  st.profileView = false;
  document.body.classList.remove('profile-mode', 'entity-mode');
  st.batchMode = false;
  st.selectedIds.clear();
  closeEntryMenu();
  clearTimeout(timer);
  const keepOpen = multiple && !$('#shade').hidden;
  if (!keepOpen) toggleNav(false);
  else $('#apply-nav').hidden = false;
  // Keep an incoming project link intact while its requests are in flight,
  // including a browser reload immediately after following the link.
  const next = { ...initial(), ...filter };
  if (!projectScope(next) || hashTarget().project !== next.project) clearLocation();
  resetReader();
  st.projectTab = tab;
  $('#reader').replaceChildren();
  $('#entries').replaceChildren();
  $('#entries').scrollTop = 0;
  $('.project-home').hidden = true;
  st.filter = next;
  $('#query').value = st.filter.q;
  const { project, view, source, tag, channel } = next;
  const nextScope = new URLSearchParams({ project, view, source, tag, channel }).toString();
  drawNav(st.optionsScope === nextScope);
  await load(null, false, false, true);
}
async function afterChange(id, reset = false) {
  await refresh();
  if (reset) {
    st.filter = initial();
    $('#query').value = '';
    clearLocation();
    drawNav();
  }
  await load(id);
  if (reset && id) await openDoc(id, 0, false, true);
  if (!id && st.topics === null) clearLocation();
}
async function perform(btn) {
  const { action: a, key, id, index } = btn.dataset,
    m = st.doc;
  switch (a) {
    case 'refresh':
      return manualRefresh(btn);
    case 'quick-resume-copy': {
      if (!m?.id) return;
      try {
        await copyTextAsync(
          api(`memories/${encodeURIComponent(m.id)}/resume?turns=6`).then((bundle) => bundle.prompt || ''),
          '续聊上下文已复制，可直接粘贴到平板或其他 AI 继续聊',
        );
      } catch (err) {
        notify(err.message || '生成续聊包失败');
      }
      return;
    }
    case 'batch-toggle':
      closeEntryMenu();
      st.batchMode = !st.batchMode;
      st.selectedIds.clear();
      drawList();
      return;
    case 'batch-select-all': {
      const allChecked = st.hits.length > 0 && st.hits.every((h) => st.selectedIds.has(h.id));
      if (allChecked) st.selectedIds.clear();
      else st.hits.forEach((h) => st.selectedIds.add(h.id));
      drawList();
      return;
    }
    case 'batch-archive': {
      const ids = [...st.selectedIds];
      if (!ids.length) return;
      const inArchive = st.filter.view === 'archive';
      const res = await api('memories/batch', 'POST', {
        action: inArchive ? 'unarchive' : 'archive',
        ids,
      });
      st.batchMode = false;
      st.selectedIds.clear();
      const keepId = st.active && !ids.includes(st.active) ? st.active : null;
      await afterChange(keepId);
      notify(
        inArchive
          ? `已将 ${res.affected} 条移出归档（不再自动归档）`
          : `已批量归档 ${res.affected} 条记忆`,
      );
      return;
    }
    case 'batch-move': {
      const ids = [...st.selectedIds];
      if (!ids.length) return;
      return showDialog('batch-move', {
        browse,
        afterChange,
        ids,
        onDone: () => {
          st.batchMode = false;
          st.selectedIds.clear();
        },
      });
    }
    case 'batch-delete': {
      const ids = [...st.selectedIds];
      if (!ids.length) return;
      return showDialog('batch-remove', {
        browse,
        afterChange,
        ids,
        onDone: () => {
          st.batchMode = false;
          st.selectedIds.clear();
        },
      });
    }
    case 'purge-auto-archived':
      return showDialog('purge-auto-archived', { browse, afterChange });
    case 'quick-archive':
      closeEntryMenu();
      return quickArchiveMemory(id);
    case 'quick-delete': {
      closeEntryMenu();
      const h = st.hits.find((x) => x.id === id);
      if (!h) return;
      return showDialog('remove', { browse, afterChange, memory: h });
    }
    case 'entry-menu':
      openEntryMenu(id, btn);
      return;
    case 'entry-op': {
      const op = btn.dataset.op;
      closeEntryMenu();
      const h = st.hits.find((x) => x.id === id);
      if (!h) return;
      if (op === 'resume') return showDialog('resume', { browse, afterChange, memory: h });
      if (op === 'archive') return quickArchiveMemory(id);
      if (op === 'remove') return showDialog('remove', { browse, afterChange, memory: h });
      if (op === 'link') return copyText(location.origin + '/#' + id);
      if (op === 'favorite') return toggleFavoriteById(id);
      if (op === 'move') return showDialog('move', { browse, afterChange, memory: h });
      if (op === 'summary') return showDialog('summary', { browse, afterChange, memory: h });
      if (op === 'derive') {
        const settings = await api('settings');
        const local_model = settings.settings.summary.mode === 'local';
        await api('memories/' + encodeURIComponent(id) + '/extract', 'POST', { local_model });
        await afterChange(st.active || null);
        notify(local_model ? '规则提取完成，本地模型候选已排队' : '已按原文规则提取');
        return;
      }
      if (op === 'edit') {
        const full = st.doc?.id === id ? st.doc : await api('memories/' + encodeURIComponent(id));
        return showDialog('edit', { browse, afterChange, memory: full });
      }
      return;
    }
    case 'preview-file':
      return showDialog('preview-file', {
        browse,
        afterChange,
        fileId: btn.dataset.fileId,
        fragment: btn.dataset.fragment || '',
      });
    case 'overview':
      if (btn.classList.contains('project-crumb') && (!projectScope() || m.project !== st.filter.project)) {
        return browse({ project: m.project });
      }
      return load(null, false, false, true);
    case 'project-tab':
      drawOverview(key);
      projectLocation();
      return;
    case 'revise':
    case 'review': {
      const state = a === 'review' ? 'pending' : 'current';
      const item = st.topics.flatMap((topic) => topic[state] || []).find((x) => x.id === id);
      if (!item) return;
      const done = async () => {
        await refresh();
        await load();
      };
      if (a === 'revise') return reviseFact(item, done);
      return reviewFact(item, btn.dataset.review, done);
    }
    case 'resume-handoff':
      if (id) return showDialog('resume', { browse, afterChange, memory: { id } });
      return;
    case 'copy-handoff': {
      const h = (st.handoffs || []).find((x) => x.memory === id);
      if (!h) return;
      await copyText(formatHandoffBlock(h));
      return;
    }
    case 'open-handoff':
      if (id) await openDoc(id, 0, false, true);
      return;
    case 'dismiss-handoff':
      if (!id) return;
      await api('handoffs/' + encodeURIComponent(id) + '/dismiss', 'POST', {});
      st.handoffs = (st.handoffs || []).filter((x) => x.memory !== id);
      drawHandoffs();
      notify('已从近期交接中移出');
      return;
    case 'accept-alias':
      await api('projects/alias-suggestions/accept', 'POST', {
        root: btn.dataset.root || '',
        project: btn.dataset.project || '',
        candidate: btn.dataset.candidate || '',
      });
      st.aliasSuggestions = (st.aliasSuggestions || []).filter((x) => x.candidate !== btn.dataset.candidate);
      drawHandoffs();
      await refresh();
      notify(`已将「${btn.dataset.candidate}」合并为「${btn.dataset.project}」的别名`);
      return;
    case 'copy-overview':
      return copyOverview();
    case 'entities':
      toggleNav(false);
      st.entityView = true;
      st.profileView = false;
      document.body.classList.remove('profile-mode');
      drawNav(false);
      return loadEntities();
    case 'profile':
      toggleNav(false);
      st.entityView = false;
      st.profileView = true;
      drawNav(false);
      history.replaceState({}, '', '#profile');
      return openProfileView();
    case 'space':
      return browse({ ...st.filter, space: st.filter.space === key ? '' : key, view: 'all' });
    case 'entity-open':
    case 'entity-toggle-candidates':
    case 'entity-copy':
    case 'entity-confirm':
    case 'entity-block':
    case 'entity-unlink':
    case 'entity-restore':
    case 'entity-review':
    case 'entity-create':
    case 'entity-add-alias':
    case 'entity-merge':
      return handleEntityAction(a, btn, refresh);
    case 'library':
      toggleNav(false);
      return library(afterChange);
    case 'remember':
      return createInsight(Number(index), afterChange);
    case 'prompt':
      return quickCopy();
    case 'connect':
      return connectionDialog();
    case 'nav':
      toggleNav($('#shade').hidden);
      break;
    case 'back':
      clearLocation();
      break;
    case 'tags':
      return tagPicker(browse);
    case 'projects':
      return projects(afterChange);
    case 'project':
      return browse({ ...st.filter, project: st.filter.project === key ? '' : key, tag: '', view: 'all' });
    case 'tag':
      return browse({ ...st.filter, tag: st.filter.tag === key ? '' : key });
    case 'apply-nav':
      return toggleNav(false);
    case 'reset-source':
      return browse({ ...st.filter, source: '' }, true);
    case 'source': {
      const selected = new Set(selectedSources());
      if (selected.has(key)) selected.delete(key);
      else selected.add(key);
      return browse({ ...st.filter, source: [...selected].join(',') }, true);
    }
    case 'page':
      await browse({ view: key });
      break;
    case 'removefilter':
      await browse({
        ...st.filter,
        [key]: btn.dataset.source
          ? selectedSources()
              .filter((s) => s !== btn.dataset.source)
              .join(',')
          : '',
      });
      break;
    case 'more':
      await load(null, true);
      break;
    case 'open':
      closeEntryMenu();
      if (st.batchMode) {
        if (st.selectedIds.has(id)) st.selectedIds.delete(id);
        else st.selectedIds.add(id);
        drawList();
        return;
      }
      await openDoc(
        id,
        st.hits.find((h) => h.id === id)?.seq,
        !!st.filter.q,
        true,
        st.hits.find((h) => h.id === id)?.offset,
      );
      break;
    case 'format': {
      const pos = $('#reader').scrollTop;
      st.raw = !st.raw;
      drawDoc(false);
      $('#reader').scrollTop = pos;
      break;
    }
    case 'favorite':
      await api('memories/' + m.id, 'PATCH', { favorite: !m.favorite });
      m.favorite = !m.favorite;
      if (st.filter.view === 'favorites' && !m.favorite) {
        await afterChange(null);
        break;
      }
      st.hits.filter((h) => h.id === m.id).forEach((h) => (h.favorite = m.favorite));
      const pos = $('#reader').scrollTop;
      await refresh();
      drawList();
      drawDoc(st.focus);
      $('#reader').scrollTop = pos;
      break;
    case 'origin':
      await openDoc(id, 0, false, true);
      break;
    case 'copycode':
      await copyText(btn.closest('.code-wrap').querySelector('pre code').textContent);
      break;
    case 'message':
      await copyText(m.messages[Number(index)].text);
      break;
    case 'copy':
      await copyText(
        m.messages
          .map((msg) =>
            msg.role === 'excerpt' ? msg.text : (msg.role === 'user' ? '我' : m.source) + '\n' + msg.text,
          )
          .join('\n\n'),
      );
      break;
    case 'anchor':
      await copyText(
        location.origin +
          '/#' +
          m.id +
          '/' +
          index +
          (st.seq === Number(index) && st.offset ? '/' + st.offset : ''),
      );
      break;
    default:
      await showDialog(a, { browse, afterChange, index });
  }
}
document.addEventListener('click', (ev) => {
  if (!ev.target.closest('#entry-popover, [data-action="entry-menu"]')) {
    closeEntryMenu();
  }
  const op = ev.target.closest('#reader [data-do]');
  if (op) {
    const x = st.doc?.insights?.find((item) => item.id === op.closest('[data-fact]').dataset.fact);
    if (x) reviewFact(x, op.dataset.do, afterChange).catch((e) => notify(e.message));
    return;
  }
  const btn = ev.target.closest('[data-action]');
  if (btn) {
    if (btn.tagName === 'A' && btn.dataset.action === 'preview-file') {
      if (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey || ev.button !== 0) return;
      ev.preventDefault();
    }
    perform(btn).catch((e) => notify(e.message));
  }
});
document.addEventListener('change', (ev) => {
  const picker = ev.target.closest?.('.space-picker[data-memory-space]');
  if (!picker) return;
  const memId = picker.dataset.memorySpace;
  const nextSpace = picker.value;
  api('memories/' + encodeURIComponent(memId), 'PATCH', { space: nextSpace, space_locked: Boolean(nextSpace) })
    .then(async () => {
      if (st.doc?.id === memId) {
        st.doc.space = nextSpace;
        st.doc.space_locked = Boolean(nextSpace);
      }
      st.hits.filter((h) => h.id === memId).forEach((h) => (h.space = nextSpace));
      await refresh();
      drawList();
      notify(nextSpace ? '已更新空间并锁定（后台分类不会覆盖）' : '已重置为待分类');
    })
    .catch((e) => notify(e.message));
});
$('#entries').addEventListener('scroll', closeEntryMenu, { passive: true });
window.addEventListener('resize', closeEntryMenu);
const DRAG_MIME = 'application/x-verblore-memories';
function clearDragState() {
  st.dragging = null;
  $('#sidebar')?.classList.remove('drag-active');
  document.querySelectorAll('.entry.dragging').forEach((el) => el.classList.remove('dragging'));
  document.querySelectorAll('#sidebar .drop-target').forEach((el) => el.classList.remove('drop-target'));
}
async function moveMemoriesByDrag(ids, targetProject, fromProject = '') {
  if (!ids.length || !targetProject) return;
  if (ids.length === 1) {
    const id = ids[0];
    if (fromProject && fromProject === targetProject) return;
    await api('memories/' + encodeURIComponent(id), 'PATCH', { project: targetProject });
    const movedOutActive = id === st.active && st.filter.project && st.filter.project !== targetProject;
    await afterChange(movedOutActive ? null : st.active || null);
    notify(`已迁移到「${targetProject}」`, fromProject ? {
      label: '撤销',
      onClick: async () => {
        await api('memories/' + encodeURIComponent(id), 'PATCH', { project: fromProject });
        await afterChange(st.active || null);
        notify(`已迁回「${fromProject}」`);
      },
    } : null);
    return;
  }
  const res = await api('memories/batch', 'POST', { action: 'move', ids, project: targetProject });
  st.batchMode = false;
  st.selectedIds.clear();
  const movedOutActive = st.active && ids.includes(st.active) && st.filter.project && st.filter.project !== targetProject;
  await afterChange(movedOutActive ? null : st.active || null);
  notify(res.affected ? `已迁移 ${res.affected} 条记忆到「${targetProject}」` : `所选记忆已在「${targetProject}」`);
}
async function archiveMemoriesByDrag(ids) {
  if (!ids.length || st.filter.view === 'archive') return;
  if (ids.length === 1) {
    return quickArchiveMemory(ids[0]);
  }
  const res = await api('memories/batch', 'POST', { action: 'archive', ids });
  st.batchMode = false;
  st.selectedIds.clear();
  const keepId = st.active && !ids.includes(st.active) ? st.active : null;
  await afterChange(keepId);
  notify(`已批量归档 ${res.affected} 条记忆`);
}
$('#entries').addEventListener('dragstart', (ev) => {
  if (ev.target.closest('button')) {
    ev.preventDefault();
    return;
  }
  const row = ev.target.closest('.entry[data-id]');
  if (!row || !ev.dataTransfer) return;
  const id = row.dataset.id;
  const hit = st.hits.find((x) => x.id === id);
  if (!hit) return;
  closeEntryMenu();
  const ids = st.batchMode && st.selectedIds.has(id) ? [...st.selectedIds] : [id];
  st.dragging = { ids, fromProject: ids.length === 1 ? hit.project || '未分类' : '' };
  ev.dataTransfer.effectAllowed = 'move';
  ev.dataTransfer.setData(DRAG_MIME, JSON.stringify(ids));
  ev.dataTransfer.setData('text/plain', ids.length > 1 ? `迁移 ${ids.length} 条记忆` : hit.title || id);
  const ghost = document.createElement('div');
  ghost.className = 'drag-ghost';
  ghost.textContent = ids.length > 1 ? `迁移 ${ids.length} 条记忆` : (hit.title || '迁移记忆').slice(0, 28);
  document.body.appendChild(ghost);
  ev.dataTransfer.setDragImage(ghost, 14, 14);
  requestAnimationFrame(() => ghost.remove());
  for (const dragId of ids) {
    document.querySelector(`.entry[data-id="${CSS.escape(dragId)}"]`)?.classList.add('dragging');
  }
  $('#sidebar')?.classList.add('drag-active');
});
document.addEventListener('dragend', clearDragState);
const sidebar = $('#sidebar');
if (sidebar) {
  const dropZoneFor = (el) => {
    const proj = el?.closest?.('[data-action="project"][data-key]');
    if (proj) return { el: proj, kind: 'project', key: proj.dataset.key };
    const arch = el?.closest?.('[data-action="page"][data-key="archive"]');
    if (arch && st.filter.view !== 'archive') return { el: arch, kind: 'archive', key: 'archive' };
    return null;
  };
  const canAcceptDrop = (ev, zone) => {
    if (!zone) return false;
    const hasPayload = Boolean(st.dragging) || Boolean(ev.dataTransfer?.types?.includes(DRAG_MIME));
    if (!hasPayload) return false;
    if (zone.kind === 'project' && st.dragging?.ids?.length === 1 && st.dragging.fromProject === zone.key) {
      return false;
    }
    return true;
  };
  sidebar.addEventListener('dragover', (ev) => {
    const zone = dropZoneFor(ev.target);
    if (!canAcceptDrop(ev, zone)) {
      if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'none';
      sidebar.querySelectorAll('.drop-target').forEach((el) => {
        if (!zone || el !== zone.el) el.classList.remove('drop-target');
      });
      return;
    }
    ev.preventDefault();
    if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'move';
    sidebar.querySelectorAll('.drop-target').forEach((el) => {
      if (el !== zone.el) el.classList.remove('drop-target');
    });
    zone.el.classList.add('drop-target');
  });
  sidebar.addEventListener('dragleave', (ev) => {
    const zone = dropZoneFor(ev.target);
    if (zone && !zone.el.contains(ev.relatedTarget)) {
      zone.el.classList.remove('drop-target');
    }
  });
  sidebar.addEventListener('drop', (ev) => {
    const zone = dropZoneFor(ev.target);
    if (!canAcceptDrop(ev, zone)) return;
    ev.preventDefault();
    let ids = st.dragging?.ids || [];
    const fromProject = st.dragging?.fromProject || '';
    if (!ids.length) {
      try {
        const parsed = JSON.parse(ev.dataTransfer?.getData(DRAG_MIME) || '[]');
        if (Array.isArray(parsed)) ids = parsed.filter((x) => typeof x === 'string' && x);
      } catch {
        ids = [];
      }
    }
    clearDragState();
    if (!ids.length) return;
    const task =
      zone.kind === 'archive' ? archiveMemoriesByDrag(ids) : moveMemoriesByDrag(ids, zone.key, fromProject);
    task.catch((e) => notify(e.message));
  });
}
document.addEventListener('input', (ev) => {
  if (ev.target?.id === 'entity-search') {
    st.entityQuery = ev.target.value.trim();
    clearTimeout(timer);
    timer = setTimeout(() => loadEntities(st.activeEntity, st.entityShowCandidates).catch((e) => notify(e.message)), 220);
  }
});
$('#query').addEventListener('input', (ev) => {
  clearTimeout(timer);
  timer = setTimeout(() => browse({ ...st.filter, q: ev.target.value.trim() }), 220);
});
document.addEventListener('paste', (ev) => {
  if ($('#modal').open || ev.target.closest?.('input, textarea, select, [contenteditable]')) return;
  const pastedText = ev.clipboardData?.getData('text/plain');
  if (!pastedText || !isMemoryPaste(pastedText)) return;
  ev.preventDefault();
  showDialog('import', { browse, afterChange, pastedText }).catch((err) => notify(err.message));
});
document.addEventListener('keydown', (ev) => {
  if ($('#modal').open) return;
  if (ev.key === 'Escape') {
    if (st.menuId) closeEntryMenu();
    else if (st.batchMode) {
      st.batchMode = false;
      st.selectedIds.clear();
      drawList();
    } else if (!$('#shade').hidden) toggleNav(false);
    else if (matchMedia('(max-width: 740px)').matches && $('#shell').classList.contains('reading'))
      clearLocation();
    else if (st.filter.q) browse({ ...st.filter, q: '' });
  } else if ((ev.key === 'Enter' || ev.key === ' ') && ev.target?.classList?.contains('entry')) {
    ev.preventDefault();
    perform(ev.target).catch((e) => notify(e.message));
  } else if (ev.key.toLowerCase() === 'k' && (ev.ctrlKey || ev.metaKey)) {
    ev.preventDefault();
    $('#query').focus();
    $('#query').select();
  }
});
window.addEventListener('popstate', () => {
  const t = hashTarget();
  if (t.profile) {
    st.profileView = true;
    st.entityView = false;
    drawNav(false);
    openProfileView(t.tab).catch((e) => notify(e.message));
  } else if (t.entity) {
    st.entityView = true;
    st.profileView = false;
    drawNav(false);
    loadEntities(t.entity).catch((e) => notify(e.message));
  } else if (t.project) browse({ project: t.project }, false, t.tab);
  else if (t.id) {
    st.profileView = false;
    document.body.classList.remove('profile-mode');
    openDoc(t.id, t.seq, t.focus, true, t.offset);
  }
  else clearLocation();
});
async function start() {
  try {
    await refresh();
    const t = hashTarget();
    if (t.profile) {
      st.profileView = true;
      drawNav(false);
      await openProfileView(t.tab);
    } else if (t.entity) {
      st.entityView = true;
      drawNav(false);
      await loadEntities(t.entity);
    } else if (t.project) await browse({ project: t.project }, false, t.tab);
    else {
      if (t.id) $('#shell').classList.add('reading');
      await load(t.id, false, Boolean(t.id));
    }
    let polling = false;
    const pollStatus = async () => {
      if (polling || document.hidden || $('#modal').open) return;
      polling = true;
      try {
        const prior = st.facets,
          f = await api('status');
        st.facets = f;
        if (
          prior.all !== f.all ||
          prior.archived !== f.archived ||
          prior.insights !== f.insights ||
          prior.library_revision !== f.library_revision ||
          prior.last_change !== f.last_change
        ) {
          st.optionsScope = null;
          drawNav();
          if (!st.filter.q && (st.topics !== null || !$('#entries').scrollTop)) {
            await load(st.topics !== null ? null : st.active);
          }
        } else if (prior.ready !== f.ready || prior.online !== f.online || prior.model !== f.model) {
          drawStatus();
          if (
            (st.topics !== null && prior.model !== f.model) ||
            (prior.ready < f.ready && f.ready === f.parts && (st.filter.q || st.topics !== null))
          )
            await load(st.topics !== null ? null : st.active);
        }
      } catch {
        /* No background alerts while the local service is restarting. */
      } finally {
        polling = false;
      }
    };
    setInterval(pollStatus, 4500);
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden) pollStatus();
    });
  } catch (err) {
    notify('无法载入记忆库，请检查本地服务');
    placeholder();
  }
}
start();
