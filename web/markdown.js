import MarkdownIt from './vendor/markdown-it.js';

// Do not turn untrusted archives into executable HTML or automatic network requests.
const md = new MarkdownIt({ html: false, linkify: true, breaks: true, typographer: false });
md.linkify.set({ fuzzyLink: false, fuzzyEmail: false });
const baseValidateLink = md.validateLink;
md.validateLink = (url) => /^verblore-file:\/\/[a-zA-Z0-9_-]+(?:#[^\s]*)?$/.test(url) || baseValidateLink(url);
const escape = md.utils.escapeHtml;
function webLink(href) {
  if (!/^https?:\/\//i.test(href)) return '';
  try {
    const u = new URL(href);
    return u.username || u.password ? '' : u.href;
  } catch {
    return '';
  }
}

function normalizeLocalPath(raw, allowBareAbs = false) {
  let s = String(raw || '').trim().replace(/^<|>$/g, '');
  if (!s) return null;
  let fragment = '';
  const hashIdx = s.indexOf('#');
  if (hashIdx >= 0) {
    fragment = s.slice(hashIdx);
    s = s.slice(0, hashIdx);
  }
  const qIdx = s.indexOf('?');
  if (qIdx >= 0) s = s.slice(0, qIdx);
  if (/^file:\/\//i.test(s)) {
    try {
      const u = new URL(s);
      if (u.hostname && u.hostname.toLowerCase() !== 'localhost') return null;
      s = decodeURIComponent(u.pathname);
    } catch {
      return null;
    }
  } else if (allowBareAbs && s.startsWith('/')) {
    try {
      s = decodeURIComponent(s);
    } catch {
      /* keep raw */
    }
  } else {
    return null;
  }
  s = s.replace(/\\/g, '/').replace(/\/+/g, '/');
  return { path: s, fragment };
}

function rewriteLocalFileLinks(text, files) {
  if (!files?.length || (!text.includes('file://') && !text.includes('!['))) return text;
  const byPath = new Map();
  for (const f of files) {
    if (!f?.id || !f?.path) continue;
    const norm = String(f.path).replace(/\\/g, '/').replace(/\/+/g, '/');
    byPath.set(norm, f);
    byPath.set(norm.toLowerCase(), f);
  }
  if (!byPath.size) return text;
  const lookup = (p) => byPath.get(p) || byPath.get(p.toLowerCase());
  const lines = text.split('\n');
  let fence = '';
  return lines
    .map((line) => {
      const trimmed = line.trim();
      if (fence) {
        if (trimmed.startsWith(fence) && trimmed.slice(fence.length).trim() === '') fence = '';
        return line;
      }
      if (trimmed.startsWith('```') || trimmed.startsWith('~~~')) {
        const ch = trimmed[0];
        let n = 0;
        while (trimmed[n] === ch) n++;
        fence = ch.repeat(n);
        return line;
      }
      let out = line.replace(/(!?)\[([^\]]*)\]\((<?)([^)\r\n]+?)(>?)\)/g, (full, bang, label, lt, target, gt) => {
        const isImg = bang === '!';
        const cleaned = lt ? target.trim() : target.trim().split(/\s+/)[0];
        const ref = normalizeLocalPath(cleaned, isImg);
        if (!ref) return full;
        const file = lookup(ref.path);
        if (!file) return full;
        const suffix = /^#L\d+(?:-L?\d+)?$/i.test(ref.fragment) ? ref.fragment : '';
        return `${bang}[${label}](verblore-file://${file.id}${suffix})`;
      });
      out = out.replace(/(^|[\s(（【「《>])(file:\/\/\/[^\s<>)"'\]，。、；：！？]+)/g, (full, lead, uri) => {
        const trimmedUri = uri.replace(/[.,;:)>\]}。，、；：）】」》]+$/, '');
        const tail = uri.slice(trimmedUri.length);
        const ref = normalizeLocalPath(trimmedUri, false);
        if (!ref) return full;
        const file = lookup(ref.path);
        if (!file) return full;
        const suffix = /^#L\d+(?:-L?\d+)?$/i.test(ref.fragment) ? ref.fragment : '';
        return `${lead}[${file.name}${suffix}](verblore-file://${file.id}${suffix})${tail}`;
      });
      return out;
    })
    .join('\n');
}

