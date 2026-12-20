// orglive.js — org (and markdown) live preview for CodeMirror 6.
//
// The document stays plain text; decorations render it the way his Emacs
// does (org-modern ◇ headings, TODO pills, tag boxes, date pills, – bullets,
// □/☑ checkboxes, hidden emphasis markers, org-indent, KaTeX, inline
// images). Lines touched by the selection show their raw text while the
// editor has focus (org-appear); everything else is rendered.
//
// Pieces:
//   infoField   one pass over the lines on every doc change: kind, heading
//               level, section depth, multi-line math blocks (cheap: ~1 ms
//               for a 200 KB paper).
//   rawField    which lines are raw (selection lines, only while focused).
//   livePlugin  line + inline decorations for the visible ranges only.
//   mathField   block widgets for display math spanning several lines
//               (multi-line replacements must come from a state field).
//   folding     foldService on headings; tap ◇ to fold, ▼ placeholder.
import { EditorView, Decoration, ViewPlugin, WidgetType } from '@codemirror/view';
import { StateField, StateEffect, Facet } from '@codemirror/state';
import { foldService, codeFolding, foldEffect, unfoldEffect, foldedRanges, foldable } from '@codemirror/language';

// ------------------------------------------------------------------ model

export const K = { TEXT: 0, HEAD: 1, BEGIN: 2, BODY: 3, END: 4, KEY: 5, TABLE: 6, DRAWER: 7, COMMENT: 8, MATH: 9, TITLE: 10, HR: 11, QUOTE: 12, DATE: 13, FILETAGS: 14 };
const KIND_CLASS = ['', 'cm-o-h', 'cm-o-blk cm-o-blk-begin', 'cm-o-blk', 'cm-o-blk cm-o-blk-end', 'cm-o-key', 'cm-o-table', 'cm-o-drawer', 'cm-o-comment', 'cm-o-mathsrc', 'cm-o-title', 'cm-o-hr', 'cm-o-quote', 'cm-o-date-line', 'cm-o-key'];

// Options shared by the plugin and widgets: { md, resolveImage(target) → url|null }.
export const liveOptions = Facet.define({ combine: v => v[0] || {} });