function parseMemoryFileHref(href, env) {
  const m = /^verblore-file:\/\/([a-zA-Z0-9_-]+)(#L\d+(?:-L?\d+)?)?$/i.exec(href || '');
  if (!m) return null;
  const file = env?.filesById?.get(m[1]);
  if (!file) return null;
  return { file, fragment: m[2] || '' };
}

const rules = md.renderer.rules;
rules.link_open = (tokens, i, opts, env) => {
  const rawHref = tokens[i].attrGet('href') || '';
  const local = parseMemoryFileHref(rawHref, env);
  if (local) {
    env.closeLink = '</a>';
    const id = escape(local.file.id);
    const title = escape((local.file.path || local.file.name) + local.fragment);
    return `<a class="file-ref-link" href="/api/files/${id}" data-action="preview-file" data-file-id="${id}" data-fragment="${escape(local.fragment)}" title="${title}">`;
  }
  const href = webLink(rawHref);
  env.closeLink = href ? '</a>' : '</span>';
  return href ? `<a href="${escape(href)}" target="_blank" rel="noopener noreferrer">` : '<span>';
};
rules.link_close = (tokens, i, opts, env) => env.closeLink;
rules.image = (tokens, i, opts, env) => {
  const label = env.highlight(tokens[i].content || '图片');
  const rawSrc = tokens[i].attrGet('src') || '';
  const local = parseMemoryFileHref(rawSrc, env);
  if (local) {
    const id = escape(local.file.id);
    if (local.file.mime?.startsWith('image/')) {
      return `<a class="inline-file-img-wrap" href="/api/files/${id}" data-action="preview-file" data-file-id="${id}" title="${escape(local.file.name)}"><img class="inline-file-img" loading="lazy" src="/api/files/${id}" alt="${escape(tokens[i].content || local.file.name)}"></a>`;
    }
    return `<a class="file-ref-link" href="/api/files/${id}" data-action="preview-file" data-file-id="${id}" title="${escape(local.file.path || local.file.name)}">${label}</a>`;
  }
  const href = webLink(rawSrc);
  return href ? `<a href="${escape(href)}" target="_blank" rel="noopener noreferrer">${label} ↗</a>` : label;
};
rules.table_open = () => '<div class="table-scroll" role="region" tabindex="0" aria-label="表格"><table>';
rules.table_close = () => '</table></div>';
rules.text = (tokens, i, opts, env) => env.highlight(tokens[i].content);
rules.code_inline = (tokens, i, opts, env) => '<code>' + env.highlight(tokens[i].content) + '</code>';
rules.fence = rules.code_block = (tokens, i, opts, env) => {
  const token = tokens[i];
  const language = token.info.trim().split(/\s+/)[0].slice(0, 48);
  return `<div class="code-wrap"${token.attrGet('id') ? ' id="passage"' : ''}><div class="code-hd"><span>${escape(language || '代码')}</span><button data-action="copycode">复制代码</button></div><pre tabindex="0"><code>${env.highlight(token.content)}</code></pre></div>`;
};

// Chinese text commonly omits spaces between closing punctuation, ** and the next word.
// Adjust only strong emphasis; escaped stars, inline code and fences remain untouched.
md.inline.ruler.before('emphasis', 'cjk-strong', (state) => {
  if (state.src[state.pos] !== '*' || Object.hasOwn(state, 'scanDelims')) return false;
  const scan = state.scanDelims;
  state.scanDelims = function (start, split) {
    const result = scan.call(this, start, split);
    if (result.length === 2 && this.src[start] === '*') {
      const left = this.src[start - 1] || '',
        right = this.src[start + 2] || '';
      if (/[”’）」。！？：；，、》】]/u.test(left) && /\p{Script=Han}/u.test(right)) result.can_close = true;
      if (/\p{Script=Han}/u.test(left) && /[“‘（「《【]/u.test(right)) result.can_open = true;
    }
    return result;
  };
  return false;
});

// These private-use delimiters wrap structured ChatGPT export data. Preserve
// the original string in storage and clipboard; transform only the reader.
function label(value) {
  return String(value ?? '')
    .replace(/[\n\r]+/g, ' ')
    .replace(/[\\|`*_[\]<>]/g, '\\$&');
}
function chartTable(raw, compact) {
  const widget = JSON.parse(raw);
  const chart = (widget.charts_widget_v2 || widget.chart)?.content;
  if (!chart || !Array.isArray(chart.series) || !Array.isArray(chart.data)) return '〔原图表〕';
  const keys = chart.series.filter((s) => s && typeof s.dataKey === 'string').slice(0, 24);
  const title = chart.meta?.title || keys.map((s) => s.label || s.dataKey).join('、') || '图表数据';
  if (compact) return title;
  const row = (values) => '| ' + values.map(label).join(' | ') + ' |';
  const header = row([
    '项目',
    ...keys.map((s) => (s.label || s.dataKey) + (s.axisLabel ? '（' + s.axisLabel + '）' : '')),
  ]);
  const rows = chart.data
    .slice(0, 400)
    .map((entry) =>
      row([
        entry[chart.xKey],
        ...keys.map((s) => (entry[s.dataKey] == null ? '—' : entry[s.dataKey] + (s.valueSuffix || ''))),
      ]),
    );
  return [
    '',
    '',
    '**' + label(title) + '**',
    label(chart.meta?.description),
    '',
    header,
    '| --- |' + ' ---: |'.repeat(keys.length),
    ...rows,
    chart.data.length > 400 ? '仅显示前 400 行，完整数据见原文。' : '',
    '',
    label(chart.meta?.footer),
    '',
    '',
  ].join('\n');
}
export function cleanReferences(text, compact = false) {
  if (!/[\ue200-\ue202]/.test(text)) return text;
  return text
    .replace(/\ue200([A-Za-z0-9_-]+)\ue202([^\ue200\ue201]*)\ue201/g, (_, kind, raw) => {
      const parts = raw.split('\ue202');
      try {
        if (kind === 'entity') {
          const data = JSON.parse(parts[0]);
          const name = Array.isArray(data) ? data[1] : data?.name;
          return typeof name === 'string' ? (compact ? name : label(name)) : '';
        }
        if (kind === 'url') {
          const href = webLink(parts.at(-1) || '');
          if (compact || !href) return parts[0];
          return '[' + label(parts[0]) + '](<' + href + '>)';
        }
        if (kind === 'genui') return chartTable(raw, compact);
        if (kind === 'filecite')
          return parts[1] && /^L\d+(-L?\d+)?$/.test(parts[1]) ? '〔文件 ' + parts[1] + '〕' : '';
        if (kind === 'cite') return '';
      } catch {
        return '';
      }
      return '';
    })
    .replace(/\ue200[^\ue201]*$/g, '')
    .replace(/^[^\ue200]*?\ue201/, '')
    .replace(/[\ue200-\ue202]/g, '');
}
rules.hr = () => '\n';

export function renderProse(text, highlight, offset, raw, files = null) {
  const chars = offset ? Array.from(text) : null;
  const inside = chars && offset > 0 && offset < chars.length;
  const literal = () => {
    if (!inside) return highlight(text);
    return (
      highlight(chars.slice(0, offset).join('')) +
      '<span id="passage">' +
      highlight(chars.slice(offset, offset + 540).join('')) +
      '</span>' +
      highlight(chars.slice(offset + 540).join(''))
    );
  };
  if (raw) return literal();
  const filesById = new Map();
  if (Array.isArray(files)) {
    for (const f of files) {
      if (f?.id) filesById.set(f.id, f);
    }
  }
  const env = { highlight, closeLink: '', filesById };
  const source = rewriteLocalFileLinks(cleanReferences(text), files);
  const tokens = md.parse(source, env);
  if (
    tokens.length === 3 &&
    tokens[1].type === 'inline' &&
    tokens[1].children?.length === 1 &&
    tokens[1].children[0].type === 'text' &&
    tokens[1].children[0].content === text
  ) {
    return '<p>' + literal() + '</p>';
  }
  const line = inside ? chars.slice(0, offset).filter((c) => c === '\n').length : -1;
  let target;
  for (const t of tokens) {
    if (t.type === 'th_open' || t.type === 'td_open') {
      const align = t.attrGet('style')?.split(':')[1];
      t.attrs = null;
      if (['left', 'center', 'right'].includes(align)) t.attrSet('class', 'align-' + align);
    }
    if (t.type.startsWith('heading_')) t.tag = 'h' + Math.min(6, Number(t.tag[1]) + 2);
    if (
      t.map &&
      !t.hidden &&
      t.map[0] <= line &&
      line < t.map[1] &&
      [
        'paragraph_open',
        'heading_open',
        'list_item_open',
        'tr_open',
        'fence',
        'code_block',
        'blockquote_open',
      ].includes(t.type)
    ) {
      target = t;
    }
  }
  target?.attrSet('id', 'passage');
  return md.renderer.render(tokens, md.options, env);
}