// TODO keywords: his Doom defaults plus any #+TODO: / #+SEQ_TODO: / #+TYP_TODO:
// lines in the file (words after | are done states).
const TODO_KW = ['TODO', 'NEXT', 'STRT', 'WAIT', 'WAITING', 'HOLD', 'PROJ', 'IDEA', 'LOOP', 'OKAY', 'YES', 'NO'];
const DONE_KW = ['DONE', 'KILL', 'CANCELLED', 'CANCELED'];
const headReCache = new Map();
function headRe(kws) {
  const key = kws.join('|');
  let re = headReCache.get(key);
  if (!re) {
    re = new RegExp('^(\\*+)([ \\t]+)(?:(' + kws.map(k => k.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|') + ')(?=[ \\t]|$)[ \\t]*)?(?:(\\[#[A-Z0-9]\\])[ \\t]*)?(.*?)([ \\t]+:[\\w@#%:]+:)?[ \\t]*$');
    headReCache.set(key, re);
  }
  return re;
}
const ORG_HEAD = headRe(TODO_KW.concat(DONE_KW));
function todoKeywords(lines, n) {
  const todo = TODO_KW.slice(), done = DONE_KW.slice();
  let custom = false;
  for (let i = 1; i <= n; i++) {
    const m = /^\s*#\+(?:SEQ_|TYP_)?TODO:\s*(.*)$/i.exec(lines[i]);
    if (!m) continue;
    custom = true;
    let isDone = false;
    const words = m[1].split(/\s+/).filter(Boolean);
    if (!words.includes('|')) { const last = words.pop(); if (last) done.push(last.replace(/\(.*\)$/, '')); }
    for (const w of words) {
      if (w === '|') { isDone = true; continue; }
      (isDone ? done : todo).push(w.replace(/\(.*\)$/, ''));
    }
  }
  return custom ? { re: headRe(todo.concat(done)), done: new Set(done) } : { re: ORG_HEAD, done: new Set(DONE_KW) };
}
const MD_HEAD = /^(#{1,6})([ \t]+)(.*?)([ \t]+#+)?[ \t]*$/;

function scan(doc, md) {
  const n = doc.lines;
  const kind = new Uint8Array(n + 2), depth = new Uint8Array(n + 2), level = new Uint8Array(n + 2), extra = new Uint8Array(n + 2);
  const math = [];
  let filetags = null, dateLine = 0, date = null, author = null;
  const L = new Array(n + 1);
  let i = 1;
  for (const t of doc.iterLines()) L[i++] = t;
  let cur = 0;
  for (i = 1; i <= n; i++) {
    const t = L[i];
    if (md) {
      const h = /^(#{1,6})[ \t]/.exec(t);
      if (h) { kind[i] = K.HEAD; level[i] = h[1].length; continue; }
      let m;
      if (i === 1 && /^---\s*$/.test(t)) {          // YAML front matter
        let j = 2; while (j <= n && !/^(---|\.\.\.)\s*$/.test(L[j])) j++;
        if (j <= n) { for (let k = 1; k <= j; k++) kind[k] = K.KEY; i = j; continue; }
      }
      if ((m = /^\s*(`{3,}|~{3,})/.exec(t))) {
        const f = m[1], close = new RegExp('^\\s*' + (f[0] === '`' ? '`' : '~') + '{' + f.length + ',}\\s*$');
        let j = i + 1; while (j <= n && !close.test(L[j])) j++;
        if (j <= n) { kind[i] = K.BEGIN; for (let k = i + 1; k < j; k++) kind[k] = K.BODY; kind[j] = K.END; i = j; continue; }
      }
      if (/^\s{0,3}>/.test(t)) { kind[i] = K.QUOTE; continue; }
      if (/^\s*\|/.test(t)) { kind[i] = K.TABLE; continue; }
      if (/^\s{0,3}([-*_])(\s*\1){2,}\s*$/.test(t)) { kind[i] = K.HR; continue; }
      if (/^\s*<!--.*-->\s*$/.test(t)) { kind[i] = K.COMMENT; continue; }
      if (/^\s*\$\$/.test(t) && !/^\s*\$\$.*\S.*\$\$\s*$/.test(t) && !/^\s*\$\$.+\$\$/.test(t)) {
        let j = i + 1; while (j <= n && j - i < 80 && !/\$\$/.test(L[j])) j++;
        if (j <= n && /\$\$/.test(L[j])) { for (let k = i; k <= j; k++) kind[k] = K.MATH; math.push({ from: i, to: j }); i = j; continue; }
      }
      kind[i] = K.TEXT;
      continue;
    }
    // org
    const h = /^(\*+)[ \t]/.exec(t);
    if (h) { kind[i] = K.HEAD; level[i] = h[1].length; cur = Math.min(h[1].length, 12); depth[i] = cur; continue; }
    depth[i] = cur;
    let m;
    if ((m = /^\s*#\+begin_(\S+)/i.exec(t))) {
      const ty = m[1].toLowerCase(), close = new RegExp('^\\s*#\\+end_' + ty.replace(/[^\w-]/g, '') + '\\b', 'i');
      let j = i + 1; while (j <= n && !close.test(L[j]) && !/^\*+\s/.test(L[j])) j++;
      if (j <= n && close.test(L[j])) {
        const prose = /^(quote|verse|center)$/.test(ty);
        kind[i] = K.BEGIN; extra[i] = prose ? 1 : 0;
        for (let k = i + 1; k < j; k++) { kind[k] = prose ? K.QUOTE : K.BODY; depth[k] = cur; extra[k] = prose ? 1 : 0; }
        kind[j] = K.END; depth[j] = cur; extra[j] = prose ? 1 : 0;
        i = j; continue;
      }
      kind[i] = K.KEY; continue;
    }
    if (/^\s*#\+title:/i.test(t)) { kind[i] = K.TITLE; continue; }
    if (/^\s*#\+date:/i.test(t)) { kind[i] = K.DATE; if (!dateLine) dateLine = i; if (date == null) date = t.replace(/^\s*#\+date:\s*/i, '').trim(); continue; }
    if (/^\s*#\+author:/i.test(t)) { if (author == null) author = t.replace(/^\s*#\+author:\s*/i, '').trim(); kind[i] = K.KEY; continue; }
    if (/^\s*#\+filetags:/i.test(t)) {
      kind[i] = K.FILETAGS;
      const tags = t.replace(/^\s*#\+filetags:\s*/i, '').trim().split(/[:\s]+/).filter(Boolean);
      if (tags.length) filetags = (filetags || []).concat(tags);
      continue;
    }
    if (/^\s*#\+\S*:/.test(t) || /^\s*#\+\w+\s*$/.test(t)) { kind[i] = K.KEY; continue; }
    if (/^\s*#(\s|$)/.test(t)) { kind[i] = K.COMMENT; continue; }
    if (/^\s*:[\w-]+:\s*$/.test(t) && !/^\s*:END:\s*$/i.test(t)) {
      let j = i + 1; while (j <= n && j - i < 400 && !/^\s*:END:\s*$/i.test(L[j]) && !/^\*+\s/.test(L[j])) j++;
      if (j <= n && /^\s*:END:\s*$/i.test(L[j])) { for (let k = i; k <= j; k++) { kind[k] = K.DRAWER; depth[k] = cur; } i = j; continue; }
    }
    if (/^\s*\|/.test(t)) { kind[i] = K.TABLE; continue; }
    if (/^\s*-{5,}\s*$/.test(t)) { kind[i] = K.HR; continue; }
    // Display math over several lines: \[ … \], $$ … $$, \begin{env} … \end{env}.
    let close = null;
    if (/^\s*\\\[/.test(t) && !/\\\]/.test(t.replace(/^\s*\\\[/, ''))) close = /\\\]/;
    else if (/^\s*\$\$/.test(t) && !/\$\$/.test(t.replace(/^\s*\$\$/, ''))) close = /\$\$/;
    else if ((m = /^\s*\\begin\{([A-Za-z]+\*?)\}/.exec(t)) && t.indexOf('\\end{' + m[1] + '}') < 0) close = new RegExp('\\\\end\\{' + m[1].replace('*', '\\*') + '\\}');
    if (close) {
      let j = i + 1; while (j <= n && j - i < 80 && !close.test(L[j]) && !/^\*+\s/.test(L[j])) j++;
      if (j <= n && close.test(L[j])) { for (let k = i; k <= j; k++) { kind[k] = K.MATH; depth[k] = cur; } math.push({ from: i, to: j }); i = j; continue; }
    }
    kind[i] = K.TEXT;
  }
  const kw = md ? null : todoKeywords(L, n);
  return { md, n, kind, depth, level, extra, math, headRe: kw ? kw.re : null, done: kw ? kw.done : null, filetags, dateLine, date, author };
}

function reportError(e) {
  try { window.dispatchEvent(new CustomEvent('acp-editor-error', { detail: (e && e.message) || String(e) })); } catch (_) { }
}

// A scan failure must not take the editor down: report it once and fall
// back to plain lines (the app shows a notice; the text stays editable).
function safeScan(doc, md) {
  try { return scan(doc, md); } catch (e) {
    reportError(e);
    const n = doc.lines;
    return { md, n, kind: new Uint8Array(n + 2), depth: new Uint8Array(n + 2), level: new Uint8Array(n + 2), extra: new Uint8Array(n + 2),
      math: [], headRe: md ? null : ORG_HEAD, done: md ? null : new Set(DONE_KW), filetags: null, dateLine: 0, date: null, author: null };
  }
}

export function makeInfoField(md) {
  return StateField.define({
    create: s => safeScan(s.doc, md),
    update: (v, tr) => tr.docChanged ? safeScan(tr.state.doc, md) : v,
  });
}
// The info field is created per editor (md or org); widgets and helpers find
// it through this facet.
export const infoFacet = Facet.define({ combine: v => v[0] || null });
export function info(state) { const f = state.facet(infoFacet); return f ? state.field(f, false) : null; }

// ------------------------------------------------------------- raw lines

const setFocus = StateEffect.define();
const focusField = StateField.define({
  create: () => false,
  update(v, tr) { for (const e of tr.effects) if (e.is(setFocus)) v = e.value; return v; },
});
const forceRender = StateEffect.define(); // tests: render everything even when focused

// Raw lines: [[line, line], …] for the caret line of each selection range,
// plus the anchor line of a non-empty range, while focused. Only the ends:
// a long (Android: accidental whole-document) selection must not turn the
// whole file back into raw org.
function computeRaw(state) {
  if (!state.field(focusField) || state.readOnly) return [];
  const out = [];
  for (const r of state.selection.ranges) {
    const h = state.doc.lineAt(r.head).number, a = state.doc.lineAt(r.anchor).number;
    out.push([h, h]);
    if (a !== h) out.push([a, a]);
  }
  out.sort((x, y) => x[0] - y[0]);
  return out;
}
const sameRaw = (a, b) => a.length === b.length && a.every((r, i) => r[0] === b[i][0] && r[1] === b[i][1]);
export const rawField = StateField.define({
  create: computeRaw,
  update(v, tr) {
    if (!tr.selection && !tr.docChanged && tr.state.field(focusField) === tr.startState.field(focusField) && tr.state.readOnly === tr.startState.readOnly) return v;
    const n = computeRaw(tr.state);
    return sameRaw(v, n) ? v : n;
  },
});
const isRaw = (raw, ln) => { for (const r of raw) if (ln >= r[0] && ln <= r[1]) return true; return false; };

// ---------------------------------------------------------------- widgets

const esc = s => s.replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

const mathCache = new Map();
export function mathHTML(src, display) {
  const key = (display ? 'D' : 'I') + src;
  let h = mathCache.get(key);
  if (h !== undefined) return h;
  if (!window.katex) return '<code class="cm-o-matherr">' + esc(src) + '</code>';
  try {
    h = window.katex.renderToString(src, { displayMode: display, throwOnError: false, output: 'html', strict: false, trust: false });
  } catch (e) {
    h = '<code class="cm-o-matherr">' + esc(src) + '</code>';
  }
  if (mathCache.size > 3000) mathCache.clear();
  mathCache.set(key, h);
  return h;
}

class MathWidget extends WidgetType {
  constructor(src, display, block) { super(); this.src = src; this.display = display; this.block = block; }
  eq(o) { return o.src === this.src && o.display === this.display && o.block === this.block; }
  toDOM() {
    const el = document.createElement(this.block ? 'div' : 'span');
    el.className = this.display ? 'cm-o-dmath' : 'cm-o-math';
    el.innerHTML = mathHTML(this.src, this.display);
    return el;
  }
  get estimatedHeight() { return this.block ? 56 : -1; }
  ignoreEvent() { return false; }
}

class PreviewWidget extends WidgetType {
  constructor(html) { super(); this.html = html; }
  eq(o) { return o.html === this.html; }
  toDOM() { const el = document.createElement('span'); el.className = 'cm-o-preview'; el.innerHTML = this.html; return el; }
  ignoreEvent() { return true; }
}

class StarWidget extends WidgetType {
  constructor(level) { super(); this.level = level; }
  eq(o) { return o.level === this.level; }
  toDOM(view) {
    const el = document.createElement('span');
    el.className = 'cm-o-star';
    el.textContent = '◇';
    el.title = 'Fold';
    el.addEventListener('mousedown', e => { e.preventDefault(); e.stopPropagation(); });
    el.addEventListener('click', e => {
      e.preventDefault(); e.stopPropagation();
      const pos = view.posAtDOM(el);
      toggleFoldAt(view, view.state.doc.lineAt(pos));
    });
    return el;
  }
  ignoreEvent() { return true; }
}

class TagsWidget extends WidgetType {
  constructor(tags) { super(); this.tags = tags; }
  eq(o) { return o.tags === this.tags; }
  toDOM() {
    const el = document.createElement('span');
    el.className = 'cm-o-tags';
    for (const t of this.tags.split(':').filter(Boolean)) { const s = document.createElement('span'); s.textContent = t; el.appendChild(s); }
    return el;
  }
  ignoreEvent() { return false; }
}

class FileTagsWidget extends WidgetType {
  constructor(tags) { super(); this.tags = tags; }
  eq(o) { return o.tags === this.tags; }
  toDOM() {
    const el = document.createElement('span');
    el.className = 'cm-o-ftags';
    for (const t of this.tags.split(':')) { const s = document.createElement('span'); s.textContent = t; el.appendChild(s); }
    return el;
  }
  ignoreEvent() { return false; }
}

class AboutWidget extends WidgetType {
  eq() { return true; }
  toDOM(view) {
    const el = document.createElement('button');
    el.type = 'button';
    el.className = 'cm-o-about';
    el.textContent = 'ⓘ';
    el.setAttribute('aria-label', 'About this file');
    el.addEventListener('mousedown', e => {
      e.preventDefault(); e.stopPropagation();
      const cb = view.state.facet(liveOptions).onAbout;
      if (cb) cb();
    });
    return el;
  }
  ignoreEvent() { return true; }
}

class LabelWidget extends WidgetType {
  constructor(text, cls) { super(); this.text = text; this.cls = cls; }
  eq(o) { return o.text === this.text && o.cls === this.cls; }
  toDOM() { const el = document.createElement('span'); el.className = this.cls; el.textContent = this.text; return el; }
  ignoreEvent() { return false; }
}

// "year · First … Last" under the paper title, from #+author/#+date.
class PaperMetaWidget extends WidgetType {
  constructor(meta) { super(); this.meta = meta; }
  eq(o) { return o.meta && o.meta.year === this.meta.year && o.meta.authors === this.meta.authors; }
  toDOM() {
    const el = document.createElement('span');
    el.className = 'cm-o-papermeta';
    if (this.meta.year) {
      const y = document.createElement('span');
      y.className = 'cm-o-pmyear'; y.textContent = this.meta.year;
      el.appendChild(y);
    }
    if (this.meta.year && this.meta.authors) {
      const d = document.createElement('span');
      d.className = 'cm-o-pmdot'; d.textContent = ' · ';
      el.appendChild(d);
    }
    if (this.meta.authors) {
      const a = document.createElement('span');
      a.className = 'cm-o-pmau'; a.textContent = this.meta.authors;
      el.appendChild(a);
    }
    return el;
  }
  ignoreEvent() { return false; }
}

class CheckWidget extends WidgetType {
  constructor(state) { super(); this.state = state; }
  eq(o) { return o.state === this.state; }
  toDOM(view) {
    const el = document.createElement('span');
    el.className = 'cm-o-box' + (this.state === 'X' ? ' on' : '');
    el.dataset.state = this.state; // drawn in CSS: □ / ☑ / ⊟
    el.setAttribute('role', 'checkbox');
    el.setAttribute('aria-checked', this.state === 'X' ? 'true' : 'false');
    el.addEventListener('mousedown', e => {
      e.preventDefault(); e.stopPropagation();
      if (view.state.readOnly) return;
      const pos = view.posAtDOM(el);
      const cur = view.state.doc.sliceString(pos, pos + 3);
      if (!/^\[[ xX-]\]$/.test(cur)) return;
      view.dispatch({ changes: { from: pos + 1, to: pos + 2, insert: /[xX]/.test(cur[1]) ? ' ' : (view.state.facet(liveOptions).md ? 'x' : 'X') }, userEvent: 'input.toggle' });
    });
    return el;
  }
  ignoreEvent() { return true; }
}

class ImageWidget extends WidgetType {
  constructor(url, alt, caption) { super(); this.url = url; this.alt = alt; this.caption = caption || ''; }
  eq(o) { return o.url === this.url && o.caption === this.caption; }
  toDOM(view) {
    const el = document.createElement('span');
    el.className = 'cm-o-img' + (this.caption ? ' has-cap' : '');
    const capHTML = this.caption ? previewHTML(this.caption, false) || esc(this.caption) : '';
    el.addEventListener('click', e => {
      if (e.target.tagName !== 'IMG') return;
      e.preventDefault(); e.stopPropagation();
      el.dispatchEvent(new CustomEvent('acp-figure', { bubbles: true, detail: { src: this.url, alt: this.alt, captionHTML: capHTML } }));
    });
    if (this.caption) {
      const cap = document.createElement('span');
      cap.className = 'cm-o-figcap';
      cap.innerHTML = capHTML;
      queueMicrotask(() => el.appendChild(cap));
    }
    const img = document.createElement('img');
    img.alt = this.alt || '';
    img.decoding = 'async';
    img.loading = 'lazy';
    img.onload = () => view.requestMeasure();
    img.onerror = () => { el.classList.add('broken'); el.textContent = '⚠ ' + (this.alt || 'image not found'); view.requestMeasure(); };
    img.src = this.url;
    el.appendChild(img);
    return el;
  }
  ignoreEvent() { return false; }
}

// --------------------------------------------------------------- folding

function sectionEnd(state, n) {
  const inf = info(state);
  if (!inf || inf.kind[n] !== K.HEAD) return 0;
  const lvl = inf.level[n];
  let end = n;
  for (let i = n + 1; i <= inf.n; i++) { if (inf.kind[i] === K.HEAD && inf.level[i] <= lvl) break; end = i; }
  return end;
}

const headingFold = foldService.of((state, from) => {
  const line = state.doc.lineAt(from);
  const end = sectionEnd(state, line.number);
  if (end <= line.number) return null;
  return { from: line.to, to: state.doc.line(end).to };
});

export function toggleFoldAt(view, line) {
  let found = null;
  foldedRanges(view.state).between(line.to, line.to, (a, b) => { if (a === line.to) found = { from: a, to: b }; });
  if (found) { view.dispatch({ effects: unfoldEffect.of(found) }); return true; }
  const r = foldable(view.state, line.from, line.to);
  if (r) { view.dispatch({ effects: foldEffect.of(r) }); return true; }
  return false;
}

const folding = codeFolding({
  placeholderDOM(view, onclick) {
    const el = document.createElement('span');
    el.className = 'cm-o-ell';
    el.textContent = ' ⋯';
    el.setAttribute('aria-label', 'Unfold');
    el.addEventListener('mousedown', e => { e.preventDefault(); });
    el.addEventListener('click', e => { e.preventDefault(); onclick(e); });
    return el;
  },
});

// ------------------------------------------------------------ inline parse

const IMG_EXT = /\.(png|jpe?g|gif|webp|svg)$/i;
const ORG_EMPH = [['*', 'cm-o-b'], ['/', 'cm-o-i'], ['_', 'cm-o-u'], ['+', 'cm-o-s']];
const emphRe = c => { const e = c.replace(/[*+/]/g, '\\$&'); return new RegExp('(^|[\\s\\-({\'"\\u2018\\u201c])' + e + '([^\\s' + e + '](?:[^' + e + ']*?[^\\s' + e + '])?)' + e + '(?=[\\s\\-.,;:!?\'")}\\]\\u2019\\u201d]|$)', 'g'); };
const ORG_EMPH_RE = ORG_EMPH.map(([c, cls]) => [emphRe(c), cls]);

// Protected spans (no emphasis inside): [regex, type]. Order = priority
// when two candidates start at the same column.
const CITE_ATOM = String.raw`\[\[?\s*cite(?:\/[\w/-]+)?:[^\]\n]+\]\]?|(?<![\w@\[])cite:@[\w][\w.:\/-]*[\w]`;
const ORG_SPANS = [
  [new RegExp(String.raw`(?:\^\{\s*)?(?:` + CITE_ATOM + String.raw`)(?:\s*(?:,|;|--|–)\s*(?:` + CITE_ATOM + String.raw`))*(?:\s*\})?`, 'g'), 'citegrp'],
  [/<<([^<>\n]+)>>/g, 'target'],
  [/\\\((.+?)\\\)/g, 'math'],
  [/\\\[(.+?)\\\]/g, 'dmath'],
  [/\$\$(.+?)\$\$/g, 'dmath'],
  [/(?<![\\$\w])\$(?=[^\s$])((?:[^$\n\\]|\\.)*?[^\s$\\]|[^\s$\\])\$(?![\w$])/g, 'math'],
  [/\[\[((?:[^\]\\]|\\.)+)\](?:\[(.*?)\])?\]/g, 'link'],
  [/(?<=^|[\s\-({'"])=([^\s=](?:[^=]*?[^\s=])?)=(?=[\s\-.,;:!?'")}\]]|$)/g, 'verb'],
  [/(?<=^|[\s\-({'"])~([^\s~](?:[^~]*?[^\s~])?)~(?=[\s\-.,;:!?'")}\]]|$)/g, 'code'],
  [/<\d{4}-\d\d-\d\d[^>\n]*>(?:--<\d{4}-\d\d-\d\d[^>\n]*>)?/g, 'date'],
  [/\[\d{4}-\d\d-\d\d[^\]\n]*\](?:--\[\d{4}-\d\d-\d\d[^\]\n]*\])?/g, 'idate'],
  [/\[cite(?:\/[\w/-]+)?:([^\]]+)\]/g, 'cite'],
  [/\[fn:[\w-]*(?::[^\]]*)?\]/g, 'fn'],
  [/\[\d+\/\d+\]|\[\d+%\]/g, 'cookie'],
  [/\bhttps?:\/\/[^\s<>\]\[)]*[^\s<>\]\[).,;:!?'"]/g, 'url'],
];
const MD_SPANS = [
  [/(`+)(.+?)\1/g, 'mdcode'],
  [/\\\((.+?)\\\)/g, 'math'],
  [/\\\[(.+?)\\\]/g, 'dmath'],
  [/\$\$(.+?)\$\$/g, 'dmath'],
  [/(?<![\\$\w])\$(?=[^\s$])((?:[^$\n\\]|\\.)*?[^\s$\\]|[^\s$\\])\$(?![\w$])/g, 'math'],
  [/!\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g, 'mdimg'],
  [/\[([^\]]+)\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g, 'mdlink'],
  [/<(https?:\/\/[^>\s]+)>/g, 'autolink'],
  [/\bhttps?:\/\/[^\s<>\]\[)]*[^\s<>\]\[).,;:!?'"]/g, 'url'],
];
const MD_EMPH = [
  [/\*\*(?=\S)(.+?)(?<=\S)\*\*/g, 'cm-o-b', 2],
  [/__(?=\S)(.+?)(?<=\S)__/g, 'cm-o-b', 2],
  [/~~(?=\S)(.+?)(?<=\S)~~/g, 'cm-o-s', 2],
  [/(?<![*\w\\])\*(?=[^\s*])(.+?)(?<=[^\s*])\*(?![*\w])/g, 'cm-o-i', 1],
  [/(?<![_\w\\])_(?=[^\s_])(.+?)(?<=[^\s_])_(?![_\w])/g, 'cm-o-i', 1],
];

const hide = Decoration.replace({});
const noSample = Decoration.mark({ class: 'cm-o-ns' });
const markCache = new Map();
function mark(cls, attrs) {
  if (attrs) return Decoration.mark({ class: cls, attributes: attrs });
  let d = markCache.get(cls);
  if (!d) { d = Decoration.mark({ class: cls }); markCache.set(cls, d); }
  return d;
}
const lineCache = new Map();
function lineDeco(cls, d, li) {
  const key = cls + '|' + d + '|' + li;
  let x = lineCache.get(key);
  if (!x) {
    const style = (d ? '--d:' + d + ';' : '') + (li ? '--li:' + li + 'em;' : '');
    x = Decoration.line({ class: cls, attributes: style ? { style } : undefined });
    lineCache.set(key, x);
  }
  return x;
}

function collectSpans(text, table) {
  const c = [];
  table.forEach(([re, type], pri) => {
    re.lastIndex = 0;
    let m;
    while ((m = re.exec(text))) {
      if (m[0].length === 0) { re.lastIndex++; continue; }
      c.push({ a: m.index, b: m.index + m[0].length, type, m, pri });
    }
  });
  c.sort((x, y) => x.a - y.a || x.pri - y.pri);
  const out = [];
  let end = 0;
  for (const s of c) if (s.a >= end) { out.push(s); end = s.b; }
  return out;
}

function resolveImg(opts, target) {
  return opts.resolveImage ? opts.resolveImage(target) : null;
}

// Pushes decorations for text (a line or part of one) starting at doc offset base.
// dashes=false skips the --/--- substitution (title and date keyword lines).
function inline(text, base, out, opts, dashes) {
  const md = opts.md;
  const spans = collectSpans(text, md ? MD_SPANS : ORG_SPANS);
  for (const s of spans) {
    const a = base + s.a, b = base + s.b, m = s.m;
    switch (s.type) {
      case 'math': {
        const src = md || !m[0].startsWith('\\(') ? m[1] : m[1];
        out.push(Decoration.replace({ widget: new MathWidget(src, false, false) }).range(a, b)); break;
      }
      case 'dmath': out.push(Decoration.replace({ widget: new MathWidget(m[1], true, false) }).range(a, b)); break;
      case 'link': {
        const target = m[1], desc = m[2];
        const img = !desc && IMG_EXT.test(target.replace(/::.*$/, '')) ? resolveImg(opts, target) : null;
        if (img) { out.push(Decoration.replace({ widget: new ImageWidget(img, target.replace(/^file:/, ''), opts.caption || '') }).range(a, b)); break; }
        if (desc && desc.length) {
          const da = a + 2 + target.length + 2;
          out.push(hide.range(a, da));
          out.push(mark('cm-o-link', { 'data-href': target }).range(da, da + desc.length));
          out.push(hide.range(da + desc.length, b));
        } else {
          const pre = /^file:/.test(target) ? 5 : 0;
          out.push(hide.range(a, a + 2 + pre));
          out.push(mark('cm-o-link', { 'data-href': target }).range(a + 2 + pre, b - 2));
          out.push(hide.range(b - 2, b));
        }
        break;
      }
      case 'verb': case 'code': case 'mdcode': {
        const k = s.type === 'mdcode' ? m[1].length : 1;
        if (b - a <= 2 * k) break;
        out.push(hide.range(a, a + k));
        out.push(mark(s.type === 'verb' ? 'cm-o-verb' : 'cm-o-code').range(a + k, b - k));
        out.push(hide.range(b - k, b));
        break;
      }
      case 'date': out.push(mark('cm-o-date').range(a, b)); break;
      case 'idate': out.push(mark('cm-o-date cm-o-idate').range(a, b)); break;
      case 'cite': out.push(mark('cm-o-cite').range(a, b)); break;
      case 'target': out.push(hide.range(a, b)); break;
      case 'citegrp': {
        const pi = opts.paper;
        const keys = [...m[0].matchAll(CITE_KEY_RE)].map(k => k[1].replace(/[.,;]+$/, ''));
        const items = keys.map(k => ({ key: k, n: pi ? pi.num.get(k) : null, text: pi && pi.refs.get(k) ? pi.refs.get(k).text : '' }));
        const ranged = /\]\s*(--|–)\s*\[/.test(m[0]);
        out.push(Decoration.replace({ widget: new CiteWidget(citeLabel(items.map(i => i.n), ranged), items) }).range(a, b));
        break;
      }
      case 'fn': out.push(mark('cm-o-fn').range(a, b)); break;
      case 'cookie': out.push(mark('cm-o-cookie').range(a, b)); break;
      case 'url': out.push(mark('cm-o-link', { 'data-href': m[0] }).range(a, b)); break;
      case 'autolink': out.push(hide.range(a, a + 1)); out.push(mark('cm-o-link', { 'data-href': m[1] }).range(a + 1, b - 1)); out.push(hide.range(b - 1, b)); break;
      case 'mdimg': {
        const img = resolveImg(opts, m[2]);
        if (img) out.push(Decoration.replace({ widget: new ImageWidget(img, m[1]) }).range(a, b));
        break;
      }
      case 'mdlink': {
        const da = a + 1, db = da + m[1].length;
        out.push(hide.range(a, da));
        out.push(mark('cm-o-link', { 'data-href': m[2] }).range(da, db));
        out.push(hide.range(db, b));
        break;
      }
    }
  }
  // Emphasis on the text with protected spans masked out, so markers inside
  // math, code or links never count but emphasis may wrap them.
  let masked = text;
  if (spans.length) {
    const arr = text.split('');
    for (const s of spans) for (let i = s.a; i < s.b; i++) arr[i] = 'x';
    masked = arr.join('');
  }
  if (md) {
    for (const [re, cls, k] of MD_EMPH) {
      re.lastIndex = 0;
      let m;
      while ((m = re.exec(masked))) {
        const a = base + m.index, b = a + m[0].length;
        out.push(hide.range(a, a + k), mark(cls).range(a + k, b - k), hide.range(b - k, b));
        masked = masked.slice(0, m.index) + 'x'.repeat(k) + m[1] + 'x'.repeat(k) + masked.slice(m.index + m[0].length);
      }
    }
  } else {
    for (const [re, cls] of ORG_EMPH_RE) {
      re.lastIndex = 0;
      let m;
      while ((m = re.exec(masked))) {
        const a = base + m.index + m[1].length, b = base + m.index + m[0].length;
        out.push(hide.range(a, a + 1), mark(cls).range(a + 1, b - 1), hide.range(b - 1, b));
        // Mask the matched region so dashes inside emphasis stay literal.
        masked = masked.slice(0, m.index) + 'x'.repeat(m[0].length) + masked.slice(m.index + m[0].length);
        re.lastIndex = m.index + m[0].length - 1; // the closing marker may precede the next match
      }
    }
  }
  // Org special strings: -- as an en dash, --- as an em dash, outside code,
  // verbatim, math, emphasis, tables and #+ lines (tables/#+/HR never reach
  // here; code/verbatim/math/emphasis are masked above). Raw at the caret,
  // because raw lines do not run inline.
  if (dashes !== false && !md) {
    const re = /---|--/g;
    let m;
    while ((m = re.exec(masked))) {
      out.push(Decoration.replace({ widget: new LabelWidget(m[0].length === 3 ? '—' : '–', 'cm-o-dash') }).range(base + m.index, base + m.index + m[0].length));
    }
  }
}

// Live preview of a raw line's math (org-fragtog), rendered under the line.
function previewHTML(text, md) {
  const spans = collectSpans(text, md ? MD_SPANS : ORG_SPANS).filter(s => s.type === 'math' || s.type === 'dmath');
  if (!spans.length) return '';
  let html = '', at = 0;
  for (const s of spans) {
    html += esc(text.slice(at, s.a)) + mathHTML(s.m[1], s.type === 'dmath');
    at = s.b;
  }
  return html + esc(text.slice(at));
}

// ------------------------------------------------------ paper structure
// One cheap pass per document: the numbered '* References' list
// ("N. <<key>> text"), citation numbers by first appearance when a key has
// no reference entry, figure captions (a '#+caption:' block above an image
// link, shown under the image instead) and property-drawer extents.
const paperCache = new WeakMap();
const CITE_KEY_RE = /@([\w][\w.:\/-]*[\w])/g;

// Shorten an author list the same way the Read cards do: first … last when
// there are more than three (or the list already carries an ellipsis).
function shortenAuthors(raw) {
  raw = (raw || '').trim();
  if (!raw) return '';
  let ellipsis = false;
  const names = [];
  for (let part of raw.split(',')) {
    part = part.trim();
    if (!part) continue;
    const lp = part.toLowerCase();
    if (part.includes('…') || part.includes('...') || lp === 'et al.' || lp === 'et al' || lp === 'etc.') { ellipsis = true; continue; }
    names.push(part.replace(/…/g, '').trim());
  }
  if (!names.length) return raw;
  if (names.length === 1) return names[0];
  if (ellipsis || names.length > 3) return names[0] + ' … ' + names[names.length - 1];
  return names.join(', ');
}

// year · shortened authors for a paper, from its #+author (the year lives in
// the "(2025; venue)" chip) with #+date as a fallback for the year.
function paperMeta(inf) {
  const author = (inf.author || '').trim();
  if (!author) return null;
  let year = (author.match(/\b(19|20)\d{2}\b/) || [null])[0];
  if (!year && inf.date) year = (inf.date.match(/\b(19|20)\d{2}\b/) || [null])[0];
  let authors = author;
  const ci = authors.indexOf(' (');
  if (ci > 0) authors = authors.slice(0, ci).trim();
  if (!authors) return null;
  return { year: year || '', authors: shortenAuthors(authors) };
}

function paperInfo(doc) {
  let p = paperCache.get(doc);
  if (p) return p;
  p = { refs: new Map(), num: new Map(), capFor: new Map(), capLines: new Set(), drawer: new Map() };
  const n = doc.lines;
  let next = 1, capStart = 0, capText = [], dStart = 0;
  for (let i = 1; i <= n; i++) {
    const t = doc.line(i).text;
    const rm = /^\s*(\d+)[.)]\s+<<([^<>]+)>>\s*(.*)$/.exec(t);
    if (rm) { p.refs.set(rm[2], { n: +rm[1], text: rm[3] }); continue; }
    // drawers: :PROPERTIES: … :END:
    if (/^\s*:[A-Za-z_]+:\s*$/.test(t) && !dStart && !/^\s*:END:\s*$/i.test(t)) dStart = i;
    else if (dStart && /^\s*:END:\s*$/i.test(t)) { for (let j = dStart; j <= i; j++) p.drawer.set(j, [dStart, i]); dStart = 0; }
    else if (dStart && !/^\s*:[^:\s]+:/.test(t)) dStart = 0;
    // captions
    const cm = /^\s*#\+caption:\s*(.*)$/i.exec(t);
    if (cm) { capStart = i; capText = [cm[1]]; continue; }
    if (capStart) {
      if (/^\s*\[\[[^\]]+\]\]\s*$/.test(t)) {
        for (let j = capStart; j < i; j++) p.capLines.add(j);
        p.capFor.set(i, capText.join(' ').replace(/\\\\\s*/g, ' — ').replace(/\s+/g, ' ').trim());
        capStart = 0; continue;
      }
      if (/^\s*<<[^<>]+>>\s*$/.test(t) || /^\s*#\+/.test(t)) continue;
      if (!t.trim()) { capStart = 0; continue; }
      capText.push(t.trim());
    }
  }
  // number keys cited before any reference list exists (first appearance)
  const text = doc.toString();
  const seen = new Set();
  for (const m of text.matchAll(/cite(?:\/[\w/-]+)?:([^\]\n]+)/g)) for (const k of m[1].matchAll(CITE_KEY_RE)) {
    const key = k[1].replace(/[.,;]+$/, '');
    if (seen.has(key)) continue;
    seen.add(key);
    if (!p.refs.has(key)) p.num.set(key, next++);
  }
  if (p.refs.size) { p.num.clear(); for (const [k, r] of p.refs) p.num.set(k, r.n); let mx = Math.max(...[...p.refs.values()].map(r => r.n)); for (const k of seen) if (!p.num.has(k)) p.num.set(k, ++mx); }
  paperCache.set(doc, p);
  return p;
}

// Captions are shown as plain text (+ math): citations become [n], org
// emphasis markers and links lose their syntax.
function captionText(s, pi) {
  s = s.replace(ORG_SPANS[0][0], g => {
    const keys = [...g.matchAll(CITE_KEY_RE)].map(k => k[1].replace(/[.,;]+$/, ''));
    return citeLabel(keys.map(k => pi.num.get(k)), /\]\s*(--|–)\s*\[/.test(g));
  });
  s = s.replace(/\[\[[^\]]+\]\[([^\]]*)\]\]/g, '$1').replace(/\[\[([^\]]+)\]\]/g, '$1');
  // emphasis outside math
  return s.split(/(\\\(.*?\\\))/).map((part, i) => i % 2 ? part : part.replace(/(^|[\s(])([*/_+])([^\s*/_+](?:[^*/_+]*?[^\s*/_+])?)\2(?=[\s.,;:)]|$)/g, '$1$3')).join('');
}

// cite cluster → "[1,2]" / "[1–5]" superscript; tap emits 'acp-cite'.
function citeLabel(nums, ranged) {
  const ns = nums.filter(x => x != null);
  if (!ns.length) return '[?]';
  if (ranged && ns.length === 2 && ns[1] > ns[0]) return '[' + ns[0] + '–' + ns[1] + ']';
  return '[' + ns.join(',') + ']';
}
class CiteWidget extends WidgetType {
  constructor(label, items) { super(); this.label = label; this.items = items; }
  eq(o) { return o.label === this.label; }
  toDOM() {
    const el = document.createElement('sup');
    el.className = 'cm-o-citen';
    el.textContent = this.label;
    const fire = e => {
      e.preventDefault(); e.stopPropagation();
      el.dispatchEvent(new CustomEvent('acp-cite', { bubbles: true, detail: { items: this.items } }));
    };
    el.addEventListener('click', fire);
    el.addEventListener('mousedown', e => { e.preventDefault(); e.stopPropagation(); });
    return el;
  }
  ignoreEvent() { return true; }
}

// ---------------------------------------------------------- line decorator

const LIST_ORG = /^(\s*)([-+]|\*(?=\s)|\d+[.)])(\s+)(\[[ xX-]\](?=\s|$))?/;
const LIST_MD = /^(\s*)([-+*]|\d+[.)])(\s+)(\[[ xX]\](?=\s|$))?/;

function decorateLine(line, inf, raw, out, opts) {
  const n = line.number, k = inf.kind[n], text = line.text, from = line.from;
  const md = opts.md;
  let cls = KIND_CLASS[k] || 'cm-o-p';
  let d = inf.depth[n];
  if (k === K.HEAD) {
    const lvl = inf.level[n];
    cls += ' cm-o-h' + Math.min(lvl, 4);
    d = md ? 0 : lvl - 1;
    if (!raw && !md) { const hm = inf.headRe.exec(text); if (hm && hm[3] && inf.done.has(hm[3])) cls += ' cm-o-done'; }
  }
  if ((k === K.QUOTE && inf.extra[n]) || ((k === K.BEGIN || k === K.END) && inf.extra[n])) cls += ' cm-o-qblk';
  if (raw) cls += ' cm-o-raw';
  // Metadata keyword lines (#+startup:, #+source:, #+filetags:, #+provenance: …)
  // are hidden unless the caret is on them; #+title: and #+date: stay.
  const pi = opts.paper;
  const dr = pi && !md ? pi.drawer.get(n) : null;
  const drawerOpen = dr && opts.rawSet && [...Array(dr[1] - dr[0] + 1).keys()].some(o => isRaw(opts.rawSet, dr[0] + o));
  const hideLine = !md && pi && !raw && ((pi.capLines.has(n)) || (dr && !drawerOpen) || /^\s*<<[^<>]+>>\s*$/.test(text));
  const hideMeta = (!md && (k === K.KEY || k === K.FILETAGS) && !/^\s*#\+begin_/i.test(text) && !/^\s*#\+caption:/i.test(text)) || hideLine;
  if (hideMeta && !raw) {
    out.push(lineDeco('cm-o-hidden', 0, 0).range(from));
    if (line.to > from) out.push(hide.range(from, line.to));
    return;
  }
  // List items get a hanging indent so wrapped lines align with the text.
  let li = 0;
  if (k === K.TEXT) {
    const lm = (md ? LIST_MD : LIST_ORG).exec(text);
    if (lm) {
      li = lm[1].length * 0.27 + (/^[-+*]$/.test(lm[2]) ? 0.9 : lm[2].length * 0.42 + 0.22) + (lm[4] ? 1.5 : 0);
      li = Math.round(li * 20) / 20;
      cls += ' cm-o-li';
    }
  }
  out.push(lineDeco(cls, d, li).range(from));
  // CodeMirror samples short plain-text lines (≤ 20 chars, no marks) to
  // estimate the height of every unrendered line. Headings, code, tables and
  // meta lines use other fonts and sizes, and sampling them made the height
  // estimate of a long paper flip by ±40% while scrolling. A no-op mark
  // takes them out of the sample.
  if (k !== K.TEXT && text.length && text.length <= 20) out.push(noSample.range(from, line.to));
  if (k === K.BODY || k === K.TABLE || k === K.DRAWER || k === K.COMMENT || k === K.MATH || k === K.KEY) return;
  if (raw) {
    if (k === K.TEXT || k === K.HEAD || k === K.QUOTE || k === K.TITLE) {
      const h = previewHTML(text, md);
      if (h) out.push(Decoration.widget({ widget: new PreviewWidget(h), side: 1 }).range(line.to));
    }
    return;
  }
  if (!text.length) return;
  switch (k) {
    case K.HEAD: {
      const m = (md ? MD_HEAD : inf.headRe).exec(text);
      if (!m) return;
      const sa = from + m[1].length + m[2].length;
      out.push(Decoration.replace({ widget: new StarWidget(inf.level[n]) }).range(from, sa));
      if (md) {
        inline(m[3], sa, out, opts);
        if (m[4]) out.push(hide.range(sa + m[3].length, sa + m[3].length + m[4].length));
        return;
      }
      let p = sa;
      if (m[3]) { const ka = from + text.indexOf(m[3], m[1].length); out.push(mark('cm-o-kw cm-o-kw-' + m[3] + (inf.done.has(m[3]) ? ' cm-o-kwdone' : '')).range(ka, ka + m[3].length)); p = ka + m[3].length; }
      if (m[4]) { const pa = from + text.indexOf(m[4], p - from); out.push(mark('cm-o-prio').range(pa, pa + m[4].length)); p = pa + m[4].length; }
      const ta = from + text.indexOf(m[5], p - from);
      if (m[5]) inline(m[5], ta, out, opts);
      if (m[6]) { const ga = ta + m[5].length; out.push(Decoration.replace({ widget: new TagsWidget(m[6].trim()) }).range(ga, ga + m[6].length)); }
      return;
    }
    case K.TITLE: {
      const m = /^\s*#\+title:\s*/i.exec(text);
      out.push(hide.range(from, from + m[0].length));
      inline(text.slice(m[0].length), from + m[0].length, out, opts, false);
      if (!md) {
        if (!inf.dateLine && inf.filetags && inf.filetags.length) out.push(Decoration.widget({ widget: new FileTagsWidget(inf.filetags.join(':')) }).range(line.to));
        out.push(Decoration.widget({ widget: new AboutWidget(), side: 1 }).range(line.to));
        if (opts.paperMeta) out.push(Decoration.widget({ widget: new PaperMetaWidget(opts.paperMeta), side: 1 }).range(line.to));
      }
      return;
    }
    case K.DATE: {
      const m = /^\s*#\+date:\s*/i.exec(text);
      const a = m ? m[0].length : 0;
      if (a) out.push(hide.range(from, from + a));
      inline(text.slice(a), from + a, out, opts, false);
      if (inf.filetags && inf.filetags.length) out.push(Decoration.widget({ widget: new FileTagsWidget(inf.filetags.join(':')), side: 1 }).range(line.to));
      return;
    }
    case K.BEGIN: {
      const m = md ? /^\s*(?:`{3,}|~{3,})\s*([\w+#.-]*)/.exec(text) : /^\s*#\+begin_(\S+)\s*(\S*)/i.exec(text);
      const label = md ? (m[1] || 'code') : (/^src$/i.test(m[1]) ? (m[2] || 'src') : m[1].toLowerCase());
      out.push(Decoration.replace({ widget: new LabelWidget(label, 'cm-o-blklabel') }).range(from, line.to));
      return;
    }
    case K.END: out.push(hide.range(from, line.to)); return;
    case K.HR: out.push(hide.range(from, line.to)); return;
    case K.QUOTE: {
      if (md) {
        const m = /^\s{0,3}>\s?/.exec(text);
        out.push(hide.range(from, from + m[0].length));
        inline(text.slice(m[0].length), from + m[0].length, out, opts);
      } else inline(text, from, out, opts);
      return;
    }
    default: {
      let at = 0;
      const lm = (md ? LIST_MD : LIST_ORG).exec(text);
      if (lm) {
        const ba = from + lm[1].length;
        if (/^[-+*]$/.test(lm[2])) out.push(Decoration.replace({ widget: new LabelWidget('–', 'cm-o-bullet') }).range(ba, ba + 1));
        else out.push(mark('cm-o-num').range(ba, ba + lm[2].length));
        at = lm[0].length;
        if (lm[4]) {
          const ca = from + lm[1].length + lm[2].length + lm[3].length;
          out.push(Decoration.replace({ widget: new CheckWidget(lm[4][1].toUpperCase()) }).range(ca, ca + 3));
          if (/[xX]/.test(lm[4][1]) && line.to > ca + 3) out.push(mark('cm-o-checked').range(ca + 3, line.to));
        }
        if (!md) {
          // Description list: term in bold, "::" shown as a muted colon,
          // the value after it rendered normally.
          const dm = /^(.*?\S)\s+::(\s|$)/.exec(text.slice(at));
          if (dm) {
            const tStart = from + at, tEnd = tStart + dm[1].length;
            out.push(mark('cm-o-dt').range(tStart, tEnd));
            const sep = /^(\s+)::(\s+|$)/.exec(text.slice(at + dm[1].length));
            if (sep) {
              const cs = from + at + dm[1].length + sep[1].length;
              if (cs > tEnd) out.push(hide.range(tEnd, cs));
              out.push(Decoration.replace({ widget: new LabelWidget(':', 'cm-o-dsep') }).range(cs, cs + 2));
              at = at + dm[1].length + sep[0].length;
            }
            inline(text.slice(at), from + at, out, opts);
            return;
          }
        }
      }
      if (!md) {
        const pre = /^\s*((?:(?:SCHEDULED|DEADLINE|CLOSED):\s*\S[^:]*?\s*)+)$/.exec(text);
        if (pre || /^\s*(SCHEDULED|DEADLINE|CLOSED):/.test(text)) {
          const re = /(SCHEDULED|DEADLINE|CLOSED):/g;
          let m;
          while ((m = re.exec(text))) out.push(mark('cm-o-plan').range(from + m.index, from + m.index + m[0].length));
        }
      }
      inline(text.slice(at), from + at, out, opts);
    }
  }
}

function buildDecorations(view) {
  const st = view.state, inf = info(st), raw = st.field(rawField), opts = st.facet(liveOptions);
  if (!inf) return Decoration.none;
  const pi = opts.md ? null : paperInfo(st.doc);
  const pm = (opts.md || !opts.paper) ? null : paperMeta(inf);
  const lopts = Object.assign({}, opts, { paper: pi, rawSet: raw, paperMeta: pm });
  const out = [];
  let last = 0;
  for (const { from, to } of view.visibleRanges) {
    let line = st.doc.lineAt(from);
    for (;;) {
      if (line.number > last) {
        try {
          let cap = pi && pi.capFor.get(line.number);
          if (cap) cap = captionText(cap, pi);
          decorateLine(line, inf, isRaw(raw, line.number), out, cap ? Object.assign({}, lopts, { caption: cap }) : lopts);
        } catch (e) { reportError(e); /* a bad line must not blank the view */ }
        last = line.number;
      }
      if (line.to >= to || line.number >= st.doc.lines) break;
      line = st.doc.line(line.number + 1);
    }
  }
  return Decoration.set(out, true);
}

function safeBuild(view) {
  try { return buildDecorations(view); } catch (e) { reportError(e); return Decoration.none; }
}

const livePlugin = ViewPlugin.fromClass(class {
  constructor(view) { this.decorations = safeBuild(view); }
  update(u) {
    if (u.docChanged || u.viewportChanged || u.state.field(rawField) !== u.startState.field(rawField) ||
        u.transactions.some(tr => tr.effects.some(e => e.is(forceRender) || e.is(foldEffect) || e.is(unfoldEffect))) ||
        u.state.facet(liveOptions) !== u.startState.facet(liveOptions)) {
      this.decorations = safeBuild(u.view);
    }
  }
}, { decorations: v => v.decorations });

// ------------------------------------------------------ display-math blocks

function mathBlockDecos(state) {
  const inf = info(state);
  if (!inf || !inf.math.length) return Decoration.none;
  const raw = state.field(rawField), out = [];
  for (const blk of inf.math) {
    const a = state.doc.line(blk.from), b = state.doc.line(blk.to);
    let src = state.doc.sliceString(a.from, b.to).trim();
    let m;
    if ((m = /^\\\[([\s\S]*)\\\]$/.exec(src)) || (m = /^\$\$([\s\S]*)\$\$$/.exec(src))) src = m[1];
    let rawHere = false;
    for (const r of raw) if (r[1] >= blk.from && r[0] <= blk.to) rawHere = true;
    if (rawHere) {
      out.push(Decoration.widget({ widget: new PreviewWidget(mathHTML(src, true)), side: 1, block: true }).range(b.to));
    } else {
      out.push(Decoration.replace({ widget: new MathWidget(src, true, true), block: true }).range(a.from, b.to));
    }
  }
  return Decoration.set(out, true);
}

const mathField = StateField.define({
  create: mathBlockDecos,
  update(v, tr) {
    if (tr.docChanged || tr.state.field(rawField) !== tr.startState.field(rawField)) return mathBlockDecos(tr.state);
    return v;
  },
  provide: f => EditorView.decorations.from(f),
});

// --------------------------------------------------------- links, anchors

const slug = s => s.toLowerCase().replace(/\[\[(?:[^\]]*)\]\[([^\]]*)\]\]/g, '$1').replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '');

export function headingTitle(text, md, re) {
  if (md) { const m = MD_HEAD.exec(text); return m ? m[3] : text; }
  const m = (re || ORG_HEAD).exec(text);
  return m ? m[5] : text.replace(/^\*+\s*/, '');
}

export function headings(state) {
  const inf = info(state), out = [];
  if (!inf) return out;
  for (let i = 1; i <= inf.n; i++) {
    if (inf.kind[i] !== K.HEAD) continue;
    const line = state.doc.line(i);
    const m = inf.md ? null : inf.headRe.exec(line.text);
    out.push({ level: inf.level[i], title: headingTitle(line.text, inf.md, inf.headRe).replace(/\[\[(?:[^\]]*)\]\[([^\]]*)\]\]/g, '$1').replace(/\[\[([^\]]*)\]\]/g, '$1'), kw: m && m[3] || '', pos: line.from, line: i });
  }
  return out;
}

// Finds the position an anchor points at: "*Heading" (org search option),
// "#custom-id" / "custom-id", a heading-slug (old export links, markdown
// #anchors), or a <<target>>.
export function findAnchor(state, anchor) {
  const inf = info(state);
  if (!inf || !anchor) return -1;
  let a = anchor.trim();
  const star = a.startsWith('*');
  a = a.replace(/^[*#]\s*/, '');
  const want = a.toLowerCase(), wantSlug = slug(a);
  const hs = headings(state);
  for (const h of hs) if (h.title.trim().toLowerCase() === want) return h.pos;
  for (const h of hs) if (slug(h.title) === wantSlug) return h.pos;
  if (!star) {
    const doc = state.doc;
    for (let i = 1; i <= inf.n; i++) {
      const t = doc.line(i).text;
      if (inf.kind[i] === K.DRAWER && new RegExp('^\\s*:CUSTOM_ID:\\s*' + a.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '\\s*$', 'i').test(t)) {
        for (let j = i; j >= 1; j--) if (inf.kind[j] === K.HEAD) return doc.line(j).from;
      }
      if (t.toLowerCase().includes('<<' + want + '>>')) return doc.line(i).from;
    }
  }
  for (const h of hs) if (wantSlug && slug(h.title).startsWith(wantSlug)) return h.pos;
  return -1;
}

export function revealPos(view, pos) {
  const effects = [];
  foldedRanges(view.state).between(0, view.state.doc.length, (a, b) => { if (a < pos && b >= pos) effects.push(unfoldEffect.of({ from: a, to: b })); });
  effects.push(EditorView.scrollIntoView(pos, { y: 'start', yMargin: 12 }));
  view.dispatch({ effects });
}

// Taps on rendered links: mousedown so the tap neither moves the caret
// nor opens the keyboard. onLink(target) is the app's handler.
function linkHandler(onLink) {
  return EditorView.domEventHandlers({
    // Reading (read-only): a tap on a heading folds or unfolds its section.
    click(e, view) {
      if (!view.state.readOnly) return false;
      const ln = e.target.closest && e.target.closest('.cm-line.cm-o-h');
      if (!ln || e.target.closest('.cm-o-link, .cm-o-citen')) return false;
      const pos = view.posAtDOM(ln);
      return toggleFoldAt(view, view.state.doc.lineAt(pos));
    },
    mousedown(e, view) {
      const a = e.target.closest && e.target.closest('.cm-o-link');
      if (!a || e.button !== 0) return false;
      e.preventDefault();
      if (onLink) onLink(a.getAttribute('data-href') || a.textContent, view);
      return true;
    },
  });
}

// --------------------------------------------------------------- export

export function orgLive({ md, resolveImage, onLink, onAbout, paper }) {
  const infoField = makeInfoField(!!md);
  return [
    infoField,
    infoFacet.of(infoField),
    liveOptions.of({ md: !!md, resolveImage, onAbout, paper: !!paper }),
    focusField,
    EditorView.focusChangeEffect.of((_s, focusing) => setFocus.of(focusing)),
    rawField,
    livePlugin,
    mathField,
    headingFold,
    folding,
    linkHandler(onLink),
  ];
}

export function isMathLine(state, n) { const inf = info(state); return !!inf && inf.kind[n] === K.MATH; }
export function isVerbatimLine(state, n) { const inf = info(state); return !!inf && (inf.kind[n] === K.BODY || inf.kind[n] === K.KEY || inf.kind[n] === K.DRAWER || inf.kind[n] === K.TABLE); }
export { forceRender };
