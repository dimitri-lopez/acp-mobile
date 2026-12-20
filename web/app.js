// app.js — acp-mobile UI: dashboard, chat, reports, document viewer, sheets.
(function () {
  'use strict';

  const $ = id => document.getElementById(id);
  const esc = AcpMd.escapeHTML;
  const isTouch = matchMedia('(pointer: coarse)').matches;

  // ---------------------------------------------------------------- utils

  async function api(path, body, method) {
    const opts = { method: method || 'POST', headers: {} };
    if (body !== undefined) { opts.headers['Content-Type'] = 'application/json'; opts.body = JSON.stringify(body); }
    const r = await fetch(path, opts);
    const t = await r.text();
    let j;
    try { j = JSON.parse(t); } catch (_) { j = { error: t.trim() }; }
    if (!r.ok) throw new Error((j && j.error) || r.statusText || ('HTTP ' + r.status));
    return j;
  }

  let toastTimer;
  function toast(msg, isErr) {
    const t = $('toast');
    t.textContent = msg;
    t.classList.toggle('err', !!isErr);
    t.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => t.classList.remove('show'), isErr ? 4000 : 2200);
  }

  // ~/.dropbox-hm/Dropbox is where Dropbox is mounted; show paths as opened.
  function shortPath(p) { return (p || '').replace(/^\/home\/[^/]+/, '~').replace(/^\/Users\/[^/]+/, '~').replace(/^~\/\.dropbox-hm\/Dropbox(?=\/|$)/, '~/Dropbox'); }
  function timeAgo(ms) {
    const s = Math.max(0, (Date.now() - ms) / 1000);
    if (s < 60) return 'now';
    if (s < 3600) return Math.floor(s / 60) + 'm';
    if (s < 86400) return Math.floor(s / 3600) + 'h';
    return Math.floor(s / 86400) + 'd';
  }
  function hash(s) { let h = 0; for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) | 0; return String(h); }
  function el(tag, cls, html) { const e = document.createElement(tag); if (cls) e.className = cls; if (html !== undefined) e.innerHTML = html; return e; }

  // -------------------------------------------------------------- viewport
  // Keep the app exactly as tall as the visual viewport so the composer
  // sits right above the on-screen keyboard.
  let maxVH = 0;
  function fitViewport() {
    const vv = window.visualViewport;
    const h = vv ? vv.height : window.innerHeight;
    maxVH = Math.max(maxVH, h, window.innerHeight);
    const root = document.documentElement.style;
    root.setProperty('--app-h', h + 'px');
    root.setProperty('--kb-open', h < maxVH - 120 ? '1' : '0');
    $('app').style.transform = vv && vv.offsetTop ? 'translateY(' + vv.offsetTop + 'px)' : '';
    if (state.view === 'chat' && atBottom) requestAnimationFrame(scrollToBottom);
  }
  if (window.visualViewport) {
    visualViewport.addEventListener('resize', fitViewport);
    visualViewport.addEventListener('scroll', fitViewport);
  }
  window.addEventListener('resize', fitViewport);
  window.addEventListener('resize', () => { clearTimeout(window._hsT); window._hsT = setTimeout(() => { markHS(inner); markHS($('doc-body')); }, 200); });
  window.addEventListener('orientationchange', () => { maxVH = 0; setTimeout(fitViewport, 300); });

  // ------------------------------------------------------- views & history
  // Views and sheets are history entries so Android's back gesture works.

  const state = { view: 'dash' };
  const VIEWS = ['dash', 'chat', 'reports', 'read', 'doc', 'edit'];

  // The org view: {view:'doc'|'edit', path[, anchor]} both open the live
  // view; {view:'doc', export:true} is the old Emacs-export reader.
  const isLiveDoc = st => st.view === 'edit' || (st.view === 'doc' && !st.export);
  const viewFor = st => st.view === 'chat' && !st.pid ? 'dash' : isLiveDoc(st) ? 'edit' : st.view;

  function showView(name) {
    for (const v of VIEWS) $(v).classList.toggle('active', v === name);
    if (name === 'edit' || name === 'doc') $(name).classList.remove('bar-hidden');
    state.view = name;
    if (typeof syncAskFab === "function") { try { syncAskFab(); hideSelBar(); } catch (_) { } }
  }

  function navigate(st, replace) {
    closeSheetNow();
    if (replace) history.replaceState(st, ''); else history.pushState(st, '');
    applyState(st);
  }

  // The view survives reloads (Android reclaiming the app, updates): the
  // last state is kept for a few hours and restored at boot.
  const LAST_KEY = 'acp-ui-last', LAST_TTL = 6 * 3600e3;
  function rememberState(st) {
    try {
      const keep = Object.assign({}, st); delete keep.sheet; delete keep.anchor; delete keep.figure;
      localStorage.setItem(LAST_KEY, JSON.stringify({ st: keep, t: Date.now(), dash: $('dash-list').scrollTop }));
    } catch (_) { }
  }
  function savedState() {
    try { const v = JSON.parse(localStorage.getItem(LAST_KEY) || 'null'); return v && Date.now() - v.t < LAST_TTL ? v : null; } catch (_) { return null; }
  }
  // The open chat's rendered history, so a reload shows it at once.
  const CSNAP_KEY = 'acp-chat-snap';
  function persistChatSnap() {
    if (state.view !== 'chat' || !chat.pid || chat.replaying || !inner.children.length) return;
    try {
      const html = inner.innerHTML;
      if (html.length > 600e3) return;
      const anchor = captureAnchor();
      localStorage.setItem(CSNAP_KEY, JSON.stringify({ pid: chat.pid, html, bottom: atBottom, scroll: thread.scrollTop, anchor, t: Date.now() }));
    } catch (_) { }
  }
  function restoreChatSnap(pid) {
    try {
      const v = JSON.parse(localStorage.getItem(CSNAP_KEY) || 'null');
      if (!v || v.pid !== pid || Date.now() - v.t > LAST_TTL || inner.children.length) return false;
      inner.innerHTML = v.html;
      if (v.anchor) restoreAnchor(v.anchor);
      else if (v.bottom) scrollToBottom(); else thread.scrollTop = v.scroll;
      chat.snapShown = true;
      return true;
    } catch (_) { return false; }
  }
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden') { rememberState(history.state || { view: state.view }); persistChatSnap(); } });
  window.addEventListener('pagehide', () => { rememberState(history.state || { view: state.view }); persistChatSnap(); });

  function applyState(st) {
    st = st || { view: 'dash' };
    rememberState(st);
    if (state.view === 'edit') { rdFlush(); if (edit.dirty) flushEdits(); }
    if (st.view !== 'chat' && chat.pid) disconnectChat();
    if (st.view === 'chat' && st.pid) {
      if (chat.pid !== st.pid) openChat(st.pid);
    } else if (isLiveDoc(st) && st.path) {
      // 'doc' and 'edit' are one org view (CodeMirror live preview).
      if (edit.path !== st.path) loadEdit(st.path, st.anchor, st);
      else { document.title = edit.title || edit.name || ''; rdSetMode(st); if (st.anchor) jumpEdit(st.anchor); refreshEditIfChanged(); }
    } else if (st.view === 'doc' && st.path) {
      // Fallback: the Emacs HTML export ({view:'doc', export:true}).
      if (docState.path !== st.path) loadDoc(st.path, st.anchor);
      else if (st.anchor) jumpToAnchor(st.anchor);
    } else if (st.view === 'reports') {
      loadReports();
    } else if (st.view === 'read') {
      loadRead();
    } else if (st.view === 'dash') {
      refreshSessions();
    }
    showView(st.view === 'chat' && !st.pid ? 'dash' : viewFor(st));
    if (st.view === 'dash') document.title = 'Home';
  }

  window.addEventListener('popstate', e => {
    const st = e.state || { view: 'dash' };
    if (openSheetId && !st.sheet) { hideSheet(); }
    if (st.sheet) return; // forward into a sheet entry: ignore
    if (viewFor(st) !== state.view || (st.view === 'chat' && st.pid !== chat.pid) || (isLiveDoc(st) && (st.path !== edit.path || st.anchor)) || (st.view === 'doc' && st.export && st.path !== docState.path)) applyState(st);
  });

  // ---------------------------------------------------------------- sheets

  let openSheetId = null;
  let confirmResolve = null; // pending confirmSheet resolution
  function openSheet(id) {
    if (openSheetId === id) return;
    if (openSheetId) hideSheet(); else history.pushState(Object.assign({}, history.state, { sheet: id }), '');
    openSheetId = id;
    $(id).classList.add('open');
    $('backdrop').classList.add('show');
  }
  function hideSheet() {
    if (!openSheetId) return;
    $(openSheetId).classList.remove('open');
    $('backdrop').classList.remove('show');
    const ae = document.activeElement;
    if (ae && $(openSheetId).contains(ae)) ae.blur();
    openSheetId = null;
    // A pending confirm resolves false on any dismiss path that is not its
    // action button (backdrop, grip, Cancel, Android back).
    if (confirmResolve) { const r = confirmResolve; confirmResolve = null; r(false); }
  }
  function closeSheet() {
    if (!openSheetId) return;
    if (history.state && history.state.sheet) history.back(); else hideSheet();
  }
  function closeSheetNow() {
    if (!openSheetId) return;
    hideSheet();
    if (history.state && history.state.sheet) history.replaceState(Object.assign({}, history.state, { sheet: undefined }), '');
  }
  $('backdrop').addEventListener('click', closeSheet);
  document.querySelectorAll('[data-close]').forEach(b => b.addEventListener('click', closeSheet));
  document.querySelectorAll('.sheet .grip').forEach(g => g.addEventListener('click', closeSheet));

  // In-app confirm sheet (theme tokens, blocky) replacing the browser
  // confirm(). Resolves true on the action button, false on any dismissal.
  function confirmSheet(opts) {
    if (confirmResolve) { const r = confirmResolve; confirmResolve = null; r(false); }
    $('confirm-title').textContent = opts.title || 'Confirm';
    $('confirm-body').textContent = opts.body || '';
    const act = $('confirm-action');
    act.textContent = opts.action || 'Confirm';
    act.className = 'btn ' + (opts.danger ? 'danger' : 'primary');
    return new Promise(resolve => {
      confirmResolve = resolve;
      openSheet('sheet-confirm');
    });
  }
  function answerConfirm(v) {
    if (!confirmResolve) return;
    const r = confirmResolve; confirmResolve = null;
    closeSheetNow();
    r(v);
  }
  $('confirm-action').addEventListener('click', () => answerConfirm(true));

  // -------------------------------------------------------------- sessions


  // Line icons (24px grid, stroke) instead of emoji/unicode glyphs, which
  // render inconsistently and look noisy on Android.
  const ICON_PATHS = {
    edit: '<path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/>',
    copy: '<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>',
    ext: '<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
    x: '<path d="M18 6 6 18"/><path d="M6 6l12 12"/>',
    info: '<circle cx="12" cy="12" r="9"/><path d="M12 16v-5"/><path d="M12 8h.01"/>',
    check: '<path d="M20 6 9 17l-5-5"/>',
    refresh: '<path d="M3 12a9 9 0 0 1 15-6.7L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-15 6.7L3 16"/><path d="M8 16H3v5"/>',
    flag: '<path d="M5 21V4h11l-2 4 2 4H5"/>',
    search: '<circle cx="11" cy="11" r="7"/><path d="m21 21-4.3-4.3"/>',
    list: '<path d="M9 6h12"/><path d="M9 12h12"/><path d="M9 18h12"/><path d="M4 6h.01"/><path d="M4 12h.01"/><path d="M4 18h.01"/>',
    file: '<path d="M14 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z"/><path d="M14 3v6h6"/>',
    right: '<path d="m9 18 6-6-6-6"/>',
    down: '<path d="m6 9 6 6 6-6"/>',
    plus: '<path d="M12 5v14"/><path d="M5 12h14"/>',
    term: '<path d="m5 17 5-5-5-5"/><path d="M12 19h7"/>',
    move: '<path d="M7 7h11l-3-3"/><path d="M17 17H6l3 3"/>',
    fetch: '<path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M5 21h14"/>',
    think: '<circle cx="6" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="18" cy="12" r="1"/>',
    dot: '<circle cx="12" cy="12" r="4" fill="currentColor" stroke="none"/>',
    ring: '<circle cx="12" cy="12" r="4.5"/>',
    inbox: '<path d="M22 12h-6l-2 3h-4l-2-3H2"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/>',
    markup: '<path d="M12 21s-6-5.6-6-11a6 6 0 0 1 12 0c0 5.4-6 11-6 11z"/><path d="M10 10h4"/>',
    export: '<path d="M14 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z"/><path d="M14 3v6h6"/><path d="M12 11v6"/><path d="m9 14 3 3 3-3"/>',
    fold: '<path d="m7 9 5 5 5-5"/>',
    keys: '<rect x="3" y="6" width="18" height="12" rx="2.5" fill="none" stroke="currentColor" stroke-width="2"/><path d="M7 10h.01M11 10h.01M15 10h.01M8 14h8" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"/>',
    up: '<path d="m6 15 6-6 6 6"/>',
    left: '<path d="m15 18-6-6 6-6"/>',
  };
  const GLYPH_ICON = { '✎': 'edit', '✐': 'edit', '⧉': 'copy', '❏': 'copy', '↗': 'ext', '✕': 'x', 'ⓘ': 'info', '✓': 'check',
    '↻': 'refresh', '↺': 'refresh', '⚑': 'flag', '⌕': 'search', '☰': 'list', '▤': 'file', '›': 'right', '▸': 'right', '▾': 'down',
    '+': 'plus', '●': 'dot', '○': 'ring', '$': 'term', '⇄': 'move', '⇣': 'fetch', '∴': 'think', '⌫': 'x', '◇': 'refresh', '•': 'dot' };
  const STATUS_ACK = /^\s*(⏩|⏸️?|⏹️?|⏳|⚠️?|✅|❌|📥|🔁|ℹ️?)\uFE0F?\s*/u;
  const STATUS_ICON = { '⏩': 'right', '⏸': 'ring', '⏸️': 'ring', '⏹': 'x', '⏹️': 'x', '⏳': 'think', '⚠': 'flag', '⚠️': 'flag',
    '✅': 'check', '❌': 'x', '📥': 'fetch', '🔁': 'refresh', 'ℹ': 'info', 'ℹ️': 'info' };
  // Session-list previews: Hermes status acks ("⏩ Steer queued for the
  // active turn: …") become a small text tag instead of an emoji.
  const ACK_TAGS = [[/^Steer queued for the active turn:\s*/i, 'Steered'], [/^Queued for the next turn:\s*/i, 'Queued'],
    [/^Interrupt(ed)?[^:]*:\s*/i, 'Stopped']];
  function rowPreview(text) {
    const m = STATUS_ACK.exec(text || '');
    if (!m) return mdInline(text);
    let rest = text.slice(m[0].length), tag = '';
    for (const [re, t] of ACK_TAGS) if (re.test(rest)) { tag = t; rest = rest.replace(re, ''); break; }
    return (tag ? '<span class="ack-tag">' + tag + '</span>' : '') + mdInline(rest);
  }
  function svgIcon(name, cls) {
    const p = ICON_PATHS[name];
    return p ? '<svg class="li' + (cls ? ' ' + cls : '') + '" viewBox="0 0 24 24" aria-hidden="true">' + p + '</svg>' : '';
  }
  function icoHTML(g) {
    if (!g) return '';
    if (ICON_PATHS[g]) return svgIcon(g);
    const n = GLYPH_ICON[g];
    return n ? svgIcon(n) : esc(g);
  }

  let sessions = [];
  let sessionsLoadedAt = 0;
  // The last /api/sessions response, mirrored to localStorage so the status
  // line and list paint instantly on boot (before the first fetch returns).
  const SESS_LS = 'acp-sessions-cache';

  function sessionName(s) {
    if (s.sessionTitle) return s.sessionTitle;
    if (s.bufferName) return s.bufferName;
    return (s.title || 'Agent') + ' @ ' + (s.project || s.pid);
  }
  function sessionMeta(s) {
    const agent = s.bufferName ? s.bufferName.replace(/ @ .*$/, '') : (s.title || 'agent');
    return [s.project || shortPath(s.cwd), agent].filter(Boolean).join(' · ');
  }
  function fingerprint(s) { return hash((s.lastAgent || '') + '|' + (s.lastUser || '')); }
  function viewedKey(s) { return 'acp-viewed-' + (s.sessionId || s.pid); }
  function markViewed(s) { if (s) localStorage.setItem(viewedKey(s), fingerprint(s)); }
  function isUnread(s) { return s.state === 'idle' && (s.lastAgent || s.lastUser) && localStorage.getItem(viewedKey(s)) !== fingerprint(s); }
  function needsYou(s) { return s.state === 'permission' || isUnread(s); }
  // The agent's last reply ends in a question: it is waiting on an answer.
  function asksQuestion(s) { return /\?\s*$/.test((s.lastAgent || '').trim()); }
  // Bell-worthy blockers only: a permission prompt or a question. Plain
  // unread replies do not count (they tint the pager dots instead).
  function blocker(s) { return s.state === 'permission' || (isUnread(s) && asksQuestion(s)); }
  function rank(s) { return s.state === 'permission' ? 0 : isUnread(s) ? 1 : s.state === 'working' ? 2 : 3; }
  function ordered() {
    return sessions.slice().sort((a, b) => rank(a) - rank(b) || sessionName(a).localeCompare(sessionName(b)) || a.pid - b.pid);
  }

  let refreshing = null;
  function refreshSessions() {
    if (refreshing) return refreshing;
    refreshing = api('api/sessions').then(d => {
      sessions = d.sessions || [];
      sessionsLoadedAt = Date.now();
      try { localStorage.setItem(SESS_LS, JSON.stringify({ sessions, at: sessionsLoadedAt })); } catch (_) { /* quota: best effort */ }
      // Whatever is open right now counts as read.
      if (chat.pid) markViewed(sessions.find(s => s.pid === chat.pid));
      renderDash();
      loadOpenWork();
      updateChatChrome();
      // A session the server now calls idle, open and busy with no live
      // stream for ~10s, had a turn without an end: clear the stale busy.
      if (state.view === 'chat' && chat.pid && chat.busy && !chat.replaying) {
        const s = sessions.find(x => x.pid === chat.pid);
        if (s && s.state === 'idle' && (!chat.streamAt || Date.now() - chat.streamAt > 10000)) { setBusy(false); renderBelt(); renderPad(); }
      }
      // Drop parked chats whose session is gone; prefetch the rest.
      for (const [pid, e] of parked) if (!sessions.some(s => s.pid === pid)) { parked.delete(pid); if (e.state.ws) { e.state.ws.onclose = null; e.state.ws.close(); } }
      prefetchAll();
    }).catch(err => {
      $('dash-sub').textContent = 'Error: ' + err.message;
    }).finally(() => { refreshing = null; });
    return refreshing;
  }

  // Live timers: the server reports no turn start, so a working session's
  // timer counts from when this tab first saw it working.
  const workingSince = new Map((() => { try { return JSON.parse(sessionStorage.getItem('acp-working-since') || '[]'); } catch (_) { return []; } })());
  const SETTLED_AFTER = 24 * 3600; // idle and untouched this long (s): folded under "Settled"
  let settledOpen = false, needsExpanded = false, dashTick = null;
  function agentOf(s) { return s.bufferName ? s.bufferName.replace(/ @ .*$/, '') : (s.title || 'Agent'); }
  function initials(name) {
    const w = String(name || '').replace(/[^\p{L}\p{N}]+/gu, ' ').trim().split(' ');
    return ((w[0] || '?')[0] + (w[1] ? w[1][0] : '')).toUpperCase();
  }
  // === pass-home: shared helpers ===
  // Inline markdown (bold, italics, code) for one-line previews.
  function mdInline(v) {
    let h = esc(v == null ? '' : String(v));
    h = h.replace(/`([^`\n]+)`/g, '<code>$1</code>');
    h = h.replace(/\*\*([^*\n]+)\*\*/g, '<b>$1</b>');
    h = h.replace(/(^|[\s(])\*([^*\s][^*\n]*)\*/g, '$1<i>$2</i>');
    h = h.replace(/(^|[\s(])_([^_\s][^_\n]*)_(?=[\s).,;:!?]|$)/g, '$1<i>$2</i>');
    return h;
  }
  // Real agent icons: Hermes' default avatar image, omp as a big serif π.
  function blobFor(name) {
    const n = String(name || '').toLowerCase();
    if (n.includes('hermes')) return '<span class="blob av hermes" aria-hidden="true"><img src="static/art/hermes-avatar.png" alt=""></span>';
    if (n.includes('omp')) return '<span class="blob av pi" aria-hidden="true">π</span>';
    return '<span class="blob" aria-hidden="true">' + esc(initials(name)) + '</span>';
  }
  // Last context % this device saw for a live session (from usage_update).
  function liveCtxPct(s) {
    if (!s || !s.sessionId) return null;
    try { const m = JSON.parse(localStorage.getItem('acp-ctx-pct') || '{}'); return typeof m[s.sessionId] === 'number' ? m[s.sessionId] : null; }
    catch (_) { return null; }
  }
  // === /pass-home: shared helpers ===

  // === pass2-home: previews and rows ===
  // One-line previews: shorten full file paths to their file name (kept as a
  // code span), hide raw `#+keyword:` text, and render inline markdown.
  // Callers already prefer the two-sentence status summary (s.summary).
  const PREVIEW_KEYWORD_RE = /(^|[^\w\/`])#\+[A-Za-z0-9_-]+:\s*/g;
  const PREVIEW_PATH_RE = /(^|[\s("])([~\/][~\w.\-\/]*\/)([\w.\-]+\.(?:org|md|txt|jsonl?|json|py|ts|jsx?|html?|css|sh|el|go|rs|c|cpp|nix|toml|ya?ml))(?![\w.\-\/])/g;
  function previewText(text) {
    let s = String(text == null ? '' : text);
    s = s.replace(PREVIEW_KEYWORD_RE, '$1');
    s = s.replace(PREVIEW_PATH_RE, '$1`$3`');
    // Paths already in code spans (files or directories): keep the last segment.
    s = s.replace(/`[~\/][^`\s]*\/([^`\/\s]+\/?)`/g, '`$1`');
    return rowPreview(s);
  }
  // Dropbox is mounted at ~/.dropbox-hm/Dropbox; show paths as opened
  // (~/Dropbox/...), which is also what the user types and reads.
  function openedPath(p) {
    p = shortPath(p || '');
    return p.replace(/^~\/\.dropbox-hm\/Dropbox\//, '~/Dropbox/');
  }
  // Small project chip for a row; used to disambiguate duplicate titles.
  function projectChip(s) {
    const p = (s && s.project) || '';
    if (!p || p === 'Other') return '';
    return '<span class="sproj">' + esc(p) + '</span>';
  }
  // A path with its last segment bold (directory chips in the New sheet).
  function boldLastSegment(p) {
    const parts = String(p || '').split('/');
    const last = parts.pop();
    return esc(parts.join('/') + (parts.length ? '/' : '')) + '<b>' + esc(last) + '</b>';
  }
  // === /pass2-home: previews and rows ===

  function clock(ms) {
    const t = Math.max(0, Math.floor(ms / 1000)), h = Math.floor(t / 3600), m = Math.floor(t % 3600 / 60), sec = t % 60;
    return (h ? h + ':' + String(m).padStart(2, '0') : m) + ':' + String(sec).padStart(2, '0');
  }
  function tickTimers() {
    const live = $('dash-list').querySelectorAll('.tm.live[data-since]');
    if (!live.length) { clearInterval(dashTick); dashTick = null; return; }
    if (state.view !== 'dash' || document.visibilityState !== 'visible') return;
    for (const e of live) e.textContent = clock(Date.now() - +e.dataset.since);
  }

  // === pass-home: status line (symbols + colour) ===
  // Words, not bare numbers: "7 unread · 1 working · Personal 62%". Zero
  // counts and the total are hidden; each part stays tappable (unread →
  // waiting sheet, pool → usage sheet).
  function dashStatus() {
    const sub = $('dash-sub');
    if (!sub) return;
    const ord = ordered();
    if (!ord.length) { sub.textContent = sessionsLoadedAt ? 'No sessions' : 'Loading…'; return; }
    const working = ord.filter(s => s.state === 'working').length;
    const unread = ord.filter(needsYou).length;
    const parts = [];
    if (unread) parts.push('<button type="button" class="st st-need" id="st-need" aria-label="' + unread + ' unread">' + unread + ' unread</button>');
    if (working) parts.push('<button type="button" class="st st-work" id="st-work" aria-label="' + working + ' working">' + working + ' working</button>');
    const mx = usMaxPct();
    if (mx && mx.pct >= 40) parts.push('<button type="button" class="st st-pool lv' + usLevel(mx.pct) + '" id="st-pool" aria-label="highest usage pool ' + usPct(mx.pct) + '">' + esc(mx.short || 'usage') + ' ' + usPct(mx.pct) + '</button>');
    sub.innerHTML = parts.join('<span class="st-sep">·</span>');
    const need = $('st-need'); if (need) need.addEventListener('click', e => { e.stopPropagation(); openWaiting(); });
    const work = $('st-work'); if (work) work.addEventListener('click', e => { e.stopPropagation(); $('dash-list').scrollTop = 0; });
    const pool = $('st-pool'); if (pool) pool.addEventListener('click', e => { e.stopPropagation(); usageSheet(); openSheet('sheet-usage'); if (!us.data) usageLoad(false); });
  }
  function usMaxPct() {
    let best = null;
    for (const p of (us.data && us.data.pools) || []) for (const l of p.limits || []) if (l && (best === null || l.pct > best.pct)) best = { pct: l.pct, pool: p, short: p.label };
    return best;
  }
  // === /pass-home: status line ===

  function renderDash() {
    const list = $('dash-live');
    const ord = ordered();
    const waiting = ord.filter(needsYou).length;
    const working = ord.filter(s => s.state === 'working').length;
    dashStatus();
    const now = Date.now();
    for (const s of ord) { if (s.state === 'working') { if (!workingSince.has(s.pid)) workingSince.set(s.pid, now); } else workingSince.delete(s.pid); }
    for (const pid of [...workingSince.keys()]) if (!ord.some(s => s.pid === pid)) workingSince.delete(pid);
    sessionStorage.setItem('acp-working-since', JSON.stringify([...workingSince]));
    list.textContent = '';
    hhMarkLive();
    if (!ord.length) {
      list.appendChild(el('div', 'section-h', 'Live'));
      list.appendChild(el('div', 'hh-empty-live', 'No live sessions. Start one with <i>New</i>, or resume one from History.'));
      return;
    }
    const needs = ord.filter(needsYou);
    if (needs.length) {
      list.appendChild(el('div', 'section-h needs', 'Needs you <span class="count">' + needs.length + '</span>'));
      const shown = needsExpanded ? needs : needs.slice(0, 3);
      for (const s of shown) list.appendChild(needsRow(s));
      if (!needsExpanded && needs.length > 3) {
        const more = el('button', 'needs-more', '+<span>' + (needs.length - 3) + '</span> more');
        more.type = 'button';
        more.addEventListener('click', e => { e.stopPropagation(); needsExpanded = true; renderDash(); });
        list.appendChild(more);
      }
    }
    const rest = ord.filter(s => !needsYou(s));
    if (rest.length) list.appendChild(el('div', 'section-h', 'Live <span class="count">' + rest.length + '</span>'));
    let live = rest.filter(s => s.state === 'working' || !s.lastActivity || now / 1000 - s.lastActivity < SETTLED_AFTER);
    let settled = rest.filter(s => !live.includes(s));
    if (!live.length) { live = settled; settled = []; }
    const groups = new Map();
    for (const s of live) { const k = agentOf(s); if (!groups.has(k)) groups.set(k, []); groups.get(k).push(s); }
    for (const [name, items] of groups) {
      const projects = [...new Set(items.map(s => s.project || '').filter(p => p && p !== 'Other'))];
      const titles = new Map();
      for (const s of items) titles.set(sessionName(s), (titles.get(sessionName(s)) || 0) + 1);
      list.appendChild(el('div', 'agent', blobFor(name) +
        '<span class="tag">' + esc(projects.join(' · ')) + '</span>'));
      const tree = el('div', 'tree');
      for (const s of items) tree.appendChild(sessionRow(s, titles.get(sessionName(s)) > 1));
      list.appendChild(tree);
    }
    if (settled.length) {
      const b = el('button', 'settled' + (settledOpen ? ' open' : ''), '<span>Settled · ' + settled.length + '</span><span class="chev">›</span>');
      b.type = 'button';
      b.addEventListener('click', () => { settledOpen = !settledOpen; renderDash(); });
      list.appendChild(b);
      if (settledOpen) {
        const tree = el('div', 'tree');
        for (const s of settled) tree.appendChild(sessionRow(s));
        list.appendChild(tree);
      }
    }
    if (workingSince.size && !dashTick) dashTick = setInterval(tickTimers, 1000);
  }

  function moreButton(s) {
    const more = el('button', 'icon-btn small more', '<svg><use href="#i-more"/></svg>');
    more.type = 'button';
    more.setAttribute('aria-label', 'Session actions');
    more.addEventListener('click', e => { e.stopPropagation(); sessionActions(s); });
    return more;
  }

  // Needs-you compact row (pass2-home): a History-style row — title · status
  // line · age — with a coloured dot for permission prompts (they sort first)
  // and the agent avatar + project chip instead of "Hermes Agent" text. Tap
  // opens the chat; swipe left marks read; ⋯ keeps the mark-read fallback.
  function needsRow(s) {
    const r = el('div', 'srow nrow');
    r.setAttribute('role', 'button');
    const perm = s.state === 'permission';
    const preview = s.summary || s.lastAgent || (s.lastUser ? 'You: ' + s.lastUser : (perm ? 'Permission requested. Answer in the chat.' : ''));
    const stateIco = perm ? '<span class="st-dot warn" aria-label="permission"></span>' :
      '<span class="st-flag" aria-label="needs you">' + svgIcon('flag') + '</span>';
    r.innerHTML = stateIco + blobFor(agentOf(s)) +
      '<div class="body"><div class="t">' + esc(sessionName(s)) + projectChip(s) + '</div>' +
      (preview ? '<div class="p">' + previewText(preview) + '</div>' : '') + '</div>' +
      (s.lastActivity ? '<span class="tm">' + timeAgo(s.lastActivity * 1000) + '</span>' : '');
    r.appendChild(moreButton(s));
    r.addEventListener('click', () => navigate({ view: 'chat', pid: s.pid }));
    if (!perm) {
      Gestures.hswipe(r, {
        start() { return true; },
        move(dx) { r.style.transform = 'translateX(' + Math.min(0, dx) + 'px)'; },
        end(dx, vx) {
          r.style.transition = 'transform .15s ease';
          r.style.transform = '';
          const done = dx < -64 || vx < -0.5;
          if (done) { markViewed(s); renderDash(); }
          else setTimeout(() => { r.style.transition = ''; }, 200);
        },
      });
    }
    return r;
  }

  // Session tree row (pass-home): title, state, context %, age and a one-line
  // preview (the cached session status when present, else the last reply).
  // The cwd/project stays inside the session; showProj adds the project chip
  // when duplicate titles in a group need disambiguation.
  function sessionRow(s, showProj) {
    const r = el('div', 'srow');
    r.setAttribute('role', 'button');
    const working = s.state === 'working';
    const perm = s.state === 'permission';
    const preview = s.summary || s.lastAgent || (s.lastUser ? 'You: ' + s.lastUser : working ? 'Working…' : '');
    const since = workingSince.get(s.pid);
    const pct = liveCtxPct(s);
    let stateIco = '';
    if (working) stateIco = '<span class="dot"></span>';
    else if (perm || isUnread(s)) stateIco = '<span class="st-flag" aria-label="needs you">' + svgIcon('flag') + '</span>';
    r.innerHTML = stateIco + '<div class="body"><div class="t">' + esc(sessionName(s)) + (showProj ? projectChip(s) : '') + '</div>' +
      (preview ? '<div class="p">' + previewText(preview) + '</div>' : '') + '</div>' +
      '<span class="meta">' + (pct != null ? '<span class="ctx lv' + usLevel(pct) + '">' + Math.round(pct) + '%</span>' : '') +
      (s.lastActivity ? '<span class="tm">' + timeAgo(s.lastActivity * 1000) + '</span>' : '') + '</span>';
    r.appendChild(moreButton(s));
    r.addEventListener('click', () => navigate({ view: 'chat', pid: s.pid }));
    return r;
  }

  function sessionActions(s) {
    menuRows(sessionName(s), [
      { ico: '›', label: 'Open', act: () => navigate({ view: 'chat', pid: s.pid }) },
      s.state !== 'permission' && isUnread(s) && { ico: '✓', label: 'Mark read', act: () => { markViewed(s); renderDash(); } },
      { ico: '▤', label: 'Browse files', sub: shortPath(s.cwd), act: () => openFiles(s.cwd) },
      { ico: '+', label: 'New agent here', sub: shortPath(s.cwd), act: () => openNewAgent(s.cwd) },
      (s.sessionId || s.bufferName) && { ico: '✕', label: 'Close session', danger: true, act: () => killSession(s) },
    ]);
  }

  async function killSession(s) {
    if (!(await confirmSheet({ title: 'Close ' + sessionName(s) + '?', body: 'Stops the agent; the session stays in History.', action: 'Close', danger: true }))) return;
    try {
      // By session id: shells are renamed after their first turn and several
      // can share the original buffer name the socket reports.
      await api('api/kill', { sessionId: s.sessionId || '', bufferName: s.sessionId ? '' : s.bufferName });
      toast('Session closed');
      if (chat.pid === s.pid) navigate({ view: 'dash' }, true);
      setTimeout(refreshSessions, 600);
    } catch (e) { toast('Close failed: ' + e.message, true); }
  }

  // --------------------------------------------------------------- menus

  function menuRow(r) {
    if (r.html) {
      const d = el('div', r.cls || '');
      d.innerHTML = r.html;
      if (r.mount) r.mount(d);
      return d;
    }
    const b = el('button', 'row' + (r.danger ? ' danger' : ''));
    b.innerHTML = '<span class="ico">' + icoHTML(r.ico || '') + '</span><span class="lbl">' + esc(r.label) +
      (r.sub ? '<small>' + esc(r.sub) + '</small>' : '') + '</span>' + (r.val ? '<span class="val">' + esc(r.val) + '</span>' : '');
    b.addEventListener('click', () => {
      if (r.keep) { r.act(); return; }
      closeSheetNow();
      if (history.state && history.state.sheet === undefined) { /* already cleared */ }
      r.act();
    });
    return b;
  }

  function menuRows(title, rows) {
    $('menu-title').textContent = title;
    const list = $('menu-list');
    list.textContent = '';
    for (const r of rows) {
      if (!r) continue;
      if (r.more) {
        // Rare items behind a "More…" row that expands in place.
        const b = el('button', 'row row-more');
        b.innerHTML = '<span class="ico">' + icoHTML('fold') + '</span><span class="lbl">More…</span>';
        b.addEventListener('click', () => {
          b.remove();
          for (const m of r.more) if (m) list.appendChild(menuRow(m));
        });
        list.appendChild(b);
        continue;
      }
      list.appendChild(menuRow(r));
    }
    openSheet('sheet-menu');
  }

  // ------------------------------------------------------------------ chat

  const chat = {
    pid: null, ws: null, sessionId: null, items: [], replaying: false, replayBuf: [], replayTimer: null,
    busy: false, cur: null, curThought: null, tools: new Map(), perms: new Map(), plan: null,
    modes: [], mode: null, config: [], commands: [], queue: [], promptIds: new Set(), usage: null,
    agentName: '', bufferName: '', title: '', renderFrom: 0, reconnectDelay: 1000, reconnectTimer: null,
    firstMessage: null, cwd: '',
    // Replay paging (agent-shell's 'last' restore): only the last turn is
    // rendered on open; earlier turns render on demand, TURN_PAGE at a time.
    resuming: false, bulk: false, loadingMore: false, userScrolled: false, moreEl: null,
    replayStart: 0, replayHasCmds: false, replayNoteAt: 0,
    streamAt: 0, // last live (non-replay) socket message, for the idle-busy check
    pendingAnchor: null, // anchor to restore after the next replay render (wake/reconnect/snap)
  };
  const TURN_PAGE = 10;
  // Set by the History resume flow right before it opens the chat: that
  // session is still being loaded by Emacs, so its history keeps streaming.
  let pendingResumePid = 0;
  let nextId = 1000;
  let atBottom = true;
  const thread = $('thread'), inner = $('thread-inner');

  function resetChat() {
    Object.assign(chat, {
      sessionId: null, items: [], replaying: false, replayBuf: [], busy: false, cur: null, curThought: null,
      tools: new Map(), perms: new Map(), plan: null, modes: [], mode: null, config: [], commands: [],
      queue: [], promptIds: new Set(), usage: null, agentName: '', renderFrom: 0, title: '',
      bulk: false, loadingMore: false, userScrolled: false, moreEl: null, replayHasCmds: false, replayNoteAt: 0, streamAt: 0,
      pendingAnchor: null,
    });
    clearTimeout(chat.replayTimer);
    inner.textContent = '';
    dirty.clear();
    renderBelt();
    renderPad();
    setBusy(false);
  }

  // Snapshots: the rendered thread of recently visited chats, shown at once
  // when you come back while the socket reconnects and replays; the live
  // render replaces it a moment later (renderAll clears #thread-inner).
  const SNAP_MAX = 8;
  let lastInputAt = 0; // last touch/scroll anywhere; background work waits for it to settle
  const snaps = new Map();
  // Parked chats: leaving a chat keeps its socket open and its state and
  // rendered thread in memory; updates that arrive meanwhile are buffered.
  // Coming back swaps it all in with no reconnect and no replay. Every live
  // session stays parked (no fixed cap); refreshSessions drops the ones whose
  // session is gone.
  const PREFETCH_MAX_MSGS = 1500; // bigger histories are not preloaded (parsing them janks)
  const parked = new Map();
  function parkChat() {
    if (!chat.pid || chat.replaying || !chat.ws || chat.ws.readyState !== 1) return false;
    flushRender(); // nothing of this chat may render into the next one
    // Both reads happen before the fragment move, which clamps scrollTop to 0.
    const anchor = captureAnchor();
    const scroll = atBottom ? -1 : thread.scrollTop; // raw, for the swipe ghost pane
    const frag = document.createDocumentFragment();
    while (inner.firstChild) frag.appendChild(inner.firstChild);
    clearTimeout(chat.replayTimer); clearTimeout(chat.reconnectTimer);
    const entry = { state: Object.assign({}, chat), frag, anchor, scroll, buf: [], dead: false };
    const ws = chat.ws;
    ws.onmessage = e => entry.buf.push(e.data);
    ws.onclose = () => { entry.dead = true; };
    parked.delete(chat.pid);
    parked.set(chat.pid, entry);
    snaps.delete(chat.pid);
    chat.ws = null;
    return true;
  }
  function unparkChat(pid) {
    const e = parked.get(pid);
    if (!e) return false;
    parked.delete(pid);
    if (e.dead || !e.state.ws || e.state.ws.readyState !== 1) {
      snaps.set(pid, { frag: e.frag, title: e.state.title, anchor: e.anchor });
      return false;
    }
    const keep = { quote: chat.quote };
    Object.assign(chat, e.state, keep);
    inner.appendChild(e.frag);
    attachWs(chat.ws);
    for (const d of e.buf) { try { handle(JSON.parse(d), true); } catch (_) {} }
    groupTools();
    restoreAnchor(e.anchor);
    setConn(chat.busy ? 'busy' : 'ok');
    setBusy(chat.busy);
    clearBusyIfIdle();
    updateComposer(); renderBelt(); renderPad();
    return true;
  }
  // ----- prefetch: every live session is connected, replayed and rendered
  // in the background, then parked, so the first swipe to it is instant too.
  // The render reuses the one chat pipeline: the current chat is stashed,
  // the neighbour is replayed and parked, the current chat is restored, all
  // in one synchronous task (nothing paints in between).
  const prefetching = new Set();
  function wsURL(pid) {
    const u = new URL('ws', location.href);
    u.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    u.search = '?sock=' + pid;
    return u.href;
  }
  // Replay boundary markers sent by the server around the replay burst.
  const REPLAY_BEGIN = 'acp-mobile/replay_begin', REPLAY_END = 'acp-mobile/replay_end';
  function prefetch(pid) {
    if (!pid || pid === chat.pid || parked.has(pid) || prefetching.has(pid)) return;
    prefetching.add(pid);
    const ws = new WebSocket(wsURL(pid));
    const msgs = [], late = [];
    let timer = null, settled = false;
    const done = () => {
      if (settled) return;
      settled = true;
      ws.onmessage = e => late.push(e.data);
      adopt(pid, ws, msgs, late);
    };
    let marked = false; // server sends replay_begin/replay_end: no guessing from silence
    ws.onopen = () => { timer = setTimeout(done, 700); };
    ws.onmessage = e => {
      let m; try { m = JSON.parse(e.data); } catch (_) { return; }
      if (m.method === REPLAY_BEGIN) { marked = true; clearTimeout(timer); timer = setTimeout(done, 60000); return; }
      if (m.method === REPLAY_END) { clearTimeout(timer); done(); return; }
      msgs.push(m);
      if (!marked) { clearTimeout(timer); timer = setTimeout(done, 150); }
    };
    ws.onclose = () => { prefetching.delete(pid); clearTimeout(timer); };
  }
  function adopt(pid, ws, msgs, late) {
    if (ws.readyState !== 1) { prefetching.delete(pid); return; }
    if (pid === chat.pid || parked.has(pid) || msgs.length > PREFETCH_MAX_MSGS) { ws.onclose = null; ws.close(); prefetching.delete(pid); return; }
    // Never swap the DOM under a finger: wait until scrolling has settled.
    if (chat.replaying || sw || ghost || Date.now() - lastInputAt < 1500 || document.visibilityState !== 'visible') { setTimeout(() => adopt(pid, ws, msgs, late), 400); return; }
    flushRender();
    const cur = { state: Object.assign({}, chat), frag: document.createDocumentFragment(), anchor: captureAnchor(), docTitle: document.title };
    while (inner.firstChild) cur.frag.appendChild(inner.firstChild);
    try {
      resetChat();
      const s = sessions.find(x => x.pid === pid);
      Object.assign(chat, { pid, ws, bufferName: s ? s.bufferName || '' : '', title: s ? sessionName(s) : 'Session ' + pid,
        cwd: s ? s.cwd || '' : '', resuming: false, snapShown: false, firstMessage: null, replaying: true, replayBuf: msgs });
      finishReplay();
      if (parkChat()) parked.get(pid).buf.push(...late);
      else { ws.onclose = null; ws.close(); }
    } catch (e) {
      console.warn('prefetch', pid, e);
      try { ws.onclose = null; ws.close(); } catch (_) {}
    } finally {
      prefetching.delete(pid);
      resetChat();
      Object.assign(chat, cur.state);
      inner.appendChild(cur.frag);
      if (chat.pid) {
        groupTools();
        restoreAnchor(cur.anchor);
        setConn(chat.replaying ? '' : chat.busy ? 'busy' : 'ok');
        setBusy(chat.busy);
        updateComposer(); renderBelt(); renderPad(); updateChatChrome();
      }
      document.title = cur.docTitle;
    }
  }
  // Prefetch the live sessions one at a time, neighbours of the open chat first.
  let prefetchQueued = false;
  function prefetchAll() {
    if (prefetchQueued) return;
    prefetchQueued = true;
    setTimeout(() => {
      prefetchQueued = false;
      const ord = ordered();
      const i = ord.findIndex(s => s.pid === chat.pid);
      // Only the swipe neighbours of the open chat; nothing from Home.
      const pick = i >= 0 ? [ord[(i + 1) % ord.length], ord[(i - 1 + ord.length) % ord.length]] : [];
      const next = pick.find(s => s && s.pid !== chat.pid && !parked.has(s.pid) && !prefetching.has(s.pid) && !s.resuming);
      if (next) { prefetch(next.pid); setTimeout(prefetchAll, 400); }
    }, 300);
  }

  function saveSnap() {
    if (!chat.pid || chat.replaying || !inner.children.length) return;
    const anchor = captureAnchor(); // before emptying
    const frag = document.createDocumentFragment();
    while (inner.firstChild) frag.appendChild(inner.firstChild);
    frag.querySelectorAll('.tool-sum').forEach(n => n.remove());
    snaps.delete(chat.pid);
    snaps.set(chat.pid, { frag, title: chat.title, anchor });
    while (snaps.size > SNAP_MAX) snaps.delete(snaps.keys().next().value);
  }
  function showSnap(pid) {
    const s = snaps.get(pid);
    if (!s) return false;
    snaps.delete(pid);
    inner.appendChild(s.frag);
    inner.querySelectorAll(':scope > .item').forEach(n => n.classList.remove('run-hidden'));
    restoreAnchor(s.anchor);
    chat.snapShown = true;
    return true;
  }

  function disconnectChat() {
    if (!parkChat()) saveSnap();
    if (chat.ws) { chat.ws.onclose = null; chat.ws.close(); }
    chat.ws = null;
    clearTimeout(chat.reconnectTimer);
    if (chat.pid) markViewed(sessions.find(s => s.pid === chat.pid));
    chat.pid = null;
  }

  function openChat(pid) {
    disconnectChat();
    resetChat();
    chat.pid = pid;
    const s = sessions.find(x => x.pid === pid);
    chat.bufferName = s ? s.bufferName || '' : '';
    chat.title = s ? sessionName(s) : 'Session ' + pid;
    chat.cwd = s ? s.cwd || '' : '';
    chat.resuming = pendingResumePid === pid;
    pendingResumePid = 0;
    markViewed(s);
    clearQuote();
    updateChatChrome();
    chat.snapShown = false;
    if (unparkChat(pid)) { chat.title = s ? sessionName(s) : chat.title; updateChatChrome(); return; }
    if (showSnap(pid) || restoreChatSnap(pid)) {
      // A snapshot placed the thread; remember its anchor so finishReplay
      // restores the same spot after the live render, instead of pinning.
      chat.pendingAnchor = captureAnchor();
    } else {
      startPin(); // a fresh open lands at the bottom; the pin survives the replay
    }
    connect();
  }

  function connect() {
    const u = new URL('ws', location.href);
    u.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    u.search = '?sock=' + chat.pid;
    const ws = new WebSocket(u.href);
    chat.ws = ws;
    chat.replaying = true;
    chat.replayMarked = false;
    chat.replayBuf = [];
    chat.replayStart = Date.now();
    chat.replayHasCmds = false;
    setConn(chat.snapShown ? 'ok' : '');
    if (chat.resuming) replayNote();
    ws.onopen = () => {
      chat.reconnectDelay = 1000;
      chat.replayTimer = setTimeout(finishReplay, replayIdle());
    };
    attachWs(ws);
  }

  function attachWs(ws) {
    ws.onmessage = e => {
      let msg;
      try { msg = JSON.parse(e.data); } catch (_) { return; }
      if (msg.method === REPLAY_BEGIN) {
        // The server marks the replay's end explicitly: stop guessing it
        // from silence (a slow link or a big replay made that end early).
        chat.replayMarked = true;
        clearTimeout(chat.replayTimer);
        chat.replayTimer = setTimeout(finishReplay, 60000);
        return;
      }
      if (msg.method === REPLAY_END) {
        if (!chat.replaying) return;
        chat.replayMarked = false;
        clearTimeout(chat.replayTimer);
        // A just-resumed session keeps streaming its history from Emacs:
        // fall back to the quiet rule until available_commands_update.
        if (chat.resuming && !chat.replayHasCmds) chat.replayTimer = setTimeout(finishReplay, replayIdle());
        else finishReplay();
        return;
      }
      if (chat.replaying) {
        chat.replayBuf.push(msg);
        if (msg.method === 'session/update' && msg.params && msg.params.update &&
            msg.params.update.sessionUpdate === 'available_commands_update') chat.replayHasCmds = true;
        if (!chat.replayMarked) {
          clearTimeout(chat.replayTimer);
          chat.replayTimer = setTimeout(finishReplay, replayIdle());
        }
        if (chat.resuming && Date.now() - chat.replayNoteAt > 250) replayNote();
      } else {
        chat.streamAt = Date.now();
        handle(msg, true);
      }
    };
    ws.onclose = () => {
      if (chat.ws !== ws) return;
      setConn('err');
      setBusy(false);
      updateComposer();
      if (state.view === 'chat' && document.visibilityState === 'visible') scheduleReconnect();
    };
  }

  function scheduleReconnect() {
    clearTimeout(chat.reconnectTimer);
    chat.reconnectTimer = setTimeout(() => {
      if (!chat.pid || state.view !== 'chat') return;
      const pid = chat.pid, quote = chat.quote, draft = $('prompt').value;
      const keepFirst = chat.firstMessage;
      const anchor = captureAnchor(); // remember before the wipe + replay
      resetChat();
      chat.pid = pid; chat.firstMessage = keepFirst; chat.pendingAnchor = anchor;
      if (quote) setQuote(quote);
      $('prompt').value = draft;
      connect();
    }, chat.reconnectDelay);
    chat.reconnectDelay = Math.min(chat.reconnectDelay * 2, 30000);
  }

  function wsOpen() { return chat.ws && chat.ws.readyState === 1; }
  function wsSend(obj) { if (wsOpen()) { chat.ws.send(JSON.stringify(obj)); return true; } toast('Not connected', true); return false; }

  // The replay ends when the socket goes quiet. A session the History tab
  // just resumed is still loading in Emacs, so its history may stream for a
  // while: wait for available_commands_update (Hermes sends it after the
  // loaded history), up to RESUME_WAIT, before rendering.
  const RESUME_WAIT = 90000;
  function replayIdle() {
    if (!chat.resuming || chat.replayHasCmds) return chat.replayBuf.length ? 150 : 600;
    return Math.max(150, Math.min(2500, RESUME_WAIT - (Date.now() - chat.replayStart)));
  }
  function replayNote() {
    if (chat.snapShown) return; // the snapshot is on screen; no spinner
    chat.replayNoteAt = Date.now();
    let n = inner.querySelector(':scope > .replay-note');
    if (!n) { inner.textContent = ''; n = el('div', 'replay-note'); inner.appendChild(n); }
    const k = chat.replayBuf.length;
    n.innerHTML = '<span class="hp-spin" aria-hidden="true"></span><span>Loading latest messages…' +
      (k >= 20 ? ' <small>' + k + ' received</small>' : '') + '</span>';
  }

  function finishReplay() {
    if (!chat.replaying) return;
    if (chat.resuming && !chat.replayHasCmds && Date.now() - chat.replayStart < RESUME_WAIT) {
      chat.replayTimer = setTimeout(finishReplay, replayIdle());
      return;
    }
    const t0 = performance.now();
    chat.replaying = false;
    chat.resuming = false;
    const msgs = chat.replayBuf;
    chat.replayBuf = [];
    let lastWasPerm = false;
    // Build the item model for the whole history without touching the DOM.
    chat.bulk = true;
    try {
      for (const m of msgs) {
        handle(m, false);
        lastWasPerm = m.method === 'session/request_permission';
      }
    } finally { chat.bulk = false; }
    // acp-multiplex replays an unanswered permission request last.
    for (const p of chat.perms.values()) {
      p.interactive = lastWasPerm && msgs.length && p.msg === msgs[msgs.length - 1];
      if (!p.interactive) p.resolved = p.resolved || 'answered';
      markDirty(p);
    }
    if (lastWasPerm) setBusy(true);
    chat.renderFrom = lastTurnStart();
    // Restoring a spot in an earlier turn (wake, reconnect, return to a
    // snapshot): render back to the start of that turn, or the anchor item
    // is missing and the restore falls back to the bottom.
    const pa = chat.pendingAnchor;
    if (pa && !pa.bottom && pa.itemId >= 0 && pa.itemId < chat.renderFrom && pa.itemId < chat.items.length)
      chat.renderFrom = turnStartBefore(pa.itemId + 1, 1);
    chat.snapShown = false;
    renderAll();
    syncAtBottom(); // renderAll swapped content under an unchanged scrollTop
    if (!prefetching.has(chat.pid)) prefetchAll();
    chat.lastReplay = { messages: msgs.length, items: chat.items.length, rendered: chat.items.length - chat.renderFrom, ms: Math.round(performance.now() - t0) };
    clearBusyIfIdle();
    setConn(chat.busy ? 'busy' : 'ok');
    updateComposer();
    renderBelt();
    renderPad();
    updateChatChrome();
    if (prefetching.has(chat.pid)) {
      // A prefetch renders a neighbour off-screen; the visible chat's scroll
      // is restored by adopt()'s finally, so leave it alone here.
    } else if (chat.pendingAnchor) {
      const a = chat.pendingAnchor; chat.pendingAnchor = null;
      restoreAnchor(a); // wake/reconnect/snapshot: return to the remembered spot
    } else if (chat.userScrolled) {
      releasePin(); // never yank: the user scrolled during the replay
    } else {
      startPin();
    }
    if (chat.firstMessage && chat.sessionId) {
      const t = chat.firstMessage; chat.firstMessage = null;
      sendText(t);
    }
  }

  // ----- protocol

  function addItem(it) {
    it.id = chat.items.length;
    chat.items.push(it);
    markDirty(it);
    return it;
  }

  function textOf(update) {
    const c = update.content;
    if (!c) return update.text || '';
    if (typeof c === 'string') return c;
    if (Array.isArray(c)) return c.map(x => (x && (x.text || (x.content && x.content.text))) || '').join('');
    return c.text || '';
  }

  function handle(msg, live) {
    // Responses
    if (msg.id !== undefined && msg.id !== null && (msg.result !== undefined || msg.error !== undefined) && !msg.method) {
      if (msg.error) {
        let t = msg.error.message || 'Error';
        if (msg.error.data && msg.error.data.details) t += ': ' + msg.error.data.details;
        addItem({ kind: 'err', text: t });
        if (chat.promptIds.has(msg.id)) { chat.promptIds.delete(msg.id); endTurn(live); }
        return;
      }
      const r = msg.result || {};
      if (r.agentInfo) chat.agentName = r.agentInfo.title || r.agentInfo.name || '';
      if (r.sessionId) {
        chat.sessionId = r.sessionId;
        if (r.cwd) chat.cwd = r.cwd;
        if (r.modes) { chat.modes = r.modes.availableModes || []; chat.mode = r.modes.currentModeId || null; }
        if (r.configOptions) chat.config = r.configOptions;
        updateModelChip();
      }
      if (r.stopReason) {
        chat.promptIds.delete(msg.id);
        endTurn(live);
      }
      return;
    }
    if (msg.method === 'acp-multiplex/meta') {
      if (msg.params && msg.params.name) chat.bufferName = msg.params.name;
      if (live) updateChatChrome();
      return;
    }
    if (msg.method === 'session/request_permission' && msg.id !== undefined) {
      chat.cur = null; chat.curThought = null;
      const p = addItem({ kind: 'perm', msg, interactive: live, resolved: null });
      chat.perms.set(msg.id, p);
      if (live) { setBusy(true); renderBelt(); if (navigator.vibrate) navigator.vibrate(30); }
      return;
    }
    if (msg.method === 'session/update' && msg.params) {
      const u = msg.params.update;
      if (!u) return;
      if (!chat.sessionId && msg.params.sessionId) chat.sessionId = msg.params.sessionId;
      onUpdate(u, live);
      return;
    }
    if (msg.method && msg.id !== undefined && live) {
      wsSend({ jsonrpc: '2.0', id: msg.id, error: { code: -32601, message: 'Method not supported: ' + msg.method } });
    }
  }

  function onUpdate(u, live) {
    switch (u.sessionUpdate) {
      case 'agent_message_chunk': {
        const t = textOf(u);
        chat.curThought = null;
        // Hermes status acks ("⏩ Steer queued for the active turn: …") are
        // sent as agent text; show them as one quiet line, not a reply.
        const sm = !chat.cur && STATUS_ACK.exec(t);
        if (sm) {
          addItem({ kind: 'note', icon: STATUS_ICON[sm[1]] || 'info', text: t.slice(sm[0].length).trim() });
          if (live) setBusy(true); else chat.busy = true;
          break;
        }
        if (!chat.cur) chat.cur = addItem({ kind: 'agent', text: '' });
        chat.cur.text += t;
        markDirty(chat.cur);
        if (live) setBusy(true); else chat.busy = true;
        break;
      }
      case 'agent_thought_chunk': {
        chat.cur = null;
        if (!chat.curThought) chat.curThought = addItem({ kind: 'thought', text: '' });
        chat.curThought.text += textOf(u);
        markDirty(chat.curThought);
        if (live) setBusy(true); else chat.busy = true;
        break;
      }
      case 'user_message_chunk': {
        const t = textOf(u);
        chat.cur = null; chat.curThought = null;
        // Our own submission coming back from Emacs: keep the local bubble.
        if (live && chat.echo && chat.echo.length) {
          const norm = s => s.replace(/^\/steer\s+/, '').trim();
          const i = chat.echo.findIndex(x => norm(t) && (norm(x.text).startsWith(norm(t)) || norm(t).startsWith(norm(x.text))));
          if (i >= 0) {
            const it = chat.echo.splice(i, 1)[0];
            if (it.status === 'sending') { it.status = 'sent'; markDirty(it); }
            if (live) setBusy(true); else chat.busy = true;
            break;
          }
        }
        const last = chat.items[chat.items.length - 1];
        if (last && last.kind === 'user' && last.open) { last.text += '\n' + t; markDirty(last); }
        else if (t) addItem({ kind: 'user', text: t, open: true });
        if (live) setBusy(true); else chat.busy = true;
        break;
      }
      case 'tool_call':
      case 'tool_call_update': {
        chat.cur = null; chat.curThought = null;
        closeUser();
        let t = u.toolCallId && chat.tools.get(u.toolCallId);
        if (!t) {
          t = addItem({ kind: 'tool', toolCallId: u.toolCallId, title: '', status: 'pending', toolKind: 'other' });
          if (u.toolCallId) chat.tools.set(u.toolCallId, t);
        }
        if (u.title) t.title = u.title;
        if (u.kind) t.toolKind = u.kind;
        if (u.status) t.status = u.status;
        else if (u.sessionUpdate === 'tool_call_update' && !u.rawInput && !u.title) t.status = t.status === 'pending' ? 'in_progress' : t.status;
        if (u.rawInput && Object.keys(u.rawInput).length) t.rawInput = u.rawInput;
        if (u.rawOutput !== undefined) t.rawOutput = u.rawOutput;
        if (Array.isArray(u.content) && u.content.length) t.content = u.content;
        if (u.locations && u.locations.length) t.locations = u.locations;
        markDirty(t);
        // Somebody (Emacs, another phone) answered a permission for this tool.
        if (u.status && u.status !== 'pending') {
          for (const p of chat.perms.values()) {
            const tc = (p.msg.params || {}).toolCall || {};
            if (tc.toolCallId === u.toolCallId && !p.resolved) { p.resolved = 'answered elsewhere'; p.interactive = false; markDirty(p); }
          }
          if (live) renderBelt();
        }
        if (live) setBusy(true); else chat.busy = true;
        break;
      }
      case 'plan': {
        chat.cur = null;
        if (chat.plan && chat.items[chat.items.length - 1] === chat.plan) { chat.plan.entries = u.entries || []; markDirty(chat.plan); }
        else chat.plan = addItem({ kind: 'plan', entries: u.entries || [] });
        break;
      }
      case 'turn_complete':
        endTurn(live);
        break;
      case 'available_commands_update':
        chat.commands = u.availableCommands || [];
        // Sent after session/new, load and resume: a resumed session's
        // replayed history ends here without a turn_complete.
        if (!live) chat.busy = false;
        if (live) renderPad();
        break;
      case 'current_mode_update':
        chat.mode = u.currentModeId || chat.mode;
        updateModelChip();
        break;
      case 'config_option_update':
        if (u.configOptions) chat.config = u.configOptions;
        updateModelChip();
        break;
      case 'session_info_update':
        if (u.title) { chat.title = u.title; if (live) updateChatChrome(); }
        break;
      case 'usage_update':
        chat.usage = { used: u.used, size: u.size };
        usageChipLive(live);
        break;
    }
  }

  function closeUser() {
    const last = chat.items[chat.items.length - 1];
    if (last && last.kind === 'user') last.open = false;
  }

  function endTurn(live) {
    chat.cur = null; chat.curThought = null;
    closeUser();
    for (const p of chat.perms.values()) {
      if (!p.resolved && !live) { p.resolved = 'answered'; p.interactive = false; markDirty(p); }
      if (!p.resolved && live) { p.resolved = 'turn ended'; p.interactive = false; markDirty(p); }
    }
    for (const it of chat.items) if (it.kind === 'user' && it.status === 'sending') { it.status = 'sent'; markDirty(it); }
    if (live) {
      setBusy(false);
      renderBelt();
      flushQueue();
    } else chat.busy = false;
  }

  // ----- sending

  // Sends go through agent-shell in Emacs (POST api/submit): idle → submit,
  // busy → steer by default, mode 'queue' (long-press Send) → after the turn.
  // The direct socket prompt below is only the fallback when the session has
  // no Emacs buffer name.
  function sendText(text, mode) {
    text = text.trim();
    if (attach.paths.length) {
      const paths = attach.paths.join('\n');
      text = text ? text + '\n\n' + paths : paths;
    }
    if (!text) return false;
    if (chat.quote) {
      const q = chat.quote.split('\n').map(l => '> ' + l).join('\n');
      text = q + '\n\n' + text;
      clearQuote();
    }
    if (chat.bufferName) { clearAttach(); submitViaEmacs(text, mode === 'queue' ? 'queue' : 'steer'); return true; }
    if (!chat.sessionId || !wsOpen()) { toast('Not connected yet', true); return false; }
    closeUser();
    const item = addItem({ kind: 'user', text, status: chat.busy ? 'queued' : 'sending' });
    if (chat.busy) { chat.queue.push(item); toast('Queued until the agent finishes'); }
    else doSend(item);
    clearAttach();
    atBottom = true;
    flushRender();
    scrollToBottom();
    return true;
  }

  function submitViaEmacs(text, mode) {
    closeUser();
    const item = addItem({ kind: 'user', text, status: 'sending' });
    chat.echo = chat.echo || [];
    chat.echo.push(item);
    atBottom = true;
    flushRender();
    scrollToBottom();
    api('api/submit', { sessionId: chat.sessionId || '', bufferName: chat.bufferName, text, mode }).then(r => {
      const res = r && r.result;
      item.status = res === 'queued' ? 'queued' : res === 'steered' ? 'steered' : 'sent';
      if (res === 'queued') toast('Queued: sends when the turn ends');
      else if (res === 'steered') toast('Steered into the running turn');
      markDirty(item); flushRender();
    }).catch(e => {
      item.status = 'cancelled'; markDirty(item); flushRender();
      chat.echo = chat.echo.filter(x => x !== item);
      toast('Not sent: ' + e.message, true);
    });
  }

  function doSend(item) {
    const id = nextId++;
    chat.promptIds.add(id);
    item.status = 'sending';
    markDirty(item);
    chat.cur = null;
    wsSend({ jsonrpc: '2.0', id, method: 'session/prompt', params: { sessionId: chat.sessionId, prompt: [{ type: 'text', text: item.text }] } });
    setBusy(true);
    renderBelt();
  }

  function flushQueue() {
    const next = chat.queue.shift();
    if (next) doSend(next);
  }

  function cancelTurn() {
    if (!chat.sessionId) return;
    for (const p of chat.perms.values()) {
      if (p.interactive && !p.resolved) {
        wsSend({ jsonrpc: '2.0', id: p.msg.id, result: { outcome: { outcome: 'cancelled' } } });
        p.resolved = 'cancelled'; p.interactive = false; markDirty(p);
      }
    }
    for (const q of chat.queue) { q.status = 'cancelled'; markDirty(q); }
    chat.queue = [];
    wsSend({ jsonrpc: '2.0', method: 'session/cancel', params: { sessionId: chat.sessionId } });
    addItem({ kind: 'sys', text: 'Stop requested' });
    renderBelt();
    flushRender();
  }

  function answerPermission(p, opt) {
    if (!p.interactive || p.resolved) return;
    if (!wsSend({ jsonrpc: '2.0', id: p.msg.id, result: { outcome: { outcome: 'selected', optionId: opt.optionId } } })) return;
    p.resolved = opt.name || opt.optionId;
    p.picked = opt.optionId;
    p.interactive = false;
    markDirty(p);
    renderBelt();
    flushRender();
  }

  // ----- busy / connection chrome

  function setBusy(v) {
    chat.busy = v;
    $('chat-progress').classList.toggle('on', v);
    if (!chat.replaying) setConn(wsOpen() ? (v ? 'busy' : 'ok') : 'err');
    renderTyping();
  }
  // A multiplex replay of a turn driven from Emacs/Discord has no turn end,
  // so the client can stay "busy" on a session the server already calls idle.
  // Clear the dots, Stop button and progress line when the server row agrees.
  function clearBusyIfIdle() {
    if (!chat.busy) return;
    const s = sessions.find(x => x.pid === chat.pid);
    if (s && s.state === 'idle') { setBusy(false); renderBelt(); renderPad(); }
  }
  function setConn(cls) { chat.conn = cls; updateChatSub(); }

  // The header is one row: back · title · context % · ⋯. Status words, the
  // agent avatar, project/agent names and cost live in ⋯ and the usage sheet;
  // the working state is the thin progress line under the bar.
  function updateChatSub() {
    const agent = chat.bufferName ? chat.bufferName.replace(/ @ .*$/, '') : chat.agentName;
    const ph = agent ? 'Message ' + agent + '…' : 'Message';
    $('prompt').placeholder = chat.conn === 'err' && !chat.busy ? ph + ' (offline)' : ph;
    updateModelChip();
  }

  // Composer model chip: the agent's model option, else its mode, else its name.
  function modelOption() {
    return chat.config.find(o => o.type === 'select' && o.options && /model/i.test((o.id || '') + ' ' + (o.name || '')));
  }
  function modelLabel() {
    const opt = modelOption();
    if (opt) { const cur = opt.options.find(o => o.value === opt.currentValue); return cur ? cur.name : opt.currentValue; }
    if (chat.modes.length) { const cur = chat.modes.find(m => m.id === chat.mode); return cur ? cur.name : chat.mode; }
    return chat.agentName || '';
  }
  function modeLabel() {
    if (!chat.modes.length) return '';
    const cur = chat.modes.find(m => m.id === chat.mode);
    return cur ? cur.name : chat.mode;
  }
  // The model and mode pickers now live in the ⋯ menu's compact row.
  function updateModelChip() { }
  function pickModel(opt) {
    pickFrom(opt.name || 'Model', opt.options.map(o => ({ label: o.name, value: o.value, on: o.value === opt.currentValue })), v => {
      wsSend({ jsonrpc: '2.0', id: nextId++, method: 'session/set_config_option', params: { sessionId: chat.sessionId, configId: opt.id, value: v } });
      opt.currentValue = v;
    });
  }
  function pickMode() {
    pickFrom('Mode', chat.modes.map(m => ({ label: m.name, value: m.id, on: m.id === chat.mode })), v => {
      wsSend({ jsonrpc: '2.0', id: nextId++, method: 'session/set_mode', params: { sessionId: chat.sessionId, modeId: v } });
      chat.mode = v;
    });
  }

  // Tap the chat title (or Rename in ⋯) to rename the session (Hermes keeps the title).
  async function renameChat() {
    const id = chat.sessionId;
    if (!id || !/^(\d{8}_\d{6}_[0-9a-f]+|local-[0-9a-f]+)$/.test(id)) { toast('Only Hermes sessions can be renamed', true); return; }
    const t = prompt('Session title', chat.title || '');
    if (t == null || !t.trim() || t.trim() === chat.title) return;
    try {
      const r = await api('api/rename', { sessionId: id, title: t.trim() });
      chat.title = r.title;
      const s = sessions.find(x => x.pid === chat.pid); if (s) s.sessionTitle = r.title;
      updateChatChrome(); toast('Renamed');
    } catch (e) { toast('Rename failed: ' + e.message, true); }
  }
  $('chat-title').addEventListener('click', renameChat);

  function updateChatChrome() {
    if (!chat.pid) return;
    const live = sessions.find(x => x.pid === chat.pid);
    if (live && live.sessionTitle) chat.title = live.sessionTitle;
    const title = chat.title || chat.bufferName || 'Session';
    $('chat-title').textContent = title;
    if (state.view === 'chat') document.title = title;
    updateChatSub();
    usageChipSync();
    const waiting = sessions.filter(s => s.pid !== chat.pid && blocker(s));
    $('chat-waiting').hidden = !waiting.length;
    $('chat-waiting-n').textContent = waiting.length;
    const ord = ordered();
    const dots = $('pager-dots');
    dots.textContent = '';
    if (ord.length > 1) for (const s of ord) {
      const i = document.createElement('i');
      if (s.pid === chat.pid) i.className = 'on'; else if (needsYou(s)) i.className = 'warn';
      dots.appendChild(i);
    }
  }

  function updateComposer() {
    const has = $('prompt').value.trim().length > 0;
    $('send-btn').disabled = !has || !chat.sessionId || !wsOpen();
  }

  // ---------------------------------------------------------- rendering

  const dirty = new Set();
  let rafPending = false;
  function markDirty(it) {
    if (chat.bulk) return; // finishReplay renders what it needs afterwards
    dirty.add(it);
    if (!chat.replaying && !rafPending) { rafPending = true; requestAnimationFrame(flushRender); }
  }
  function flushRender() {
    rafPending = false;
    if (chat.replaying) return;
    // Stick to the bottom only while the user has not taken the scroll
    // (a touch/wheel hands it over; never yank them back down).
    const wasBottom = atBottom && !chat.userScrolled;
    for (const it of dirty) {
      if (it.id < chat.renderFrom) continue;
      if (!it.el) { it.el = buildItem(it); insertItem(it); }
      updateItem(it);
    }
    dirty.clear();
    groupTools();
    renderTyping();
    if (wasBottom) scrollToBottom();
  }

  // ----- tool runs, agent-shell style
  // Consecutive tool calls (and thoughts) between two messages fold into one
  // quiet summary line: "✓ 6 steps", or the running step's title while the
  // turn works. Tap to show the steps. DOM-only: item elements stay direct
  // children of #thread-inner (insertItem relies on that).
  function groupTools() {
    chat.openRuns = chat.openRuns || new Set();
    inner.querySelectorAll(':scope > .tool-sum').forEach(n => n.remove());
    const kids = Array.from(inner.children);
    let run = [];
    const flush = () => {
      if (run.length >= 2) {
        const first = run[0], key = first.dataset.iid || '';
        const items = run.map(n => chat.items[+n.dataset.iid]).filter(Boolean);
        const tools = items.filter(it => it.kind === 'tool');
        const running = tools.find(it => it.status === 'in_progress' || it.status === 'pending');
        const failed = tools.filter(it => it.status === 'failed').length;
        const open = chat.openRuns.has(key);
        const n = tools.length || run.length;
        const b = el('button', 'tool-sum' + (open ? ' open' : '') + (running ? ' live' : '') + (failed ? ' bad' : ''));
        b.type = 'button';
        b.innerHTML = '<span class="ts-st"></span><span class="ts-t"></span><span class="ts-chev">' + (open ? '▾' : '▸') + '</span>';
        b.querySelector('.ts-t').textContent = running
          ? 'Step ' + (tools.indexOf(running) + 1) + ' · ' + (running.title || 'working').replace(/^([a-z_]+): .*/, '$1')
          : n + (n === 1 ? ' step' : ' steps') + (failed ? ' · ' + failed + ' failed' : '');
        b.addEventListener('click', () => { if (chat.openRuns.has(key)) chat.openRuns.delete(key); else chat.openRuns.add(key); groupTools(); });
        inner.insertBefore(b, first);
        for (const r of run) r.classList.toggle('run-hidden', !open);
      } else for (const r of run) r.classList.remove('run-hidden');
      run = [];
    };
    for (const k of kids) {
      if (k.classList.contains('item') && k.classList.contains('tool')) run.push(k); else flush();
    }
    flush();
  }
  function renderAll() {
    inner.textContent = '';
    chat.moreEl = null;
    const frag = document.createDocumentFragment();
    if (chat.renderFrom > 0) frag.appendChild(loadMoreRow());
    const els = buildRange(chat.renderFrom, chat.items.length, frag);
    dirty.clear();
    if (!chat.items.length) frag.appendChild(el('div', 'sys', 'No messages yet. Say hello.'));
    inner.appendChild(frag);
    markHSAll(els);
    groupTools();
    renderTyping();
  }
  function insertItem(it) {
    const typing = $('typing');
    const empty = inner.querySelector(':scope > .sys:only-child');
    if (empty) empty.remove();
    // Items are appended in order; find the next rendered sibling.
    for (let j = it.id + 1; j < chat.items.length; j++) {
      const n = chat.items[j].el;
      if (n && n.parentNode === inner) { inner.insertBefore(it.el, n); return; }
    }
    if (typing && typing.parentNode === inner) inner.insertBefore(it.el, typing); else inner.appendChild(it.el);
  }
  // ----- replay paging

  // Index of the item that starts the last turn (the last user message);
  // a history with no user message renders its last 40 items.
  function lastTurnStart() {
    for (let i = chat.items.length - 1; i >= 0; i--) if (chat.items[i].kind === 'user') return i;
    return Math.max(0, chat.items.length - 40);
  }
  // Index where the n-th turn before item `idx` starts (0 when fewer exist).
  function turnStartBefore(idx, n) {
    for (let i = idx - 1; i >= 0; i--) if (chat.items[i].kind === 'user' && --n === 0) return i;
    return 0;
  }
  function hiddenTurns() {
    let n = 0;
    for (let i = 0; i < chat.renderFrom; i++) if (chat.items[i].kind === 'user') n++;
    return n;
  }
  // Build items [from, to) off-DOM into frag; markdown runs only for these.
  function buildRange(from, to, frag) {
    const els = [];
    for (let i = from; i < to; i++) {
      const it = chat.items[i];
      it.el = buildItem(it);
      updateItem(it, true);
      frag.appendChild(it.el);
      els.push(it.el);
    }
    return els;
  }
  function loadMoreRow() {
    const b = el('button', 'load-more');
    b.type = 'button';
    const n = hiddenTurns();
    b.innerHTML = 'Load earlier messages' + (n ? ' <small>' + n + (n === 1 ? ' turn' : ' turns') + '</small>' : '');
    b.addEventListener('click', loadEarlier);
    chat.moreEl = b;
    return b;
  }
  // Render the previous TURN_PAGE turns above the current ones, keeping the
  // message under the finger where it was.
  function loadEarlier() {
    if (chat.loadingMore || chat.renderFrom <= 0) return;
    chat.loadingMore = true;
    requestAnimationFrame(() => {
      const from = turnStartBefore(chat.renderFrom, TURN_PAGE);
      const frag = document.createDocumentFragment();
      const els = buildRange(from, chat.renderFrom, frag);
      chat.renderFrom = from;
      const old = chat.moreEl;
      if (from > 0) frag.insertBefore(loadMoreRow(), frag.firstChild); else chat.moreEl = null;
      const anchor = old ? old.nextSibling : inner.firstChild;
      const prevTop = anchor ? anchor.getBoundingClientRect().top : 0;
      if (old) old.remove();
      inner.insertBefore(frag, anchor);
      markHSAll(els);
      groupTools();
      // Chrome's scroll anchoring usually keeps the anchor in place already;
      // correct only what it missed, once, after all layout changes.
      if (anchor) { const d = anchor.getBoundingClientRect().top - prevTop; if (Math.abs(d) > 2) thread.scrollTop += d; }
      setTimeout(() => { chat.loadingMore = false; }, 250);
    });
  }
  // Auto-load when the reader scrolls near the top (only after a real
  // touch or wheel, so a short last turn does not cascade through history).
  function maybeLoadEarlier() {
    if (chat.userScrolled && chat.renderFrom > 0 && !chat.loadingMore && !chat.replaying && thread.scrollTop < 400) loadEarlier();
  }
  for (const ev of ['touchstart', 'wheel']) thread.addEventListener(ev, () => { chat.userScrolled = true; releasePin(); }, { passive: true });
  for (const ev of ['touchstart', 'touchmove', 'wheel', 'scroll']) document.addEventListener(ev, () => { lastInputAt = Date.now(); }, { passive: true, capture: true });
  thread.addEventListener('scroll', maybeLoadEarlier, { passive: true });

  function renderTyping() {
    let t = $('typing');
    const last = chat.items[chat.items.length - 1];
    const show = chat.busy && !chat.replaying && !(last && last.kind === 'perm' && last.interactive);
    if (show && !t) { t = el('div', 'typing', '<i></i><i></i><i></i>'); t.id = 'typing'; inner.appendChild(t); }
    else if (!show && t) t.remove();
    else if (show && t && t !== inner.lastElementChild) inner.appendChild(t);
  }

  const KIND_ICON = { read: '⌕', edit: '✎', delete: '⌫', move: '⇄', search: '⌕', execute: '$', think: '∴', fetch: '⇣', switch_mode: '◇', other: '•' };

  function buildItem(it) {
    let d;
    switch (it.kind) {
      case 'user':
        d = el('div', 'item msg-user quotable', '<div><div class="bubble"></div><div class="meta"></div></div><span class="swipe-reply"><svg><use href="#i-reply"/></svg></span>');
        break;
      case 'note':
        d = el('div', 'item note', svgIcon(it.icon || 'info') + '<span class="note-t"></span>');
        d.querySelector('.note-t').textContent = (it.text || '').replace(/^Steer queued for the active turn:\s*/i, 'Steered: ');
        break;
      case 'agent':
        d = el('div', 'item msg-agent quotable', '<div class="md"></div>' +
          '<div class="msg-acts"><button type="button" class="act-copy" aria-label="Copy"><svg><use href="#i-copy"/></svg></button>' +
          '<button type="button" class="act-quote" aria-label="Reply quoting this"><svg><use href="#i-reply"/></svg></button></div>' +
          '<span class="swipe-reply"><svg><use href="#i-reply"/></svg></span>');
        d.querySelector('.act-copy').addEventListener('click', () => {
          navigator.clipboard.writeText(it.text || '').then(() => toast('Copied'), () => toast('Copy failed', true));
        });
        d.querySelector('.act-quote').addEventListener('click', () => { setQuote(quoteFromItem(it)); promptEl.focus(); });
        break;
      case 'thought':
        d = el('div', 'item tool thought', '<button class="tool-row" type="button"><span class="tool-ico">' + svgIcon('think') + '</span><span class="tool-title">Thinking</span><span class="tool-st"></span></button>');
        d.querySelector('.tool-row').addEventListener('click', () => { it.expanded = !it.expanded; updateItem(it); });
        break;
      case 'tool':
        d = el('div', 'item tool', '<button class="tool-row" type="button"><span class="tool-ico"></span><span class="tool-title"></span><span class="tool-st"></span></button>');
        d.querySelector('.tool-row').addEventListener('click', () => { it.expanded = !it.expanded; it.bodyKey = null; updateItem(it); });
        break;
      case 'perm':
        d = el('div', 'item perm');
        break;
      case 'plan':
        d = el('div', 'item plan', '<h4>Plan</h4><ul></ul>');
        break;
      case 'err':
        d = el('div', 'item err');
        break;
      default:
        d = el('div', 'item sys');
    }
    d._item = it;
    d.dataset.iid = it.id;
    return d;
  }

  function updateItem(it, noHS) {
    const d = it.el;
    if (!d) return;
    switch (it.kind) {
      case 'user': {
        // User text is rendered as markdown too (quotes, math, code), with
        // single newlines kept as line breaks.
        AcpMd.renderInto(d.querySelector('.bubble'), it.text.replace(/([^\n])\n(?!\n)/g, '$1  \n'));
        d.classList.toggle('queued', it.status === 'queued');
        d.querySelector('.meta').textContent = it.status === 'queued' ? 'queued' : it.status === 'steered' ? 'steered' : it.status === 'sending' ? 'sending…' : it.status === 'cancelled' ? 'not sent' : '';
        break;
      }
      case 'agent':
        AcpMd.renderInto(d.querySelector('.md'), it.text);
        break;
      case 'thought': {
        const first = it.text.trim().split('\n')[0] || 'Thinking';
        d.querySelector('.tool-title').textContent = it.expanded ? 'Thinking' : first;
        let body = d.querySelector('.tool-body');
        if (it.expanded) {
          if (!body) { body = el('div', 'tool-body'); d.appendChild(body); }
          body.textContent = it.text.trim();
        } else if (body) body.remove();
        break;
      }
      case 'tool': {
        d.querySelector('.tool-ico').innerHTML = icoHTML(KIND_ICON[it.toolKind] || '•');
        d.querySelector('.tool-title').textContent = toolTitle(it);
        d.querySelector('.tool-st').className = 'tool-st ' + (it.status || '');
        let body = d.querySelector('.tool-body');
        if (it.expanded) {
          const key = JSON.stringify([it.status, it.rawInput, it.content, it.rawOutput && String(it.rawOutput).length]);
          if (!body) { body = el('div', 'tool-body'); d.appendChild(body); }
          if (it.bodyKey !== key) { it.bodyKey = key; fillToolBody(body, it); }
        } else if (body) body.remove();
        break;
      }
      case 'perm':
        renderPerm(it);
        break;
      case 'plan': {
        const ul = d.querySelector('ul');
        ul.innerHTML = (it.entries || []).map(e => {
          const s = e.status || 'pending';
          const mark = s === 'completed' ? '✓' : s === 'in_progress' ? '▸' : '○';
          return '<li class="' + esc(s) + '"><span class="s">' + mark + '</span><span>' + esc(e.content || '') + '</span></li>';
        }).join('');
        break;
      }
      case 'err': d.textContent = '⚠ ' + it.text; break;
      default: d.textContent = it.text;
    }
    if (!noHS && it.kind !== 'user' && it.kind !== 'plan') markHS(d);
  }

  // Mark elements that really overflow horizontally so CSS lets them pan.
  const HS_SEL = 'pre, .table-wrap, .math-display, .tool-body, .detail, .file-view';
  function markHS(root) {
    if (!root) return;
    const els = root.matches && root.matches(HS_SEL) ? [root, ...root.querySelectorAll(HS_SEL)] : root.querySelectorAll(HS_SEL);
    for (const e of els) e.classList.toggle('hs', e.scrollWidth > e.clientWidth + 2);
  }
  // markHS for many freshly inserted items: all layout reads, then writes.
  function markHSAll(roots) {
    const hits = [];
    for (const r of roots) {
      const it = r._item;
      if (it && (it.kind === 'user' || it.kind === 'plan')) continue;
      for (const e of r.querySelectorAll(HS_SEL)) hits.push([e, e.scrollWidth > e.clientWidth + 2]);
    }
    for (const [e, on] of hits) if (on) e.classList.add('hs');
  }

  function toolTitle(it) {
    let t = it.title || '';
    const ri = it.rawInput || {};
    if (!t || t === 'Terminal') t = ri.command ? '$ ' + ri.command : (t || 'tool');
    if (it.locations && it.locations[0] && it.locations[0].path && t.indexOf(shortPath(it.locations[0].path)) < 0 && t.length < 30) t += '  ' + shortPath(it.locations[0].path);
    return t.replace(/\s+/g, ' ');
  }

  function diffHTML(c) {
    let h = '<pre class="diff">';
    if (c.path) h += '<span class="path">' + esc(shortPath(c.path)) + '</span>';
    if (c.oldText) for (const l of String(c.oldText).split('\n')) h += '<span class="del">- ' + esc(l) + '</span>';
    for (const l of String(c.newText || '').split('\n')) h += '<span class="add">+ ' + esc(l) + '</span>';
    return h + '</pre>';
  }

  function fillToolBody(body, it) {
    body.textContent = '';
    const ri = it.rawInput;
    if (ri && Object.keys(ri).length) {
      body.appendChild(el('div', 'label', 'Input'));
      const pre = el('pre', 'raw');
      pre.textContent = ri.command ? '$ ' + ri.command + (ri.description ? '\n# ' + ri.description : '') : JSON.stringify(ri, null, 2).slice(0, 20000);
      body.appendChild(pre);
    }
    let any = false;
    for (const c of it.content || []) {
      if (c.type === 'diff') { body.appendChild(el('div', 'label', 'Diff')); body.appendChild(el('div', '', diffHTML(c))); any = true; }
      else if (c.type === 'content' && c.content && c.content.text) {
        body.appendChild(el('div', 'label', 'Output'));
        const md = el('div', 'md');
        const txt = c.content.text.length > 30000 ? c.content.text.slice(0, 30000) + '\n\n… (truncated)' : c.content.text;
        AcpMd.renderInto(md, txt);
        body.appendChild(md); any = true;
      } else if (c.type === 'terminal') { body.appendChild(el('div', 'label', 'Terminal ' + esc(c.terminalId || ''))); any = true; }
    }
    if (!any && it.rawOutput !== undefined && it.rawOutput !== null) {
      body.appendChild(el('div', 'label', 'Output'));
      const pre = el('pre', 'raw');
      const ro = it.rawOutput;
      pre.textContent = (typeof ro === 'string' ? ro : JSON.stringify(ro, null, 2)).slice(0, 30000);
      body.appendChild(pre); any = true;
    }
    if (!body.childNodes.length) body.appendChild(el('div', 'label', 'No details'));
  }

  function permSummary(p) {
    const params = p.msg.params || {};
    const tc = params.toolCall || {};
    const ri = tc.rawInput || {};
    let sub = ri.command ? '$ ' + ri.command : '';
    if (!sub && tc.locations && tc.locations[0]) sub = shortPath(tc.locations[0].path || '');
    if (!sub && tc.content && tc.content[0] && tc.content[0].path) sub = shortPath(tc.content[0].path);
    const known = tc.toolCallId && chat.tools.get(tc.toolCallId);
    const title = tc.title || (known && known.title) || (params.permission && params.permission.title) || 'Permission requested';
    return { tc, ri, sub, title, options: params.options || [] };
  }

  function renderPerm(p) {
    const d = p.el;
    const { tc, ri, sub, title, options } = permSummary(p);
    d.className = 'item perm' + (p.resolved ? ' resolved' : '');
    let detail = '';
    if (ri.plan) detail = '<div class="detail md"></div>';
    else if (tc.content && tc.content.length) {
      const c = tc.content[0];
      if (c.type === 'diff') detail = '<div class="detail">' + diffHTML(c) + '</div>';
      else if (c.type === 'content' && c.content && c.content.text) detail = '<div class="detail md"></div>';
    }
    d.innerHTML = '<div class="perm-h"><span class="ico">' + svgIcon('flag') + '</span><span>' + esc(title) + '</span></div>' +
      (sub ? '<div class="sub">' + esc(sub) + '</div>' : '') + detail +
      (p.resolved ? '<div class="outcome">→ ' + esc(p.resolved) + '</div>'
        : p.interactive ? '<div class="outcome">Answer with the buttons below ↓</div>' : '<div class="choices"></div>');
    const mdEl = d.querySelector('.detail.md');
    if (mdEl) AcpMd.renderInto(mdEl, ri.plan || tc.content[0].content.text);
    const ch = d.querySelector('.choices');
    if (ch) {
      for (const o of options) ch.appendChild(choiceButton(p, o));
      if (options.length % 2 === 1 && ch.lastChild) ch.lastChild.classList.add('wide');
      if (!p.interactive) ch.querySelectorAll('button').forEach(b => { b.disabled = true; });
    }
  }

  function choiceButton(p, o) {
    const b = el('button', 'choice ' + (o.kind || ''));
    b.type = 'button';
    b.textContent = o.name || o.optionId;
    if (p.picked === o.optionId) b.classList.add('picked');
    b.addEventListener('click', () => answerPermission(p, o));
    return b;
  }

  // ---------------------------------------------------- belt & keys pad

  function pendingPerm() {
    for (const p of chat.perms.values()) if (p.interactive && !p.resolved) return p;
    return null;
  }

  // Short options in the agent's last message, offered as tap answers.
  function questionAnswers() {
    const last = chat.items[chat.items.length - 1];
    if (!last || last.kind !== 'agent' || chat.busy) return [];
    const tail = last.text.trim().slice(-1500);
    if (!/\?\s*(\*\*)?\s*$/.test(tail) && !/\?[^\n]*\n(?:\s*(?:\d+[.)]|[-*]|[a-zA-Z][.)])\s+.+\n?){2,}\s*$/.test(tail)) return [];
    const opts = [];
    const re = /^\s*(?:(\d+|[a-zA-Z])[.)]|[-*])\s+(.{1,90})$/gm;
    const lastPara = tail.split(/\n\s*\n/).slice(-2).join('\n');
    let m;
    while ((m = re.exec(lastPara)) && opts.length < 6) {
      const label = m[2].replace(/\*\*|__|`/g, '').trim();
      opts.push({ label: (m[1] ? m[1] + '. ' : '') + label, send: m[1] ? m[1] + '. ' + label : label });
    }
    if (opts.length >= 2) return opts;
    if (/\b(should i|shall i|do you want|want me to|would you like|ok to|okay to|proceed)\b[^?]*\?\s*$/i.test(tail)) {
      return [{ label: 'Yes', send: 'Yes' }, { label: 'No', send: 'No' }];
    }
    return [];
  }

  function renderBelt() {
    const belt = $('belt');
    belt.textContent = '';
    const p = pendingPerm();
    if (p) {
      const { title, options } = permSummary(p);
      belt.appendChild(el('div', 'belt-h', svgIcon('flag') + ' ' + esc(title)));
      for (const o of options) belt.appendChild(choiceButton(p, o));
      belt.hidden = false;
      return;
    }
    const answers = questionAnswers();
    if (answers.length) {
      // Folded by default so the reply is read first; tap to show the
      // answers. Folds again when a new reply brings new answers.
      const key = chat.items.length + ':' + answers.map(a => a.send).join('|');
      if (chat.beltKey !== key) { chat.beltKey = key; chat.beltOpen = false; }
      const h = el('button', 'belt-h belt-toggle' + (chat.beltOpen ? ' open' : ''));
      h.type = 'button';
      h.textContent = (chat.beltOpen ? '▾ ' : '▸ ') + 'Quick answers · ' + answers.length;
      h.addEventListener('click', () => { chat.beltOpen = !chat.beltOpen; renderBelt(); measureComposer(); });
      belt.appendChild(h);
      if (chat.beltOpen) for (const a of answers) {
        const c = el('button', 'chip answer');
        c.type = 'button';
        c.textContent = a.label;
        c.addEventListener('click', () => sendText(a.send));
        belt.appendChild(c);
      }
      belt.hidden = false;
      return;
    }
    belt.hidden = true;
  }

  // === pass2-home: attach images ===
  // Images from the phone land under ~/Dropbox/agent-markup/uploads/ via
  // POST /api/upload, show as thumbnails above the composer, and append as
  // ~/… paths to the message on send. The gear sheet reuses the upload for
  // "just put these on the vps" and shows the saved paths with a copy button.
  const attach = { paths: [], input: null };
  function attachInput() {
    if (attach.input) return attach.input;
    const inp = document.createElement('input');
    inp.type = 'file';
    inp.accept = 'image/*';
    inp.multiple = true;
    inp.style.display = 'none';
    document.body.appendChild(inp);
    attach.input = inp;
    return inp;
  }
  function pickFiles() {
    return new Promise(resolve => {
      const inp = attachInput();
      inp.onchange = () => { const files = [...inp.files]; inp.value = ''; resolve(files); };
      inp.click();
    });
  }
  async function uploadFiles(files) {
    const fd = new FormData();
    for (const f of files) fd.append('file', f, f.name);
    const r = await fetch('api/upload', { method: 'POST', body: fd });
    const j = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(j.error || ('HTTP ' + r.status));
    return j.paths || [];
  }
  function renderAttach() {
    const strip = $('attach-strip');
    strip.textContent = '';
    for (const p of attach.paths) {
      const d = el('div', 'att');
      const img = document.createElement('img');
      img.src = 'api/file?path=' + encodeURIComponent(p);
      img.alt = '';
      d.appendChild(img);
      const x = el('button', 'icon-btn small att-x', svgIcon('x'));
      x.type = 'button';
      x.setAttribute('aria-label', 'Remove ' + p);
      x.addEventListener('click', () => { attach.paths = attach.paths.filter(q => q !== p); renderAttach(); });
      d.appendChild(x);
      strip.appendChild(d);
    }
    strip.hidden = !attach.paths.length;
    measureComposer();
  }
  function clearAttach() { if (attach.paths.length) { attach.paths = []; renderAttach(); } }
  function attachImages() {
    pickFiles().then(files => {
      if (!files.length) return;
      return uploadFiles(files).then(paths => {
        attach.paths.push(...paths);
        renderAttach();
        toast(paths.length + ' image' + (paths.length === 1 ? '' : 's') + ' uploaded');
      });
    }).catch(e => toast('Upload failed: ' + e.message, true));
  }
  function showSavedPaths(paths) {
    const box = $('ap-upload-paths');
    box.textContent = '';
    for (const p of paths) {
      const row = el('div', 'up-path');
      row.innerHTML = '<code>' + esc(p) + '</code>';
      const copy = el('button', 'icon-btn small', svgIcon('copy'));
      copy.type = 'button';
      copy.setAttribute('aria-label', 'Copy path');
      copy.addEventListener('click', () => {
        navigator.clipboard.writeText(p).then(() => toast('Copied ' + p)).catch(() => toast(p));
      });
      row.appendChild(copy);
      box.appendChild(row);
    }
  }
  function uploadImagesRow() {
    pickFiles().then(files => {
      if (!files.length) return;
      return uploadFiles(files).then(paths => {
        showSavedPaths(paths);
        toast(paths.length + ' image' + (paths.length === 1 ? '' : 's') + ' uploaded');
      });
    }).catch(e => toast('Upload failed: ' + e.message, true));
  }
  function padAttachButton() {
    const b = el('button', 'chip attach'); b.type = 'button'; b.textContent = 'Attach image';
    b.id = 'pad-attach';
    b.addEventListener('click', () => attachImages());
    return b;
  }
  // === /pass2-home: attach images ===

  const QUICK = ['Yes', 'No', 'Continue', 'Go ahead', 'Explain more', 'Summarize so far', 'Commit it'];
  // One row of answers, one horizontally scrolling row of slash commands
  // (from the agent's available_commands), and Esc · stop only while busy.
  function padRow(cls) { return el('div', 'pad-row ' + cls); }
  // Another worker appends actions here (e.g. an "Attach image" chip). Leave
  // this hook in place; append to `pad` (or a padRow) with el() chips.
  function padExtraActions(pad) {}
  function renderPad() {
    const pad = $('pad');
    pad.textContent = '';
    const answers = padRow('pad-answers');
    if (chat.busy) {
      const stop = el('button', 'chip key danger', 'Esc · stop');
      stop.type = 'button';
      stop.addEventListener('click', cancelTurn);
      answers.appendChild(stop);
    }
    answers.appendChild(padAttachButton());
    for (const q of QUICK) {
      const c = el('button', 'chip'); c.type = 'button'; c.textContent = q;
      c.addEventListener('click', () => sendText(q));
      answers.appendChild(c);
    }
    pad.appendChild(answers);
    if (chat.commands.length) {
      const cmds = padRow('pad-cmds');
      for (const cmd of chat.commands.slice(0, 30)) {
        const c = el('button', 'chip key'); c.type = 'button'; c.textContent = '/' + cmd.name;
        c.title = cmd.description || '';
        c.addEventListener('click', () => {
          if (cmd.input) { const p = $('prompt'); p.value = '/' + cmd.name + ' '; autosize(); updateComposer(); p.focus(); }
          else sendText('/' + cmd.name);
        });
        cmds.appendChild(c);
      }
      pad.appendChild(cmds);
    }
    padExtraActions(pad);
  }

  $('pad-toggle').addEventListener('click', () => {
    const pad = $('pad');
    pad.hidden = !pad.hidden;
    $('pad-toggle').classList.toggle('on', !pad.hidden);
    if (!pad.hidden) renderPad();
    measureComposer();
  });

  // ------------------------------------------------------------ composer

  const promptEl = $('prompt');
  function autosize() {
    promptEl.style.height = 'auto';
    promptEl.style.height = Math.min(promptEl.scrollHeight + 2, window.innerHeight * 0.4) + 'px';
    measureComposer();
  }
  function measureComposer() {
    const h = $('composer').offsetHeight + ($('belt').hidden ? 0 : $('belt').offsetHeight) + ($('pad').hidden ? 0 : $('pad').offsetHeight);
    document.documentElement.style.setProperty('--composer-h', h + 'px');
  }
  promptEl.addEventListener('input', () => {
    autosize(); updateComposer();
    if (chat.pid) sessionStorage.setItem('acp-draft-' + chat.pid, promptEl.value);
  });
  promptEl.addEventListener('keydown', e => {
    // Phones: Enter is a newline (dictation-friendly), send with the button.
    if (e.key === 'Enter' && !e.shiftKey && (!isTouch || e.ctrlKey || e.metaKey)) { e.preventDefault(); submitComposer(); }
  });
  promptEl.addEventListener('focus', () => setTimeout(() => { if (atBottom) scrollToBottom(); }, 250));
  $('composer').addEventListener('submit', e => { e.preventDefault(); if (sendHeld) { sendHeld = false; return; } submitComposer(); });
  // Long-press Send queues the message for after the running turn.
  let sendHeld = false, holdTimer = null;
  $('send-btn').addEventListener('pointerdown', () => {
    sendHeld = false;
    clearTimeout(holdTimer);
    holdTimer = setTimeout(() => {
      if ($('send-btn').disabled) return;
      sendHeld = true;
      if (navigator.vibrate) navigator.vibrate(15);
      submitComposer('queue');
    }, 500);
  });
  ['pointerup', 'pointercancel', 'pointerleave'].forEach(t => $('send-btn').addEventListener(t, () => clearTimeout(holdTimer)));
  $('send-btn').addEventListener('contextmenu', e => e.preventDefault());
  function submitComposer(mode) {
    if (sendText(promptEl.value, mode)) {
      promptEl.value = '';
      if (chat.pid) sessionStorage.removeItem('acp-draft-' + chat.pid);
      autosize(); updateComposer();
    }
  }

  // ----- quoting

  function setQuote(text) {
    chat.quote = text;
    $('quote-text').textContent = text.replace(/\s+/g, ' ');
    $('quote-chip').hidden = false;
    measureComposer();
  }
  function clearQuote() { chat.quote = null; $('quote-chip').hidden = true; measureComposer(); }
  $('quote-clear').addEventListener('click', clearQuote);

  function quoteFromItem(it) {
    const sel = String(window.getSelection() || '').trim();
    let t = sel && it.el.contains(window.getSelection().anchorNode) ? sel : it.text;
    t = t.trim().replace(STATUS_ACK, "");
    if (t.length > 600) t = t.slice(0, 600).replace(/\s+\S*$/, '') + ' …';
    return t;
  }

  // ------------------------------------------------------------- scroll

  function scrollToBottom() {
    thread.scrollTop = thread.scrollHeight;
    atBottom = true;
    $('to-bottom').classList.remove('show');
  }
  // One scroll owner: while pinBottom is set, the thread stays pinned to the
  // bottom. The ResizeObserver re-pins on every #thread-inner resize, so late
  // layout (KaTeX, images) that grows the thread after the last scrollToBottom
  // does not strand the reader mid-thread. The moment the user touches or
  // wheels, releasePin() hands the scroll back to them for good.
  let pinBottom = false;
  function startPin() { pinBottom = true; scrollToBottom(); }
  function releasePin() { pinBottom = false; }
  function syncAtBottom() {
    atBottom = thread.scrollHeight - thread.clientHeight - thread.scrollTop < 80;
    $('to-bottom').classList.toggle('show', !atBottom);
  }
  // A scroll anchor is either "at bottom" or the top visible item (its model
  // id, stable across re-renders of the same history) plus how far its top
  // sits below the thread's top edge. It survives a wipe + re-render.
  function captureAnchor() {
    if (atBottom) return { bottom: true };
    const tt = thread.getBoundingClientRect().top;
    for (const k of inner.children) {
      // Tool runs fold into a summary (and hide), so anchor on a message item.
      if (k.classList && k.classList.contains('item') && !k.classList.contains('tool')) {
        const r = k.getBoundingClientRect();
        if (r.bottom > tt + 1) return { itemId: +k.dataset.iid, offset: Math.round(r.top - tt) };
      }
    }
    return { bottom: true };
  }
  function restoreAnchor(a) {
    if (!a) return;
    if (a.bottom) { startPin(); return; }
    releasePin();
    const el = inner.querySelector('.item[data-iid="' + a.itemId + '"]');
    if (el) {
      const d = el.getBoundingClientRect().top - thread.getBoundingClientRect().top - a.offset;
      thread.scrollTop += d; // one instant jump, never smooth
    } else {
      startPin(); // anchor item did not render: fall back to bottom
    }
    syncAtBottom();
  }
  new ResizeObserver(() => { if (pinBottom) scrollToBottom(); }).observe(inner);
  thread.addEventListener('scroll', () => {
    syncAtBottom();
    if (!atBottom) releasePin();
  }, { passive: true });
  $('to-bottom').addEventListener('click', scrollToBottom);

  // Links and code blocks inside the thread.
  thread.addEventListener('click', e => {
    const copy = e.target.closest('pre .copy');
    if (copy) {
      const code = copy.parentElement.querySelector('code');
      navigator.clipboard.writeText(code ? code.textContent : '').then(() => toast('Copied'), () => toast('Copy failed', true));
      return;
    }
    if (handleDocLink(e, chat.cwd, openEdit)) return;
  });

  // ------------------------------------------------------------ gestures

  // Right-edge swipe inwards = Back (Boox style): closes an open sheet, else
  // goes back one view; does nothing on the dashboard.
  if (window.Gestures && Gestures.edgeBack) Gestures.edgeBack(() => {
    if ($('fig-view') && $('fig-view').classList.contains('show')) closeFigure();
    else if (openSheetId) closeSheet();
    else if (state.view === 'edit' && popJump()) { /* back to the reading spot */ }
    else if (state.view !== 'dash') history.back();
  });

  // Chat: a short horizontal drag on a message quotes it (Telegram-style,
  // drag left); a long drag or a drag on empty space pages to the
  // neighbouring session, like Collie's pane pager.
  const QUOTE_MAX = 84, PAGE_AT = 120;
  let sw = null;
  function neighbor(dir) {
    const ord = ordered();
    const i = ord.findIndex(s => s.pid === chat.pid);
    if (i < 0 || ord.length < 2) return null;
    return ord[(i + dir + ord.length) % ord.length];
  }
  // Ghost pane: while dragging, the neighbour's real (parked) thread slides
  // in beside the current one, 1:1 with the finger. Its nodes are borrowed
  // from the parked fragment and handed back when the drag ends.
  let ghost = null;
  function ghostShow(dir) {
    const nb = neighbor(dir);
    const e = nb && parked.get(nb.pid);
    if (!e || e.dead) { ghostHide(); return null; }
    if (ghost && ghost.pid === nb.pid) return ghost;
    ghostHide();
    const r = thread.getBoundingClientRect();
    const g = el('div', 'ghost-pane');
    g.style.left = r.left + 'px'; g.style.top = r.top + 'px'; g.style.width = r.width + 'px'; g.style.height = r.height + 'px';
    const gi = el('div', 'ghost-inner');
    gi.appendChild(e.frag);
    g.appendChild(gi);
    thread.parentNode.appendChild(g);
    g.scrollTop = e.scroll < 0 ? g.scrollHeight : e.scroll;
    ghost = { pid: nb.pid, dir, el: g, gi, entry: e, w: r.width };
    return ghost;
  }
  function ghostHide() {
    if (!ghost) return;
    const f = document.createDocumentFragment();
    while (ghost.gi.firstChild) f.appendChild(ghost.gi.firstChild);
    ghost.entry.frag = f;
    ghost.el.remove();
    ghost = null;
  }
  function pageMove(dx) {
    inner.classList.add('dragging');
    inner.style.transform = 'translateX(' + dx + 'px)';
    const g = ghostShow(dx < 0 ? 1 : -1);
    if (g) {
      g.el.classList.add('dragging');
      g.el.style.transform = 'translateX(' + (dx < 0 ? g.w + dx : -g.w + dx) + 'px)';
      $('peek-left').classList.remove('show'); $('peek-right').classList.remove('show');
      return;
    }
    const nb = neighbor(dx < 0 ? 1 : -1);
    const peek = dx < 0 ? $('peek-right') : $('peek-left');
    const other = dx < 0 ? $('peek-left') : $('peek-right');
    other.classList.remove('show');
    if (nb) { peek.textContent = (dx < 0 ? '' : '‹ ') + sessionName(nb) + (dx < 0 ? ' ›' : ''); peek.classList.toggle('show', Math.abs(dx) > 40); }
  }
  function pageReset() {
    inner.classList.remove('dragging');
    inner.style.transform = '';
    $('peek-left').classList.remove('show');
    $('peek-right').classList.remove('show');
    if (ghost) {
      const g = ghost;
      g.el.classList.remove('dragging');
      g.el.style.transform = 'translateX(' + (g.dir > 0 ? g.w : -g.w) + 'px)';
      setTimeout(() => { if (ghost === g) ghostHide(); }, 170);
    }
  }
  function switchSession(dir) {
    const nb = neighbor(dir);
    if (!nb) { pageReset(); return; }
    if (ghost && ghost.pid === nb.pid) {
      // Settle both panes, then swap in the parked chat under the ghost.
      const g = ghost;
      inner.classList.remove('dragging'); g.el.classList.remove('dragging');
      inner.style.transform = 'translateX(' + (dir > 0 ? -g.w : g.w) + 'px)';
      g.el.style.transform = 'translateX(0)';
      setTimeout(() => {
        if (ghost !== g) return;
        ghostHide();
        inner.classList.add('dragging');
        inner.style.transform = '';
        navigate({ view: 'chat', pid: nb.pid }, true);
        requestAnimationFrame(() => inner.classList.remove('dragging'));
      }, 150);
      return;
    }
    inner.classList.remove('dragging');
    inner.style.transform = 'translateX(' + (dir > 0 ? -100 : 100) + '%)';
    setTimeout(() => {
      pageReset();
      inner.classList.add('dragging');
      navigate({ view: 'chat', pid: nb.pid }, true);
      inner.style.transform = 'translateX(' + (dir > 0 ? 30 : -30) + '%)';
      requestAnimationFrame(() => { inner.classList.remove('dragging'); inner.style.transform = ''; });
    }, 160);
  }
  function itemReset(it) {
    if (!it || !it.el) return;
    it.el.classList.remove('swiping'); it.el.classList.add('snap');
    it.el.style.transform = '';
    const r = it.el.querySelector('.swipe-reply'); if (r) { r.style.opacity = ''; r.style.transform = ''; }
    setTimeout(() => it.el && it.el.classList.remove('snap'), 220);
  }
  // Long-press a message to quote it.
  let lpTimer = null, lpAt = null;
  thread.addEventListener('pointerdown', e => {
    const node = e.target.closest('.item.quotable');
    if (!node || e.target.closest('a, button')) return;
    lpAt = { x: e.clientX, y: e.clientY };
    clearTimeout(lpTimer);
    lpTimer = setTimeout(() => {
      if (getSelection && String(getSelection()).length) return;
      const it = node._item || chat.items[+node.dataset.iid];
      if (!it) return;
      setQuote(quoteFromItem(it));
      if (navigator.vibrate) navigator.vibrate(12);
      node.classList.add('lp-flash'); setTimeout(() => node.classList.remove('lp-flash'), 300);
    }, 480);
  });
  thread.addEventListener('pointermove', e => { if (lpAt && Math.hypot(e.clientX - lpAt.x, e.clientY - lpAt.y) > 8) { clearTimeout(lpTimer); lpAt = null; } });
  ['pointerup', 'pointercancel'].forEach(t => thread.addEventListener(t, () => { clearTimeout(lpTimer); lpAt = null; }));

  Gestures.hswipe(thread, {
    start(target, dx) {
      // Horizontal swipes always page (a fidget-fast pager); quoting is a
      // long-press on a message or its reply button.
      clearTimeout(lpTimer);
      sw = { mode: 'page' };
      return true;
    },
    move(dx) {
      if (sw.mode === 'quote') {
        if (dx > 0 || dx < -PAGE_AT) { itemReset(sw.item); sw.mode = 'page'; }
        else {
          const x = Math.max(dx, -QUOTE_MAX - (Math.max(0, -dx - QUOTE_MAX) * 0.2));
          const e = sw.item.el;
          e.classList.add('swiping');
          e.style.transform = 'translateX(' + x + 'px)';
          const r = e.querySelector('.swipe-reply');
          const k = Math.min(1, -dx / 60);
          r.style.opacity = k; r.style.transform = 'translateY(-50%) scale(' + (0.6 + 0.4 * k) + ')';
          return;
        }
      }
      pageMove(dx);
    },
    end(dx, vx, cancelled) {
      if (sw.mode === 'quote') {
        // A quick flick pages; a slow drag to the reply icon quotes.
        if (!cancelled && vx < -0.7 && dx < -28) { itemReset(sw.item); switchSession(1); sw = null; return; }
        if (!cancelled && dx <= -56) { setQuote(quoteFromItem(sw.item)); if (navigator.vibrate) navigator.vibrate(10); promptEl.focus(); }
        itemReset(sw.item);
      } else {
        const w = thread.clientWidth;
        if (!cancelled && (Math.abs(dx) > w * 0.18 || (Math.abs(vx) > 0.3 && Math.abs(dx) > 28))) switchSession(dx < 0 ? 1 : -1);
        else pageReset();
      }
      sw = null;
    },
  });
  // The title bar pages too.
  Gestures.hswipe($('chat-title-wrap'), {
    start() { return true; },
    move(dx) { pageMove(dx); },
    end(dx, vx, cancelled) {
      if (!cancelled && (Math.abs(dx) > 60 || (Math.abs(vx) > 0.3 && Math.abs(dx) > 24))) switchSession(dx < 0 ? 1 : -1); else pageReset();
    },
  });

  Gestures.pulldown($('dash-list'), $('dash-pull'), openWaiting);
  Gestures.pulldown(thread, $('chat-pull'), openWaiting);

  function openWaiting() {
    refreshSessions();
    const list = $('waiting-list');
    list.textContent = '';
    const w = ordered().filter(needsYou);
    if (!w.length) list.appendChild(el('div', 'empty', '<b>Nothing waiting</b>No agent needs you right now.'));
    for (const s of w) {
      const b = el('button', 'row');
      b.innerHTML = '<span class="ico">' + svgIcon(s.state === 'permission' ? 'flag' : 'dot') + '</span><span class="lbl">' + esc(sessionName(s)) +
        '<small>' + esc(s.state === 'permission' ? 'Permission requested' : (s.lastAgent || 'Finished')) + '</small></span>';
      b.addEventListener('click', () => navigate({ view: 'chat', pid: s.pid }, state.view === 'chat'));
      list.appendChild(b);
    }
    openSheet('sheet-waiting');
  }
  $('chat-waiting').addEventListener('click', openWaiting);

  // ----------------------------------------------------------- chat menu

  function chatMenu() {
    const s = sessions.find(x => x.pid === chat.pid) || { pid: chat.pid, bufferName: chat.bufferName, cwd: chat.cwd };
    const rows = [];
    // Model and mode: one compact row of two chips (replaces the old
    // overlapping "Model" label rows).
    const opt = modelOption();
    const mm = [];
    if (opt) mm.push('<button type="button" class="mm-chip' + (opt.name ? '' : ' on') + '" data-mm="model"><i>✷</i><span>' + esc(modelLabel()) + '</span></button>');
    else if (chat.agentName) mm.push('<span class="mm-chip plain"><i>✷</i><span>' + esc(chat.agentName) + '</span></span>');
    if (chat.modes.length) mm.push('<button type="button" class="mm-chip" data-mm="mode"><i>◇</i><span>' + esc(modeLabel()) + '</span></button>');
    if (mm.length) rows.push({ html: mm.join(''), cls: 'mm-row', mount: d => {
      const bm = d.querySelector('[data-mm="model"]');
      if (bm) bm.addEventListener('click', () => { closeSheetNow(); pickModel(opt); });
      const bd = d.querySelector('[data-mm="mode"]');
      if (bd) bd.addEventListener('click', () => { closeSheetNow(); pickMode(); });
    } });
    rows.push({ ico: '▤', label: 'Browse files', sub: shortPath(chat.cwd), act: () => openFiles(chat.cwd) });
    rows.push({ ico: '❏', label: 'Reports', act: () => navigate({ view: 'reports' }) });
    rows.push({ ico: 'keys', label: 'Commands', act: () => openCommands() });
    rows.push({ ico: '+', label: 'New agent here', sub: shortPath(chat.cwd), act: () => openNewAgent(chat.cwd) });
    rows.push({ ico: '✎', label: 'Rename session', act: renameChat });
    rows.push({ ico: 'inbox', label: 'Quick capture', act: openCapture });
    rows.push({ ico: 'markup', label: 'Mark up', sub: 'pin and draw on this screen, send it to an agent', act: startMarkup });
    if (s.sessionId || s.bufferName) rows.push({ ico: '✕', label: 'Close session', danger: true, act: () => killSession(s) });
    if (chat.busy) rows.push({ ico: 'ring', label: 'Stop', sub: 'cancel the turn and unstuck Emacs', danger: true, act: () => stopSheet(true) });
    rows.push({ more: [
      { ico: 'refresh', label: 'Reconnect', act: () => { const pid = chat.pid; disconnectChat(); openChat(pid); } },
    ] });
    menuRows(chat.title || 'Session', rows);
  }
  function pickFrom(title, options, onPick) {
    setTimeout(() => menuRows(title, options.map(o => ({ ico: o.on ? '●' : '', label: o.label, act: () => onPick(o.value) }))), 50);
  }
  $('chat-menu').addEventListener('click', e => { if (lpConsumed($('chat-menu'))) return; chatMenu(); });
  $('chat-back').addEventListener('click', () => history.back());

  // ------------------------------------------------------------- commands
  // The Emacs command allowlist (m1-emacs T12): an M-x style sheet over
  // GET /api/commands and POST /api/command. Hidden commands are the app's
  // own plumbing and never listed; the sheet shows every visible command
  // grouped by group. Simple arguments are prompted inline (string/number
  // fields, choice chips, a file field with a ~/ placeholder). The returned
  // value shows in a toast; errors toast too.
  const cmd = { list: null, filter: '' };
  async function cmdList(force) {
    if (!cmd.list || force) {
      const j = await api('api/commands', undefined, 'GET');
      cmd.list = (j.commands || []).filter(c => !c.hidden);
    }
    return cmd.list;
  }
  function cmdGroups() {
    const out = new Map();
    for (const c of cmd.list) {
      const g = c.group || 'Other';
      if (!out.has(g)) out.set(g, []);
      out.get(g).push(c);
    }
    return out;
  }
  function cmdRow(c) {
    const b = el('button', 'row cmd-row');
    b.innerHTML = '<span class="ico">' + icoHTML('keys') + '</span><span class="lbl">' + esc(c.label || c.name) +
      '<small>' + esc(c.name) + '</small></span>' +
      (c.args && c.args.length ? '<span class="val">' + esc(c.args.map(a => a.name).join(', ')) + '</span>' : '');
    b.addEventListener('click', () => {
      if (c.args && c.args.length) renderCommandArgs(c);
      else runCommand(c, []);
    });
    return b;
  }
  function renderCommands() {
    const list = $('commands-list');
    list.textContent = '';
    const q = cmd.filter.trim().toLowerCase();
    const groups = cmdGroups();
    const keys = [...groups.keys()].sort();
    let shown = 0;
    for (const g of keys) {
      const items = groups.get(g).filter(c => !q || (c.label || c.name).toLowerCase().includes(q) || c.name.toLowerCase().includes(q));
      if (!items.length) continue;
      shown += items.length;
      list.appendChild(el('div', 'section-h', esc(g)));
      for (const c of items) list.appendChild(cmdRow(c));
    }
    if (!shown) list.appendChild(el('div', 'empty', q ? 'No commands match' : 'No commands (is Emacs running?)'));
  }
  async function openCommands() {
    closeSheetNow();
    try {
      await cmdList();
      renderCommands();
      $('commands-hint').textContent = cmd.list.length + ' commands';
      openSheet('sheet-commands');
      setTimeout(() => $('commands-filter').focus(), 80);
    } catch (e) { toast('Commands: ' + e.message, true); }
  }
  $('commands-filter').addEventListener('input', () => { cmd.filter = $('commands-filter').value; renderCommands(); });
  // The gear sheet (Home ⋯) and chat ⋯ both offer Commands.
  $('ap-commands').addEventListener('click', () => { closeSheetNow(); openCommands(); });

  // Inline argument form for a command: one field per declared arg.
  function argField(a, c) {
    const wrap = el('label', 'field cmd-arg');
    wrap.innerHTML = '<span>' + esc(a.name) + '</span>';
    if (a.type === 'choice') {
      const chips = el('div', 'chips');
      (c.choices || []).forEach(ch => {
        const b = el('button', 'chip'); b.type = 'button';
        b.textContent = ch;
        b.addEventListener('click', () => chips.querySelectorAll('.on').forEach(x => x.classList.remove('on')) || b.classList.add('on'));
        chips.appendChild(b);
      });
      wrap.appendChild(chips);
      return wrap;
    }
    const inp = document.createElement('input');
    inp.type = a.type === 'number' ? 'text' : 'text';
    inp.autocapitalize = 'off'; inp.autocorrect = 'off'; inp.spellcheck = false;
    inp.inputMode = a.type === 'number' ? 'decimal' : 'text';
    if (a.type === 'file') { inp.placeholder = '~/'; inp.value = '~/'; }
    else if (a.type === 'number') inp.placeholder = '0';
    wrap.appendChild(inp);
    return wrap;
  }
  function renderCommandArgs(c) {
    const list = $('commands-list');
    list.textContent = '';
    list.appendChild(el('div', 'section-h', esc(c.label || c.name)));
    const form = el('div', 'cmd-form');
    for (const a of c.args || []) form.appendChild(argField(a, c));
    const row = el('div', 'sheet-actions');
    const back = el('button', 'btn ghost', 'Back'); back.type = 'button';
    back.addEventListener('click', renderCommands);
    const run = el('button', 'btn primary', 'Run'); run.type = 'button';
    run.addEventListener('click', () => submitCommand(c));
    row.appendChild(back); row.appendChild(run);
    form.appendChild(row);
    list.appendChild(form);
    const first = list.querySelector('input, .chips .chip');
    if (first) setTimeout(() => first.focus(), 60);
  }
  function submitCommand(c) {
    const args = [];
    for (const a of c.args || []) {
      const wrap = [...$('commands-list').querySelectorAll('.cmd-arg')].find(w => w.querySelector(':scope > span').textContent === a.name);
      if (!wrap) { toast('Missing argument: ' + a.name, true); return; }
      if (a.type === 'choice') {
        const on = wrap.querySelector('.chip.on');
        if (!on) { toast('Pick ' + a.name, true); return; }
        args.push(on.textContent);
        continue;
      }
      const v = wrap.querySelector('input').value;
      if (a.type === 'number') {
        if (!/^-?[0-9]+(\.[0-9]+)?$/.test(v.trim())) { toast(a.name + ': enter a number', true); return; }
        args.push(parseFloat(v.trim()));
      } else {
        args.push(v);
      }
    }
    runCommand(c, args);
  }
  async function runCommand(c, args) {
    const btn = $('commands-list').querySelector('.btn.primary');
    if (btn) btn.disabled = true;
    try {
      const j = await api('api/command', { name: c.name, args });
      if (j.error) toast(j.error, true);
      else if (j.started) toast('Started: ' + (c.label || c.name));
      else toast(j.value != null ? String(j.value) : (c.label || c.name) + ' done');
      if (!(c.args && c.args.length) || !btn) closeSheet();
      else renderCommands();
    } catch (e) {
      toast(e.message, true);
      if (btn) { btn.disabled = false; }
    }
  }

  // ------------------------------------------------------------- capture

  const capText = $('capture-text');
  capText.value = localStorage.getItem('acp-capture-draft') || '';
  capText.addEventListener('input', () => localStorage.setItem('acp-capture-draft', capText.value));
  capText.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); submitCapture(); } });
  function openCapture() {
    openSheet('sheet-capture');
    setTimeout(() => capText.focus(), 60);
  }
  async function submitCapture() {
    const text = capText.value.trim();
    if (!text) { capText.focus(); return; }
    const btn = $('capture-submit');
    btn.disabled = true;
    try {
      const r = await api('api/capture', { text });
      capText.value = '';
      localStorage.removeItem('acp-capture-draft');
      closeSheet();
      toast('Captured: ' + r.heading);
      if (r.file) $('capture-target').textContent = '→ ' + shortPath(r.file).split('/').pop() + ' · Inbox';
    } catch (e) {
      toast('Capture failed: ' + e.message, true);
    } finally { btn.disabled = false; }
  }
  $('capture-submit').addEventListener('click', submitCapture);
  $('dock-capture').addEventListener('click', openCapture);

  // ----------------------------------------------------------- new agent

  function openNewAgent(cwd) {
    const cwds = [...new Set([...sessions.map(s => s.cwd).filter(Boolean), ...JSON.parse(localStorage.getItem('acp-recent-cwds') || '[]')])].slice(0, 8);
    $('new-cwd').value = cwd ? openedPath(cwd) : (cwds[0] ? openedPath(cwds[0]) : '~');
    $('new-cwd-list').innerHTML = cwds.map(c => '<option value="' + esc(openedPath(c)) + '">').join('');
    const chips = $('new-cwd-chips');
    chips.textContent = '';
    for (const c of ['~', ...cwds.map(openedPath)].filter((v, i, a) => a.indexOf(v) === i)) {
      const b = el('button', 'chip'); b.type = 'button'; b.innerHTML = boldLastSegment(c);
      b.addEventListener('click', () => { $('new-cwd').value = c; });
      chips.appendChild(b);
    }
    // Harness pick, remembered per device (handleSpawn maps it to an agent-shell config).
    const hv = localStorage.getItem('acp-new-harness') || 'hermes';
    $('new-harness').querySelectorAll('button').forEach(x => x.classList.toggle('on', x.dataset.v === hv));
    setTimeout(() => openSheet('sheet-new'), 30);
  }
  $('dock-new').addEventListener('click', () => openNewAgent());
  $('new-harness').addEventListener('click', e => {
    const b = e.target.closest('button[data-v]');
    if (!b) return;
    $('new-harness').querySelectorAll('button').forEach(x => x.classList.toggle('on', x === b));
    localStorage.setItem('acp-new-harness', b.dataset.v);
  });
  $('new-submit').addEventListener('click', async () => {
    const cwd = $('new-cwd').value.trim() || '~';
    const task = $('new-task').value.trim();
    const btn = $('new-submit');
    btn.disabled = true;
    const before = new Set(sessions.map(s => s.pid));
    try {
      const hb = $('new-harness').querySelector('button.on');
      const r = await api('api/spawn', { cwd, harness: hb ? hb.dataset.v : 'hermes' });
      const recent = JSON.parse(localStorage.getItem('acp-recent-cwds') || '[]').filter(c => c !== r.cwd);
      localStorage.setItem('acp-recent-cwds', JSON.stringify([r.cwd, ...recent].slice(0, 6)));
      $('new-task').value = '';
      closeSheet();
      toast('Starting Hermes in ' + shortPath(r.cwd) + '…');
      const t0 = Date.now();
      const poll = async () => {
        await refreshSessions();
        const fresh = sessions.find(s => !before.has(s.pid));
        if (fresh) {
          navigate({ view: 'chat', pid: fresh.pid });
          if (task) chat.firstMessage = task;
          return;
        }
        if (Date.now() - t0 < 40000) setTimeout(poll, 1500);
        else toast('Agent did not appear yet; check Emacs', true);
      };
      setTimeout(poll, 1500);
    } catch (e) {
      toast('Start failed: ' + e.message, true);
    } finally { btn.disabled = false; }
  });

  // --------------------------------------------------------------- files

  let filesPath = '';
  async function openFiles(dir) {
    $('files-view').hidden = true;
    $('files-list').hidden = false;
    setTimeout(() => openSheet('sheet-files'), 30);
    await listFiles(dir || chat.cwd || '~');
  }
  async function listFiles(dir) {
    const list = $('files-list');
    list.innerHTML = '<div class="doc-loading">Loading…</div>';
    try {
      const r = await api('files/list', { path: dir });
      filesPath = r.path;
      $('files-path').textContent = shortPath(r.path);
      list.textContent = '';
      const files = (r.files || []).sort((a, b) => (b.isDir - a.isDir) || a.name.localeCompare(b.name));
      for (const f of files) {
        const b = el('button', 'row');
        const full = r.path.replace(/\/$/, '') + '/' + f.name;
        b.innerHTML = '<span class="ico">' + (f.isDir ? '▸' : /\.(org|md)$/.test(f.name) ? '❏' : '·') + '</span><span class="lbl">' + esc(f.name) + '</span>' +
          (f.isDir ? '' : '<span class="val">' + fmtSize(f.size) + '</span>');
        b.addEventListener('click', () => {
          if (f.isDir) listFiles(full);
          else if (/\.(org|md|markdown)$/i.test(f.name)) { closeSheetNow(); openDoc(full); }
          else viewFile(full);
        });
        list.appendChild(b);
      }
      if (!files.length) list.appendChild(el('div', 'empty', 'Empty directory'));
    } catch (e) { list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
  }
  async function viewFile(p) {
    try {
      const r = await api('files/read', { path: p });
      $('files-path').textContent = shortPath(p);
      $('files-view').textContent = r.content;
      $('files-view').hidden = false;
      markHS($('files-view'));
      $('files-list').hidden = true;
    } catch (e) { toast(e.message, true); }
  }
  function fmtSize(n) { return n < 1024 ? n + ' B' : n < 1048576 ? (n / 1024).toFixed(1) + ' K' : (n / 1048576).toFixed(1) + ' M'; }
  $('files-up').addEventListener('click', () => {
    if (!$('files-view').hidden) { $('files-view').hidden = true; $('files-list').hidden = false; $('files-path').textContent = shortPath(filesPath); return; }
    listFiles(filesPath.replace(/\/[^/]+\/?$/, '') || '/');
  });

  // ------------------------------------------------------------- reports
  // The list comes from a warm in-memory cache on the server (background
  // scan) and is mirrored in localStorage, so the last list paints on open
  // while the fresh one loads. Rows: title + "project / file"; the time
  // lives in the day headers and the full path behind long-press/⋯.
  const REP_LS = 'acp-reports-cache';
  const REP_SORTS = ['changed', 'written', 'az'];
  const REP_SORT_LABEL = { changed: 'Changed', written: 'Written', az: 'A–Z' };
  const REP_SORT_SUB = { changed: 'changed', written: 'written', az: 'A–Z' };
  let reports = [], repSort = 'changed';
  try {
    const s = localStorage.getItem('acp-reports-sort');
    if (REP_SORTS.includes(s)) repSort = s;
    const c = JSON.parse(localStorage.getItem(REP_LS) || 'null');
    if (c && Array.isArray(c.reports)) reports = c.reports;
  } catch (_) {}

  function repYmd(d) {
    return d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0');
  }
  function repSortList(list, mode) {
    const out = list.slice();
    if (mode === 'az') {
      const t = r => (r.title || r.name || '').toLowerCase();
      out.sort((a, b) => t(a) < t(b) ? -1 : t(a) > t(b) ? 1 : a.path < b.path ? -1 : 1);
    } else if (mode === 'written') {
      const day = r => r.date || repYmd(new Date(r.mtime * 1000));
      out.sort((a, b) => day(a) !== day(b) ? (day(a) < day(b) ? 1 : -1) : b.mtime - a.mtime);
    } else {
      out.sort((a, b) => b.mtime !== a.mtime ? b.mtime - a.mtime : (a.path < b.path ? -1 : 1));
    }
    return out;
  }
  async function loadReports() {
    const list = $('reports-list');
    if (reports.length) renderReports();
    else list.innerHTML = '<div class="doc-loading">Loading…</div>';
    try {
      const r = await api('api/reports', undefined, 'GET');
      reports = r.reports || [];
      try { localStorage.setItem(REP_LS, JSON.stringify({ reports, at: Date.now() })); } catch (_) {}
      renderReports();
    } catch (e) { if (!reports.length) list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
  }
  function reportMenu(r) {
    menuRows(r.title || r.name, [
      { ico: '›', label: 'Open', act: () => openDoc(r.path) },
      { ico: '⧉', label: 'Copy path', sub: shortPath(r.path), act: () => navigator.clipboard.writeText(r.path).then(() => toast('Copied'), () => toast('Copy failed', true)) },
    ]);
  }
  function renderReports() {
    const q = $('reports-filter').value.trim().toLowerCase();
    const list = $('reports-list');
    list.textContent = '';
    $('reports-sort-label').textContent = REP_SORT_LABEL[repSort];
    $('reports-sub').textContent = reports.length + (reports.length === 1 ? ' report' : ' reports') + ' · ' + REP_SORT_SUB[repSort];
    const items = repSortList(reports.filter(r => !q || ((r.title || r.name) + ' ' + r.path + ' ' + (r.project || '') + ' ' + (r.file || '')).toLowerCase().includes(q)), repSort);
    let day = '';
    const today = new Date().toDateString(), yest = new Date(Date.now() - 864e5).toDateString();
    for (const r of items) {
      let label = '';
      const d = new Date(r.mtime * 1000);
      if (repSort === 'changed') label = d.toDateString() === today ? 'Today' : d.toDateString() === yest ? 'Yesterday' : d.toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' });
      else if (repSort === 'written') label = (r.date ? new Date(r.date + 'T12:00:00') : new Date(r.mtime * 1000)).toLocaleDateString([], { year: 'numeric', month: 'short', day: 'numeric' });
      if (label && label !== day) { day = label; list.appendChild(el('div', 'day-h', esc(label))); }
      const b = el('button', 'rep');
      const proj = r.project || (r.root && r.path.startsWith(r.root) ? (r.path.slice(r.root.length).split('/').filter(Boolean)[0] || r.root.split('/').pop()) : '');
      b.innerHTML = '<div class="rep-top"><div class="t">' + esc(r.title || r.name) + '</div><span class="rep-more" aria-hidden="true">⋯</span></div>' +
        '<div class="m">' + (proj ? '<span class="rep-proj">' + esc(proj) + '</span> / ' : '') + esc(r.file || r.name) + '</div>';
      let lp = null, fired = false, x0 = 0, y0 = 0;
      b.addEventListener('pointerdown', e => {
        fired = false; x0 = e.clientX; y0 = e.clientY;
        clearTimeout(lp);
        lp = setTimeout(() => { fired = true; if (navigator.vibrate) navigator.vibrate(10); reportMenu(r); }, 480);
      });
      b.addEventListener('pointermove', e => { if (Math.abs(e.clientX - x0) + Math.abs(e.clientY - y0) > 10) clearTimeout(lp); });
      for (const ev of ['pointerup', 'pointercancel', 'pointerleave']) b.addEventListener(ev, () => clearTimeout(lp));
      b.addEventListener('contextmenu', e => { e.preventDefault(); reportMenu(r); });
      b.addEventListener('click', e => {
        if (fired) { fired = false; return; }
        if (e.target.closest('.rep-more')) { reportMenu(r); return; }
        openDoc(r.path);
      });
      list.appendChild(b);
    }
    if (!items.length) list.appendChild(el('div', 'empty', '<b>No reports</b>' + (q ? 'Nothing matches the filter.' : 'No recent .org files under the report roots.')));
  }
  $('reports-filter').addEventListener('input', renderReports);
  $('reports-sort').addEventListener('click', () => {
    repSort = REP_SORTS[(REP_SORTS.indexOf(repSort) + 1) % REP_SORTS.length];
    try { localStorage.setItem('acp-reports-sort', repSort); } catch (_) {}
    renderReports();
  });
  $('dock-reports').addEventListener('click', () => navigate({ view: 'reports' }));
  $('reports-back').addEventListener('click', () => history.back());

  // ------------------------------------------------------ document viewer

  const docState = { path: null };
  function openDoc(path, anchor) { navigate(anchor ? { view: 'doc', path, anchor } : { view: 'doc', path }); }

  // Org links like paper.org::*Heading export as paper.org#heading-slug;
  // find the element by id, else the heading whose text slugs to the anchor.
  const slug = s => s.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '');
  function jumpToAnchor(anchor) {
    const body = $('doc-body');
    let t = null;
    try { t = body.querySelector('#' + CSS.escape(anchor)); } catch (_) {}
    if (!t) {
      const want = slug(anchor.replace(/^\*/, ''));
      t = [...body.querySelectorAll('h1, h2, h3, h4, h5, h6')].find(h => slug(h.textContent) === want || slug(h.textContent).endsWith(want));
    }
    if (t) revealAndScroll(t); else toast('Heading not found: ' + anchor);
  }

  async function loadDoc(path, anchor) {
    docState.path = path;
    docState.real = null;
    const body = $('doc-body');
    const name = path.split('/').pop();
    $('doc-title').textContent = name;
    document.title = name;
    $('doc').classList.remove('bar-hidden');
    body.className = 'md';
    body._mdBlocks = null;
    body.innerHTML = '<div class="doc-loading">Rendering…</div>';
    $('doc-scroll').scrollTop = 0;
    try {
      const r = await api('api/org?path=' + encodeURIComponent(path), undefined, 'GET');
      if (docState.path !== path) return;
      docState.dir = r.path.replace(/\/[^/]+$/, '');
      docState.real = r.path;
      if (r.title) { $('doc-title').textContent = r.title; document.title = r.title; }
      syncBarH('doc');
      if (r.markdown !== undefined) {
        body.textContent = '';
        body._mdBlocks = null;
        AcpMd.renderInto(body, r.markdown);
      } else {
        body.className = 'md org';
        body.innerHTML = AcpMd.sanitize(r.html);
        if (r.title) { const h = el('h1', 'title'); h.textContent = r.title; body.insertBefore(h, body.firstChild); }
        postprocessOrg(body);
      }
      markHS(body);
      if (anchor) requestAnimationFrame(() => jumpToAnchor(anchor));
    } catch (e) {
      if (docState.path === path) body.innerHTML = '<div class="err">' + esc(e.message) + '</div>';
    }
  }

  function postprocessOrg(root) {
    root.querySelectorAll('table').forEach(t => {
      if (t.parentElement.classList.contains('table-wrap')) return;
      const w = el('div', 'table-wrap'); t.replaceWith(w); w.appendChild(t);
    });
    root.querySelectorAll('pre').forEach(pre => {
      if (pre.querySelector('code')) return;
      const code = document.createElement('code'); code.textContent = pre.textContent;
      pre.textContent = ''; pre.appendChild(code);
    });
    AcpMd.renderMathInText(root);
  }

  // Collapsible headings: tapping h2-h5 folds its outline container.
  $('doc-body').addEventListener('click', e => {
    const h = e.target.closest('h2, h3, h4, h5');
    if (h && !e.target.closest('a') && h.parentElement && /\boutline-\d/.test(h.parentElement.className)) {
      h.parentElement.classList.toggle('collapsed');
      return;
    }
    const copy = e.target.closest('pre .copy');
    if (copy) { navigator.clipboard.writeText(copy.parentElement.textContent.replace(/^copy/, '')); toast('Copied'); return; }
    const a = e.target.closest('a');
    if (a && a.getAttribute('href') && a.getAttribute('href').startsWith('#')) {
      const t = document.getElementById(decodeURIComponent(a.getAttribute('href').slice(1)));
      if (t) { e.preventDefault(); revealAndScroll(t); }
      return;
    }
    handleDocLink(e, docState.dir);
  });

  function revealAndScroll(t) {
    for (let p = t.parentElement; p && p !== $('doc-body'); p = p.parentElement) p.classList.remove('collapsed');
    if (t.parentElement) t.parentElement.classList.remove('collapsed');
    t.scrollIntoView({ block: 'start' });
  }

  // Opens .org/.md paths (links, `code` paths, bare paths in text) with
  // open (default: the document viewer; chat passes the editor).
  function handleDocLink(e, baseDir, open) {
    let p = null, anchor = null;
    const a = e.target.closest('a');
    if (a) {
      const href = a.getAttribute('href') || '';
      if (/^https?:/i.test(href)) return false;
      const m = href.match(/(?:#|::)(.+)$/);
      if (m) anchor = decodeURIComponent(m[1]);
      const clean = decodeURIComponent(href.replace(/^file:\/\//, '').replace(/(::|[#?]).*$/, ''));
      if (/\.(org|md|png|jpe?g|gif|webp|svg)$/i.test(clean)) p = clean;
    } else {
      const c = e.target.closest('code.org-path, .org-path');
      if (c) p = c.textContent.trim();
    }
    if (!p) return false;
    e.preventDefault();
    if (!p.startsWith('/') && !p.startsWith('~')) p = (baseDir || '~') + '/' + p.replace(/^\.\//, '');
    // Image paths open full screen (pinch-zoom, swipe down closes).
    if (/\.(png|jpe?g|gif|webp|svg)$/i.test(p)) { openFigure({ src: 'api/file?path=' + encodeURIComponent(p), captionHTML: esc(p.split('/').pop()) }); return true; }
    if (open) open(p); else openDoc(p, anchor);
    return true;
  }


  // ------------------------------------------------------------- editor
  // CodeMirror (lazy-loaded bundle) over /api/doc. The doc is the Emacs
  // buffer: GET visits it (unsaved edits + the phone's point), and typing
  // sends [from,to,text] change ranges (code points) against the buffer's
  // tick, debounced. A stale tick conflicts and re-applies on top.

  const edit = {
    path: null, real: null, cm: null, dirty: false, saving: false, conflict: null,
    tick: 0, point: 0, savedText: '', readOnly: false, fallback: false,
    reading: false, pair: null, name: '', title: '', openedMs: 0, suppress: false,
  };
  // Timers: saveTimer debounces edits (~600 ms), pointTimer debounces the
  // phone point (~800 ms) on scroll/caret moves.
  let saveTimer, pointTimer;
  let editorLib = null;
  // The bundle URL carries the server's content-hash stamp (?v=…), so a
  // phone that cached an old copy (service worker or HTTP cache) fetches
  // the new one as soon as the build changes; markup reports record it.
  function loadEditorLib() {
    if (window.AcpEditor) return Promise.resolve();
    if (!editorLib) {
      editorLib = new Promise((resolve, reject) => {
        const s = document.createElement('script');
        const v = window.ACP_EDITOR_V;
        s.src = 'static/vendor/codemirror.bundle.js' + (v ? '?v=' + encodeURIComponent(v) : '');
        s.onload = resolve;
        s.onerror = () => { editorLib = null; reject(new Error('editor failed to load')); };
        document.head.appendChild(s);
      });
    }
    return editorLib;
  }

  function openEdit(path) { navigate({ view: 'edit', path }); }

  // #+title: (org) or the first # heading (markdown), for the top bar.
  function docTitle(text) {
    const head = text.slice(0, 4000);
    const m = head.match(/^[ \t]*#\+title:[ \t]*(.+)$/im) || head.match(/^# (.+)$/m);
    return m ? m[1].trim().replace(/\[\[(?:[^\]]*)\]\[([^\]]*)\]\]/g, '$1') : '';
  }

  // Paths in links resolve against the directory of the file as opened
  // (keeps ~/Dropbox rather than its symlink target in titles).
  function normPath(p) {
    const abs = p.startsWith('/');
    const out = [];
    for (const seg of p.split('/')) {
      if (!seg || seg === '.') continue;
      if (seg === '..' && out.length && out[out.length - 1] !== '..' && out[out.length - 1] !== '~') out.pop();
      else out.push(seg);
    }
    return (abs ? '/' : '') + out.join('/');
  }
  function resolveRel(file, docPath) {
    file = file.replace(/^file:/i, '');
    if (file.startsWith('/') || file.startsWith('~')) return normPath(file);
    const base = (docPath || edit.path || edit.real || '~/x').replace(/\/[^/]*$/, '');
    return normPath(base + '/' + file);
  }
  const IMG_RE = /\.(png|jpe?g|gif|webp|svg)$/i;
  function editImageUrl(target) {
    const t = target.replace(/^file:/i, '').replace(/::.*$/, '').trim();
    if (!IMG_RE.test(t) || /^[a-z]+:/i.test(t)) return null; // remote images are blocked by the CSP
    return 'api/file?path=' + encodeURIComponent(resolveRel(t, edit.path));
  }
  function jumpEdit(anchor) {
    if (!edit.cm) return;
    rp.armed = true; rp.userMoved = true; // a deliberate move: remember it
    const from = editScrollTop();
    if (!edit.cm.jump(anchor)) { toast('Heading not found: ' + anchor); return; }
    pushJump(from);
  }

  // ----- jump list (evil's C-o): every in-document jump remembers where you
  // were; a chip offers the way back, and the right-edge swipe pops it first.
  const jumps = { stack: [], path: null, timer: null };
  function editScrollTop() { return edit.cm && edit.cm.view ? edit.cm.view.scrollDOM.scrollTop : null; }
  function pushJump(pos) {
    if (pos == null || !edit.cm) return;
    if (jumps.path !== edit.path) { jumps.stack = []; jumps.path = edit.path; }
    jumps.stack.push(pos);
    if (jumps.stack.length > 30) jumps.stack.shift();
    showJumpChip();
  }
  function popJump() {
    if (!edit.cm || jumps.path !== edit.path || !jumps.stack.length) return false;
    const top = jumps.stack.pop();
    rp.armed = true; rp.userMoved = true;
    edit.cm.view.scrollDOM.scrollTop = top;
    if (jumps.stack.length) showJumpChip(); else hideJumpChip();
    return true;
  }
  function jumpChip() {
    let c = $('jump-back');
    if (!c) {
      c = el('button', 'jump-back');
      c.id = 'jump-back'; c.type = 'button';
      c.innerHTML = svgIcon('right', 'flip') + '<span>Back to where you were</span>';
      c.addEventListener('click', () => popJump());
      document.body.appendChild(c);
    }
    return c;
  }
  function showJumpChip() {
    const c = jumpChip();
    c.classList.add('show');
    clearTimeout(jumps.timer);
    jumps.timer = setTimeout(hideJumpChip, 7000);
  }
  function hideJumpChip() { const c = $('jump-back'); if (c) c.classList.remove('show'); }

  // ----- breadcrumbs: the heading trail at the top of the screen; tap jumps.
  let crumbRaf = 0;
  function updateCrumbs() {
    crumbRaf = 0;
    const bar = $('edit-crumbs');
    if (!bar || !edit.cm || !edit.cm.crumbs) return;
    const hdr = $('edit').querySelector(':scope > .bar');
    if (hdr) $('edit').style.setProperty('--hdr-h', hdr.offsetHeight + 'px');
    const trail = edit.cm.crumbs(edit.cm.topPos());
    const key = trail.map(t => t.pos).join(',');
    if (bar.dataset.key === key) return;
    bar.dataset.key = key;
    bar.textContent = '';
    bar.hidden = !trail.length;
    trail.forEach((t, i) => {
      if (i) bar.appendChild(el('span', 'crumb-sep', '›'));
      const b = el('button', 'crumb');
      b.type = 'button';
      b.textContent = t.title;
      b.addEventListener('click', () => { const from = editScrollTop(); edit.cm.jump(t.pos); pushJump(from); });
      b.addEventListener('contextmenu', e => { e.preventDefault(); openEditToc(); });
      bar.appendChild(b);
    });
  }
  function crumbsOnScroll() { if (!crumbRaf) crumbRaf = requestAnimationFrame(updateCrumbs); }

  // ----- highlights (org-remark) and ask-the-paper
  const remarks = { path: null, list: [], cur: null, sel: null };
  async function loadRemarks(path) {
    remarks.path = path; remarks.list = [];
    if (!/\.org$/i.test(path || '')) return;
    try {
      const r = await api('api/remark?path=' + encodeURIComponent(path), undefined, 'GET');
      if (remarks.path !== path || !edit.cm || !edit.cm.setRemarks) return;
      remarks.list = r.remarks || [];
      edit.cm.setRemarks(remarks.list);
    } catch (_) { /* no highlights is fine */ }
  }
  async function remarkOp(body) {
    const r = await api('api/remark', Object.assign({ path: remarks.path }, body));
    remarks.list = r.remarks || [];
    if (edit.cm && edit.cm.setRemarks) edit.cm.setRemarks(remarks.list);
    return r;
  }
  // Selection toolbar: shows while text is selected in the org view.
  function selBar() {
    let b = $('sel-bar');
    if (b) return b;
    b = el('div', 'sel-bar'); b.id = 'sel-bar';
    const mk = (label, fn) => { const x = el('button', '', label); x.type = 'button'; x.addEventListener('mousedown', e => e.preventDefault()); x.addEventListener('click', fn); b.appendChild(x); };
    mk('Highlight', () => addRemark(false));
    mk('Note', () => addRemark(true));
    mk('Ask', () => { const s = remarks.sel; hideSelBar(); openAsk(s && s.text); });
    mk('Copy', () => { const s = remarks.sel; if (s) navigator.clipboard && navigator.clipboard.writeText(s.text).then(() => toast('Copied')); hideSelBar(); });
    document.body.appendChild(b);
    return b;
  }
  function hideSelBar() { const b = $('sel-bar'); if (b) b.classList.remove('show'); }
  let selTimer = 0;
  document.addEventListener('selectionchange', () => {
    clearTimeout(selTimer);
    selTimer = setTimeout(() => {
      if (state.view !== 'edit' || !edit.cm || !edit.cm.domSelection || !/\.org$/i.test(remarks.path || '')) { hideSelBar(); return; }
      const s = edit.cm.domSelection();
      if (!s) { hideSelBar(); return; }
      remarks.sel = s;
      const b = selBar();
      b.classList.add('show');
      const h = b.offsetHeight || 40, w = b.offsetWidth || 260;
      let top = s.rect.top - h - 12;
      if (top < 70) top = s.rect.bottom + 14;
      b.style.top = Math.min(innerHeight - h - 10, top) + 'px';
      b.style.left = Math.max(8, Math.min(innerWidth - w - 8, (s.rect.left + s.rect.right) / 2 - w / 2)) + 'px';
    }, 180);
  });
  async function addRemark(withNote) {
    const s = remarks.sel;
    hideSelBar();
    if (!s) return;
    if (edit.dirty) { toast('Save your edits first: highlights use file positions', true); return; }
    try {
      const r = await remarkOp({ op: 'add', beg: s.beg, end: s.end });
      const sel = window.getSelection(); if (sel) sel.removeAllRanges();
      if (withNote) openRemark(r.id); else toast('Highlighted');
    } catch (e) { toast('Highlight failed: ' + e.message, true); }
  }
  function openRemark(id) {
    const r = remarks.list.find(x => x.id === id);
    if (!r) return;
    remarks.cur = r;
    $('remark-quote').textContent = r.text;
    $('remark-note').value = r.note || '';
    openSheet('sheet-remark');
  }
  $('edit-host').addEventListener('acp-remark', e => openRemark(e.detail && e.detail.id));
  $('remark-save').addEventListener('click', async () => {
    const r = remarks.cur; if (!r) return;
    try { await remarkOp({ op: 'note', id: r.id, note: $('remark-note').value }); closeSheet(); toast('Note saved'); }
    catch (e) { toast('Save failed: ' + e.message, true); }
  });
  $('remark-delete').addEventListener('click', async () => {
    const r = remarks.cur; if (!r) return;
    try { await remarkOp({ op: 'delete', id: r.id }); closeSheet(); toast('Highlight removed'); }
    catch (e) { toast('Remove failed: ' + e.message, true); }
  });
  $('remark-ask').addEventListener('click', () => { const r = remarks.cur; closeSheet(); setTimeout(() => openAsk(r && r.text, r && r.note), 60); });

  // Ask-the-paper: a floating button on papers/cards opens a sheet; the
  // question goes to this paper's chat (reused while it lives) or a new
  // Hermes session started in the paper's folder.
  function askPaths() {
    const p = edit.pair && edit.pair.paper ? edit.pair : null;
    const path = remarks.path || edit.path || '';
    const dir = path.replace(/\/[^/]*$/, '');
    return { paper: p ? p.paper : path, card: p ? p.card : null, dir };
  }
  function syncAskFab() {
    let f = $('ask-fab');
    const show = state.view === 'edit' && edit.reading && /\.org$/i.test(edit.path || '');
    if (!f && !show) return;
    if (!f) {
      f = el('button', 'ask-fab'); f.id = 'ask-fab'; f.type = 'button';
      f.setAttribute('aria-label', 'Ask about this paper');
      f.textContent = 'Ask';
      f.addEventListener('click', () => openAsk());
      document.body.appendChild(f);
    }
    f.classList.toggle('show', !!show);
  }
  function askSessionFor(paper) {
    try { const m = JSON.parse(localStorage.getItem('acp-ask-sessions') || '{}'); const pid = m[paper]; return pid && sessions.find(s => s.pid === pid) ? pid : null; } catch (_) { return null; }
  }
  function rememberAsk(paper, pid) {
    let m = {}; try { m = JSON.parse(localStorage.getItem('acp-ask-sessions') || '{}'); } catch (_) { }
    m[paper] = pid; localStorage.setItem('acp-ask-sessions', JSON.stringify(m));
  }
  const ask = { quote: null, note: null, heading: null };
  function openAsk(quote, note) {
    const P = askPaths();
    const trail = edit.cm && edit.cm.crumbs ? edit.cm.crumbs(edit.cm.topPos()) : [];
    ask.quote = quote || null; ask.note = note || null; ask.heading = trail.map(t => t.title).join(' › ') || null;
    const ctx = $('ask-ctx'); ctx.textContent = '';
    ctx.appendChild(el('div', 'ask-line', shortPath(P.paper) + (ask.heading ? ' · ' + ask.heading : '')));
    if (ask.quote) ctx.appendChild(el('blockquote', 'remark-quote', ask.quote.length > 400 ? ask.quote.slice(0, 400) + '…' : ask.quote));
    const live = askSessionFor(P.paper);
    $('ask-new').hidden = !live;
    $('ask-send').textContent = live ? 'Ask in paper chat' : 'Ask';
    $('ask-q').value = '';
    openSheet('sheet-ask');
    setTimeout(() => $('ask-q').focus(), 120);
  }
  function askPrompt(q) {
    const P = askPaths();
    const lines = ['I am reading ' + P.paper + (P.card ? ' (summary card: ' + P.card + ')' : '') + '.'];
    if (ask.heading) lines.push('I am at: ' + ask.heading + '.');
    if (ask.quote) lines.push('', 'Passage:', '#+begin_quote', ask.quote, '#+end_quote');
    if (ask.note) lines.push('', 'My note on it: ' + ask.note);
    lines.push('', q || 'Explain this.', '', 'Read the paper file as needed; cite section names. Answer briefly unless I ask for depth.');
    return lines.join('\n');
  }
  async function sendAsk(forceNew) {
    const P = askPaths();
    const text = askPrompt($('ask-q').value.trim());
    closeSheet();
    const live = !forceNew && askSessionFor(P.paper);
    if (live) { navigate({ view: 'chat', pid: live }); chat.firstMessage = text; if (chat.sessionId && chat.pid === live) { const t = chat.firstMessage; chat.firstMessage = null; sendText(t); } return; }
    const before = new Set(sessions.map(s => s.pid));
    try {
      await api('api/spawn', { cwd: P.dir });
      toast('Starting a paper chat…');
      const t0 = Date.now();
      const poll = async () => {
        await refreshSessions();
        const fresh = sessions.find(s => !before.has(s.pid));
        if (fresh) { rememberAsk(P.paper, fresh.pid); navigate({ view: 'chat', pid: fresh.pid }); chat.firstMessage = text; return; }
        if (Date.now() - t0 < 40000) setTimeout(poll, 1500); else toast('Agent did not appear yet; check Emacs', true);
      };
      setTimeout(poll, 1500);
    } catch (e) { toast('Start failed: ' + e.message, true); }
  }
  $('ask-send').addEventListener('click', () => sendAsk(false));
  $('ask-new').addEventListener('click', () => sendAsk(true));

  // ----- citation card and full-screen figure (events from the org view)
  $('edit-host').addEventListener('acp-cite', e => {
    const items = (e.detail && e.detail.items) || [];
    const rows = items.map(it => {
      const doi = /\[\[(https?:\/\/[^\]]+)\]\[[^\]]*\]\]/.exec(it.text || '');
      const txt = (it.text || it.key).replace(/\[\[[^\]]+\]\[([^\]]*)\]\]/g, '').replace(/\/([^/]+)\//g, '$1').trim();
      return { html: '<div class="ref-card"><div class="ref-n">' + (it.n != null ? '[' + it.n + ']' : '') + '</div><div class="ref-t">' +
        (window.AcpMd && AcpMd.renderMathInText ? esc(txt) : esc(txt)) +
        (doi ? '<a class="ref-doi" href="' + esc(doi[1]) + '" target="_blank" rel="noopener">' + svgIcon('ext') + ' ' + esc(doi[1].replace(/^https?:\/\/(dx\.)?doi\.org\//, 'doi:')) + '</a>' : '') +
        '</div></div>' };
    });
    menuRows(items.length > 1 ? 'References' : 'Reference', rows.length ? rows : [{ html: '<div class="ref-card">No reference list in this file.</div>' }]);
  });
  $('edit-host').addEventListener('acp-figure', e => openFigure(e.detail || {}));
  function openFigure(d) {
    let v = $('fig-view');
    if (!v) {
      v = el('div', 'fig-view');
      v.id = 'fig-view';
      v.innerHTML = '<div class="fig-stage"><img alt=""></div><div class="fig-cap"></div><button type="button" class="fig-x" aria-label="Close">' + svgIcon('x') + '</button>';
      document.body.appendChild(v);
      const img = v.querySelector('img'), stage = v.querySelector('.fig-stage');
      const z = { s: 1, x: 0, y: 0, pts: new Map(), d0: 0, s0: 1, x0: 0, y0: 0, sy: 0 };
      const apply = () => { img.style.transform = 'translate(' + z.x + 'px,' + z.y + 'px) scale(' + z.s + ')'; };
      v._reset = () => { Object.assign(z, { s: 1, x: 0, y: 0 }); z.pts.clear(); apply(); };
      stage.addEventListener('pointerdown', e => { stage.setPointerCapture(e.pointerId); z.pts.set(e.pointerId, { x: e.clientX, y: e.clientY }); z.sy = e.clientY;
        if (z.pts.size === 2) { const [a, b] = [...z.pts.values()]; z.d0 = Math.hypot(a.x - b.x, a.y - b.y); z.s0 = z.s; }
        z.x0 = z.x; z.y0 = z.y; z.px = e.clientX; z.py = e.clientY; });
      stage.addEventListener('pointermove', e => {
        if (!z.pts.has(e.pointerId)) return;
        z.pts.set(e.pointerId, { x: e.clientX, y: e.clientY });
        if (z.pts.size === 2) { const [a, b] = [...z.pts.values()]; z.s = Math.max(1, Math.min(6, z.s0 * Math.hypot(a.x - b.x, a.y - b.y) / (z.d0 || 1))); }
        else if (z.s > 1) { z.x = z.x0 + e.clientX - z.px; z.y = z.y0 + e.clientY - z.py; }
        apply();
      });
      const up = e => {
        z.pts.delete(e.pointerId);
        if (z.s <= 1.02 && e.clientY - z.sy > 90) { closeFigure(); return; } // swipe down closes
        if (z.s <= 1.02) { z.x = z.y = 0; z.s = 1; apply(); }
        z.x0 = z.x; z.y0 = z.y;
      };
      stage.addEventListener('pointerup', up); stage.addEventListener('pointercancel', up);
      stage.addEventListener('dblclick', () => { z.s = z.s > 1 ? 1 : 2.5; z.x = z.y = 0; apply(); });
      v.querySelector('.fig-x').addEventListener('click', closeFigure);
    }
    v._reset();
    v.querySelector('img').src = d.src || '';
    v.querySelector('.fig-cap').innerHTML = d.captionHTML || '';
    v.classList.add('show');
    history.pushState(Object.assign({}, history.state, { figure: true }), '');
  }
  function closeFigure() {
    const v = $('fig-view');
    if (!v || !v.classList.contains('show')) return false;
    v.classList.remove('show');
    if (history.state && history.state.figure) history.back();
    return true;
  }
  window.addEventListener('popstate', () => { const v = $('fig-view'); if (v && v.classList.contains('show') && !(history.state && history.state.figure)) v.classList.remove('show'); });
  // Taps on links in the org view: web links open outside, .org/.md links
  // open here (with ::*Heading / #anchor), internal links jump.
  function onEditLink(target) {
    const t = (target || '').trim();
    if (/^(https?|mailto):/i.test(t)) { window.open(t, '_blank', 'noopener'); return; }
    if (/^id:/i.test(t)) { toast('org-roam id: links are not supported yet'); return; }
    if (/^(elisp|shell|help|info|cite|doi):/i.test(t)) { toast('Not opened on the phone: ' + t.split(':')[0] + ':'); return; }
    if (/^[*#]/.test(t) || (!/^file:/i.test(t) && !/[/.]/.test(t))) { jumpEdit(t); return; }
    let file = t.replace(/^file:/i, ''), anchor = null, m;
    if ((m = file.match(/^(.*?)::(.*)$/))) { file = m[1]; anchor = m[2]; }
    else if ((m = file.match(/^(.*?)#(.*)$/))) { file = m[1]; anchor = decodeURIComponent(m[2]); }
    if (!file) { if (anchor) jumpEdit(anchor); return; }
    const abs = resolveRel(file, edit.path);
    if (/\.(org|md|markdown)$/i.test(abs)) {
      if (abs === normPath(edit.path) || abs === edit.real) { if (anchor) jumpEdit(anchor); return; }
      // Keep reading mode (and the paper⇄card pair) across links.
      const pair = edit.pair && [edit.pair.paper, edit.pair.card].includes(abs) ? edit.pair : undefined;
      navigate({ view: 'doc', path: abs, anchor: anchor || undefined, read: edit.reading || undefined, pair });
      return;
    }
    if (IMG_RE.test(abs)) { window.open('api/file?path=' + encodeURIComponent(abs), '_blank', 'noopener'); return; }
    toast('Cannot open ' + abs.split('/').pop() + ' here');
  }
  // --- code point <-> UTF-16 offsets (Emacs positions are code points) ---
  // Fast path: no surrogate pairs, so the two indices coincide.
  const cpToU16 = (text, n) => {
    if (!/[\uD800-\uDBFF]/.test(text)) return Math.max(0, Math.min(n, text.length));
    let u16 = 0, cp = 0;
    while (cp < n && u16 < text.length) { u16 += text.charCodeAt(u16) >= 0xD800 && text.charCodeAt(u16) <= 0xDBFF ? 2 : 1; cp++; }
    return u16;
  };
  const u16ToCp = (text, n) => {
    if (!/[\uD800-\uDBFF]/.test(text)) return Math.max(0, Math.min(n, text.length));
    let cp = 0;
    for (let i = 0; i < n && i < text.length; ) { i += text.charCodeAt(i) >= 0xD800 && text.charCodeAt(i) <= 0xDBFF ? 2 : 1; cp++; }
    return cp;
  };
  // cpDiff returns the single [from, to, inserted] edit (code points) that
  // turns `base` into `other`, or null when they are equal. A common prefix
  // and suffix are trimmed so a keystroke is one tiny edit.
  function cpDiff(base, other) {
    if (base === other) return null;
    if (!/[\uD800-\uDBFF]/.test(base) && !/[\uD800-\uDBFF]/.test(other)) {
      let p = 0;
      const max = Math.min(base.length, other.length);
      while (p < max && base[p] === other[p]) p++;
      let s = 0;
      const smax = Math.min(base.length - p, other.length - p);
      while (s < smax && base[base.length - 1 - s] === other[other.length - 1 - s]) s++;
      return [p, base.length - s, other.slice(p, other.length - s)];
    }
    // Astral text: operate on code point arrays (rare).
    const b = [...base], o = [...other];
    let p = 0;
    while (p < b.length && p < o.length && b[p] === o[p]) p++;
    let sb = b.length, so = o.length;
    while (sb > p && so > p && b[sb - 1] === o[so - 1]) { sb--; so--; }
    return [p, sb, o.slice(p, so).join('')];
  }
  // 3-way merge of a single phone edit over Emacs's newer buffer text.
  // base → mine is the phone's edit; base → theirs is Emacs's change since
  // the tick. Returns {merged, clean}: clean=false means "keep Emacs text".
  function mergeEdits(base, mine, theirs) {
    const me = cpDiff(base, mine);
    if (!me) return { merged: theirs, clean: true };
    const te = cpDiff(base, theirs);
    if (!te) return { merged: mine, clean: true };
    const [mf, mt, mIns] = me;
    const [tf, tt] = te;
    if (tt <= mf || mt <= tf) {
      // Disjoint: both apply; shift the phone edit past Emacs's change.
      let mf2 = mf, mt2 = mt;
      if (tf <= mf) { const d = te[2].length - (tt - tf); mf2 += d; mt2 += d; }
      const theirsCp = [...theirs];
      const merged = [...theirsCp.slice(0, mf2), ...mIns, ...theirsCp.slice(mt2)].join('');
      return { merged, clean: true };
    }
    return { merged: null, clean: false };
  }

  function editMsg(text, isErr) {
    const host = $('edit-host');
    if (edit.cm) { edit.cm.destroy(); edit.cm = null; }
    host.textContent = '';
    const d = el('div', 'edit-msg' + (isErr ? ' err' : ''));
    d.textContent = text;
    host.appendChild(d);
  }

  // Header: back · title · ⋯; Save appears only while there are unsaved edits.
  function syncEditChrome() {
    const showSave = edit.dirty && !edit.readOnly && !edit.reading;
    $('edit-save').hidden = !showSave;
    $('edit-save').disabled = !edit.dirty || edit.saving;
    $('edit-title').classList.toggle('dirty', edit.dirty);
  }
  function setDirty(v) {
    edit.dirty = v;
    syncEditChrome();
  }

  // Visible notice when the live preview fails (orgLive throws or the
  // bundle cannot load): the text stays editable.
  function editNotice(msg) {
    const n = $('edit-notice');
    if (!n) return;
    if (!msg) { n.hidden = true; n.textContent = ''; return; }
    n.hidden = false;
    n.textContent = msg;
  }
  window.addEventListener('acp-editor-error', e => {
    const detail = (e && e.detail) || 'unknown error';
    if (state.view === 'edit') editNotice('Live preview error (' + detail + '). The text is still editable; reopen to retry.');
    try { console.error('orglive:', detail); } catch (_) { }
  });

  // Plain textarea fallback with the small slice of the editor handle the
  // app uses, so Save, dirty state and headings keep working without orgLive.
  function plainEditor(host, text, opts) {
    const ta = document.createElement('textarea');
    ta.className = 'edit-fallback';
    ta.value = text;
    ta.spellcheck = true;
    ta.setAttribute('autocapitalize', 'sentences');
    ta.addEventListener('input', () => { opts.onChange && opts.onChange(); });
    ta.addEventListener('keydown', e => {
      if (e.key === 's' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); opts.onSave && opts.onSave(); }
    });
    host.appendChild(ta);
    const scrollToLine = off => {
      const line = ta.value.slice(0, off).split('\n').length - 1;
      const lh = parseFloat(getComputedStyle(ta).lineHeight) || 22;
      ta.scrollTop = Math.max(0, line * lh - lh * 2);
    };
    return {
      getText: () => ta.value,
      setText: (t) => { ta.value = t; },
      setReadOnly: (r) => { ta.readOnly = !!r; },
      focus: () => ta.focus(),
      undo: () => { try { document.execCommand('undo'); } catch (_) { } },
      redo: () => { try { document.execCommand('redo'); } catch (_) { } },
      search: () => ta.focus(),
      foldAll: () => { }, unfoldAll: () => { },
      headings: () => {
        const out = [];
        const re = /^(\*+)[ \t]+(.*)$/gm;
        let m;
        while ((m = re.exec(ta.value))) out.push({ level: m[1].length, title: m[2].trim(), kw: '', pos: m.index, line: 0 });
        return out;
      },
      jump(anchor) {
        if (typeof anchor === 'number') { scrollToLine(Math.min(ta.value.length, Math.max(0, anchor))); return true; }
        const a = String(anchor).replace(/^[*#]\s*/, '').trim().toLowerCase();
        let pos = -1;
        for (const h of this.headings()) if ((h.title || '').toLowerCase().startsWith(a)) { pos = h.pos; break; }
        if (pos < 0) return false;
        scrollToLine(pos);
        return true;
      },
      rerender: () => { },
      destroy: () => { ta.remove(); },
    };
  }

  function onEditChange() {
    if (edit.suppress) return;
    if (!edit.dirty) setDirty(true);
    clearTimeout(saveTimer);
    saveTimer = setTimeout(() => flushEdits(), 600);
  }

  // Send the phone's caret (as code points) to Emacs, debounced. The point
  // goes through /api/read/position, which for papers is the phone point.
  function schedulePoint() {
    if (edit.readOnly || !edit.real || edit.fallback || !edit.cm || !edit.cm.view) return;
    clearTimeout(pointTimer);
    pointTimer = setTimeout(() => {
      const v = edit.cm.view, text = v.state.doc.toString();
      const p = u16ToCp(text, v.state.selection.main.head);
      const len = u16ToCp(text, text.length);
      api('api/read/position', { path: edit.real, point: p, fraction: len ? p / len : 0, at: Date.now() }).catch(() => { });
    }, 800);
  }

  async function loadEdit(path, anchor, st) {
    // Emacs-forward: pending phone edits go to the Emacs buffer before
    // switching files; nothing is discarded, so no confirm.
    if (edit.dirty && edit.path !== path) await flushEdits();
    edit.path = path; edit.real = null; edit.tick = 0; edit.point = 0; edit.savedText = '';
    edit.readOnly = false; edit.fallback = false; edit.reading = false; edit.pair = null; edit.dirty = false;
    clearTimeout(saveTimer); clearTimeout(pointTimer);
    editNotice('');
    $('edit').classList.remove('bar-hidden');
    edit.cm = null;
    rdSetMode({});
    const name = path.split('/').pop();
    edit.name = name;
    edit.title = name;
    $('edit-title').textContent = '';
    document.title = name;
    editMsg('Opening…');
    const t0 = performance.now();
    let r;
    try {
      [r] = await Promise.all([api('api/doc?path=' + encodeURIComponent(path), undefined, 'GET'), loadEditorLib()]);
    } catch (e) {
      if (edit.path === path) editMsg(e.message, true);
      return;
    }
    if (edit.path !== path) return;
    edit.real = r.path; edit.tick = r.tick || 0; edit.point = r.point || 0; edit.savedText = r.text;
    edit.readOnly = r.writable === false || !!r.readOnly || !!r.fallback;
    edit.fallback = !!r.fallback;
    if (edit.fallback) toast('Emacs not answering — opened read-only', true);
    const title = docTitle(r.text);
    if (title) { edit.title = title; document.title = title; }
    $('edit-host').textContent = '';
    rdHideResume();
    const cmOpts = {
      doc: r.text, path: r.path, readOnly: edit.readOnly,
      onChange: onEditChange, onSave: flushEdits, onLink: onEditLink, resolveImage: editImageUrl,
      onAbout: openAbout,
      paper: !!(st && st.read),
    };
    let cm;
    try {
      cm = AcpEditor.create($('edit-host'), cmOpts);
      if (!cm || !cm.view) throw new Error('no editor returned');
    } catch (e) {
      try { if (cm) cm.destroy(); } catch (_) { }
      $('edit-host').textContent = '';
      cm = plainEditor($('edit-host'), r.text, cmOpts);
      editNotice('Live preview failed (' + ((e && e.message) || e) + '). Showing plain text — edits and Save still work.');
    }
    edit.cm = cm;
    syncEditChrome();
    syncBarH('edit');
    bindEditTitle(cm);
    edit.openedMs = Math.round(performance.now() - t0);
    rdSetMode(st || { read: edit.reading, pair: edit.pair });
    rdOpened(r.path, anchor);
    attachEditAutoHide(cm);
    bindPointSync(cm);
    bindOrgActions(cm);
    loadRemarks(r.path);
    syncAskFab();
    if (anchor) requestAnimationFrame(() => jumpEdit(anchor));
    else if (edit.point > 0 && edit.cm && edit.cm.view) {
      // Caret and scroll come from Emacs: put the caret at the phone's point
      // and scroll that line near the top third.
      const pos = cpToU16(r.text, edit.point);
      requestAnimationFrame(() => { scrollToPoint(pos); });
    }
  }

  // Place the caret at a UTF-16 pos and scroll its line near the top third.
  function scrollToPoint(pos) {
    const cm = edit.cm;
    if (!cm || !cm.view) return;
    const v = cm.view;
    const clamped = Math.max(0, Math.min(pos, v.state.doc.length));
    v.dispatch({ selection: { anchor: clamped } });
    const line = v.state.doc.lineAt(clamped);
    const blk = v.lineBlockAt(line.from);
    if (blk) {
      const sc = v.scrollDOM;
      const top = blk.top - v.documentTop;
      sc.scrollTop = Math.max(0, top - sc.clientHeight / 3);
    }
  }

  // The phone point follows caret moves (debounced ~800 ms); scroll moves
  // send the point through the existing rdSave path (see rdMeasure/rdOpened).
  function bindPointSync(cm) {
    const v = cm.view;
    if (!v) return;
    v.dom.addEventListener('pointerup', schedulePoint, true);
    v.dom.addEventListener('keyup', schedulePoint, true);
  }

  // --- org structure editing (m1-emacs T46) ---
  // A long press on a heading or list-item line (in reading mode) opens a
  // compact Up · Down · Promote · Demote sheet. Each runs dl/phone-org and the
  // returned buffer state replaces the doc, keeping scroll and the caret on
  // the moved item. Built as a row list so more heading actions can be added.
  const orgAct = { pos: 0 };
  function isOrgStructLine(text) {
    if (/^\*+[ \t]/.test(text)) return true; // heading
    // plain-list item; "*" bullets need indentation (column 0 is a heading)
    return /^(?:[ \t]*(?:[-+]|\d+[.)]|[a-zA-Z][.)])|[ \t]+\*)[ \t]/.test(text);
  }
  function openOrgActions(lineFrom) {
    if (!edit.cm || !edit.real) return;
    orgAct.pos = u16ToCp(edit.cm.view.state.doc.toString(), lineFrom);
    menuRows((edit.title || edit.name || 'Document'), [
      { ico: 'up', label: 'Up', act: () => runOrgAction('up') },
      { ico: 'down', label: 'Down', act: () => runOrgAction('down') },
      { ico: 'left', label: 'Promote', act: () => runOrgAction('left') },
      { ico: 'right', label: 'Demote', act: () => runOrgAction('right') },
    ]);
  }
  async function runOrgAction(dir) {
    if (!edit.cm || !edit.real) return;
    const file = edit.real, pos = orgAct.pos;
    const t0 = performance.now();
    try {
      const j = await api('api/command', { name: 'dl/phone-org', args: [file, pos, dir] });
      if (!j || j.error) { toast((j && j.error) || 'Move failed', true); return; }
      if (j.text != null && edit.cm && edit.real === j.path) {
        const v = edit.cm.view;
        edit.suppress = true;
        try {
          if (v.state.doc.toString() !== j.text) {
            v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: j.text } });
          }
        } finally { edit.suppress = false; }
        edit.savedText = j.text; edit.tick = j.tick || edit.tick; edit.point = j.point || 0;
        setDirty(false);
        const ms = Math.round(performance.now() - t0);
        requestAnimationFrame(() => scrollToPoint(cpToU16(j.text, j.point || 0)));
        if (ms > 300) toast('Moved (' + ms + ' ms)');
      }
    } catch (e) { toast('Move failed: ' + e.message, true); }
  }
  function bindOrgActions(cm) {
    const v = cm.view;
    if (!v) return;
    const dom = v.dom;
    let lp = null, x0 = 0, y0 = 0;
    dom.addEventListener('pointerdown', e => {
      if (e.button != null && e.button !== 0) return;
      x0 = e.clientX; y0 = e.clientY;
      clearTimeout(lp);
      lp = setTimeout(() => {
        const pos = v.posAtCoords({ x: x0, y: y0 });
        if (pos == null) return;
        const line = v.state.doc.lineAt(pos);
        // In edit mode only while nothing is selected, so a press that
        // selects text keeps doing that.
        if (!(edit.reading || edit.readOnly) && !v.state.selection.main.empty) return;
        if (isOrgStructLine(line.text)) { if (navigator.vibrate) navigator.vibrate(10); lpSwallowUntil = Date.now() + 800; openOrgActions(line.from); }
      }, 480);
    });
    dom.addEventListener('pointermove', e => { if (Math.abs(e.clientX - x0) + Math.abs(e.clientY - y0) > 12) clearTimeout(lp); });
    for (const ev of ['pointerup', 'pointercancel', 'pointerleave']) dom.addEventListener(ev, () => clearTimeout(lp));
    dom.addEventListener('contextmenu', e => { if (edit.reading || edit.readOnly) e.preventDefault(); });
  }

  // Re-entering a clean editor: reload only if the buffer changed meanwhile
  // (its tick moved), so scroll and undo history survive a trip to the viewer.
  async function refreshEditIfChanged() {
    if (!edit.cm || !edit.real || edit.dirty || edit.saving) return;
    try {
      const r = await api('api/doc?path=' + encodeURIComponent(edit.real), undefined, 'GET');
      if (r.tick !== edit.tick && !edit.dirty && edit.real === r.path && !r.fallback) {
        edit.tick = r.tick; edit.point = r.point; edit.savedText = r.text;
        edit.cm.setText(r.text, r.path);
        setDirty(false);
        toast('Reloaded: changed in Emacs');
      }
    } catch (_) { }
  }

  // Apply the phone's pending edit (a diff from the last server text) to the
  // buffer, sending it as code-point change ranges against the current tick.
  async function flushEdits() {
    if (!edit.cm || !edit.real || edit.saving || edit.readOnly || edit.fallback) return;
    clearTimeout(saveTimer);
    const text = edit.cm.getText();
    if (text === edit.savedText) { setDirty(false); return; }
    const diff = cpDiff(edit.savedText, text);
    if (!diff) { setDirty(false); return; }
    edit.saving = true;
    $('edit-save').disabled = true;
    $('edit-save').classList.add('busy');
    try {
      const v = edit.cm.view;
      const pos = u16ToCp(v.state.doc.toString(), v.state.selection.main.head);
      const res = await fetch('api/doc', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: edit.real, tick: edit.tick, edits: [diff], pos }),
        keepalive: true,
      });
      let j = {};
      try { j = await res.json(); } catch (_) { j = { error: res.statusText }; }
      if (res.status === 409) { handleConflict(j, text); return; }
      if (!res.ok) throw new Error(j.error || ('HTTP ' + res.status));
      edit.tick = j.tick; edit.point = j.point; edit.savedText = j.text !== undefined ? j.text : text;
      if (j.text !== undefined && edit.cm.getText() === text) {
        // Emacs' save hooks changed the text: show what is in the buffer.
        const v = edit.cm.view;
        v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: j.text } });
      }
      const now = edit.cm.getText();
      setDirty(now !== edit.savedText);
    } catch (e) {
      toast('Save failed: ' + e.message, true);
    } finally {
      edit.saving = false;
      $('edit-save').classList.remove('busy');
      $('edit-save').textContent = 'Save';
      syncEditChrome();
    }
  }

  // A stale tick: reload the buffer state and re-apply the phone's edit on
  // top. When the ranges no longer apply cleanly, keep Emacs' text and offer
  // the phone's text as a one-tap draft.
  function handleConflict(j, mine) {
    const merged = mergeEdits(edit.savedText, mine, j.text || '');
    if (merged.clean) {
      edit.tick = j.tick; edit.point = j.point; edit.savedText = merged.merged;
      const v = edit.cm.view;
      v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: merged.merged } });
      setDirty(false);
      toast('Merged: changed in Emacs');
      return;
    }
    edit.conflict = { text: j.text, mine };
    $('conflict-title').textContent = 'Changed in Emacs';
    $('conflict-msg').textContent = 'Your last edit was kept as a draft — one tap restores it.';
    openSheet('sheet-conflict');
  }

  function showConflict(j, mine) {
    edit.conflict = { text: j.text, mine };
    // Keep Emacs' text; the phone's text is one tap away as a draft.
    if (edit.cm && edit.cm.view) {
      const v = edit.cm.view;
      v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: j.text || '' } });
    }
    edit.savedText = j.text || '';
    edit.tick = j.tick || edit.tick;
    edit.point = j.point || edit.point;
    setDirty(false);
    $('conflict-title').textContent = 'Changed in Emacs';
    $('conflict-msg').textContent = 'Your last edit was kept as a draft — one tap restores it.';
    openSheet('sheet-conflict');
  }

  $('conflict-reload').addEventListener('click', () => {
    // Keep Emacs' text (already shown); just dismiss.
    edit.conflict = null;
    closeSheet();
  });
  $('conflict-overwrite').addEventListener('click', () => {
    const c = edit.conflict;
    if (!c || !edit.cm) return closeSheet();
    edit.conflict = null;
    edit.cm.setText(c.mine, edit.real);
    setDirty(true);
    closeSheet();
    flushEdits();
  });
  $('conflict-copy').addEventListener('click', () => {
    const c = edit.conflict;
    if (!c) return;
    navigator.clipboard.writeText(c.mine).then(() => toast('Copied my text'), () => toast('Copy failed', true));
  });

  $('edit-save').addEventListener('click', flushEdits);
  $('edit-back').addEventListener('click', () => {
    if (edit.dirty) flushEdits();
    history.back();
  });
  $('edit-more').addEventListener('click', () => {
    if (lpConsumed($('edit-more'))) return;
    if (!edit.path) return;
    const allFolded = edit.cm && edit.cm.view && !!edit.cm.view.dom.querySelector('.cm-foldPlaceholder');
    menuRows((edit.title || edit.name || 'Document'), [
      { ico: 'ⓘ', label: 'About this file', sub: shortPath(edit.path || edit.real).split('/').slice(-2).join('/'), act: openAbout },
      edit.cm && { ico: '☰', label: 'Outline', act: openEditToc },
      edit.reading && !edit.readOnly && { ico: '✎', label: 'Edit', sub: 'leave reading mode', act: editFromReading },
      edit.cm && { ico: '⌕', label: 'Search', act: () => edit.cm.search() },
      edit.cm && { ico: 'fold', label: allFolded ? 'Unfold all headings' : 'Fold all headings', act: () => (allFolded ? edit.cm.unfoldAll() : edit.cm.foldAll()) },
      { ico: 'inbox', label: 'Quick capture', act: () => openCapture() },
      { ico: 'markup', label: 'Mark up', sub: 'pin and draw on this screen, send it to an agent', act: startMarkup },
      { ico: '⧉', label: 'Copy path', sub: shortPath(edit.path || edit.real), act: () => navigator.clipboard.writeText(shortPath(edit.path || edit.real)).then(() => toast('Copied'), () => toast('Copy failed', true)) },
      { more: [
        { ico: 'export', label: 'Rendered export', sub: 'Emacs HTML export (slow, read-only)', act: () => navigate({ view: 'doc', path: edit.real || edit.path, export: true }) },
        { ico: 'refresh', label: 'Reload from disk', act: async () => { if (edit.dirty && !(await confirmSheet({ title: 'Drop unsaved edits?', body: 'The file is reloaded from disk.', action: 'Reload', danger: true }))) return; const p = edit.path; edit.dirty = false; edit.path = null; loadEdit(p); } },
      ] },
    ]);
  });
  function openEditToc() {
    if (!edit.cm) return;
    const list = $('toc-list');
    list.textContent = '';
    for (const h of edit.cm.headings()) {
      const b = el('button', 'row toc-row');
      b.style.setProperty('--lvl', Math.max(0, h.level - 1));
      b.innerHTML = (h.kw ? '<span class="toc-kw ' + esc(h.kw) + '">' + esc(h.kw) + '</span>' : '') + '<span class="lbl">' + esc(h.title.trim()) + '</span>';
      b.addEventListener('click', () => { closeSheet(); rp.armed = true; rp.userMoved = true; setTimeout(() => { if (!edit.cm) return; const from = editScrollTop(); edit.cm.jump(h.pos); pushJump(from); }, 60); });
      list.appendChild(b);
    }
    if (!list.childNodes.length) list.appendChild(el('div', 'empty', 'No headings'));
    openSheet('sheet-toc');
  }
  window.addEventListener('beforeunload', e => { if (edit.dirty) { e.preventDefault(); e.returnValue = ''; } });

  // ----- About this file: #+ keywords, provenance, source link, path
  function orgMeta(text) {
    const kws = [];
    const lines = (text || '').split('\n');
    if (lines.length > 1 && /^---\s*$/.test(lines[0])) {
      for (let i = 1; i < lines.length && i < 80; i++) {
        if (/^(---|\.\.\.)\s*$/.test(lines[i])) break;
        const m = /^([\w-]+):\s*(.*)$/.exec(lines[i]);
        if (m) kws.push({ k: m[1].toLowerCase(), v: m[2].trim() });
      }
      return kws;
    }
    for (let i = 0; i < lines.length && i < 80; i++) {
      const t = lines[i];
      if (/^\*+\s/.test(t)) break;
      const m = /^\s*#\+([\w-]+):\s*(.*)$/.exec(t);
      if (m) kws.push({ k: m[1].toLowerCase(), v: m[2].trim() });
    }
    return kws;
  }
  function openAbout(path) {
    const p = (typeof path === 'string' && path) || edit.real || edit.path || '';
    const current = edit.cm && (!p || p === edit.real || p === edit.path);
    const kws = orgMeta(current ? edit.cm.getText() : '');
    const vals = key => kws.filter(x => x.k === key).map(x => x.v).filter(Boolean);
    const first = key => (vals(key)[0] || '');
    const base = p.split('/').pop() || 'File';
    const title = first('title') || (current ? (edit.title || edit.name) : '') || base;
    const isMd = /\.(md|markdown)$/i.test(p);
    $('about-title').textContent = title;
    $('about-kind').textContent = isMd ? 'markdown' : 'org';
    const tags = (first('filetags') || '').split(/[:\s]+/).filter(Boolean);
    const authors = vals('author').join(', ');
    const dateRaw = first('date').replace(/^[<\[]|[>\]]$/g, '').replace(/\s+[A-Z][a-z]{2}\b.*$/, '');
    let src = first('source') || first('url');
    const lm = /^\[\[([^\]\s][^\]]*?)(?:\]\[[^\]]*\])?\]\]$/.exec(src);
    if (lm) src = lm[1];
    const prov = first('provenance');
    const body = $('about-body');
    body.textContent = '';
    const add = (cls, html) => { const d = el('div', cls); d.innerHTML = html; body.appendChild(d); return d; };
    const row = (label, html) => add('about-row', '<span class="about-l">' + esc(label) + '</span><span class="about-v">' + html + '</span>');
    if (authors) row('Authors', esc(authors));
    if (dateRaw) row('Date', esc(dateRaw));
    if (tags.length) row('Tags', '<span class="about-tags">' + tags.map(t => '<span>' + esc(t) + '</span>').join('') + '</span>');
    if (src) {
      const d = row('Source', /^https?:\/\//i.test(src) ? '<button type="button" class="about-link">' + esc(src.replace(/^https?:\/\//, '')) + '</button>' : esc(src));
      const b = d.querySelector('.about-link');
      if (b) b.addEventListener('click', () => window.open(src, '_blank', 'noopener'));
    }
    if (prov) add('about-prov', '<div class="us-sh">Provenance</div><p>' + esc(prov) + '</p>');
    // Full path: one tap copies it (never shown in the header).
    const pr = row('Path', '<button type="button" class="about-path">' + esc(shortPath(p)) + '</button>');
    pr.querySelector('.about-path').addEventListener('click', () => {
      navigator.clipboard.writeText(p).then(() => toast('Copied path'), () => toast('Copy failed', true));
    });
    if (kws.length) {
      add('about-kws', '<div class="us-sh">Keywords</div>' + kws.map(x =>
        '<div class="about-kv"><span class="about-k">' + esc(x.k) + '</span><span class="about-v">' + esc(x.v) + '</span></div>').join(''));
    }
    add('about-foot', 'Live preview · editor ' + esc(window.ACP_EDITOR_V || 'unknown'));
    openSheet('sheet-about');
  }

  // ----- header auto-hide (browser style) and its height for content inset
  function syncBarH(viewId) {
    const v = $(viewId);
    if (!v) return;
    const bar = v.querySelector(':scope > .bar');
    if (bar) v.style.setProperty('--bar-h', Math.round(bar.getBoundingClientRect().height) + 'px');
  }
  window.addEventListener('resize', () => { syncBarH('edit'); syncBarH('doc'); });
  function bindAutoHide(viewId, scroller) {
    if (!scroller || scroller._acpAutoHide) return;
    scroller._acpAutoHide = true;
    let last = scroller.scrollTop;
    scroller.addEventListener('scroll', () => {
      if (state.view !== viewId) return;
      const v = $(viewId);
      const y = scroller.scrollTop, dy = y - last;
      if (y <= 10) v.classList.remove('bar-hidden');
      else if (dy > 8) v.classList.add('bar-hidden');
      else if (dy < -8) v.classList.remove('bar-hidden');
      if (Math.abs(dy) > 2 || y <= 10) last = y;
    }, { passive: true });
  }
  function attachEditAutoHide(cm) {
    if (!cm) return;
    if (cm.view && cm.view.scrollDOM) bindAutoHide('edit', cm.view.scrollDOM);
    if (cm.view && cm.view.scrollDOM) { cm.view.scrollDOM.addEventListener("scroll", crumbsOnScroll, { passive: true }); setTimeout(updateCrumbs, 300); }
    else { const ta = $('edit-host').querySelector('.edit-fallback'); if (ta) bindAutoHide('edit', ta); }
  }

  // Header title stays empty until the big #+title (org) or first # heading
  // (markdown) scrolls up under the overlaid header; then the header shows it.
  function bindEditTitle(cm) {
    const sc = cm.view.scrollDOM;
    if (!sc) return;
    const md = /\.(md|markdown)$/i.test(edit.path || '');
    const tl = $('edit-host').querySelector(md ? '.cm-line.cm-o-h' : '.cm-line.cm-o-title');
    let bottom = null;
    if (tl) {
      const scRect = sc.getBoundingClientRect();
      bottom = tl.getBoundingClientRect().bottom - scRect.top + sc.scrollTop;
    }
    const bar = $('edit').querySelector(':scope > .bar');
    const t = $('edit-title');
    const sync = () => {
      if (bottom == null) { const want = edit.title || ''; if (t.textContent !== want) t.textContent = want; return; }
      const h = (bar && bar.offsetHeight) || 56;
      const want = sc.scrollTop > bottom - h ? (edit.title || edit.name) : '';
      if (t.textContent !== want) t.textContent = want;
    };
    sc.addEventListener('scroll', sync, { passive: true });
    sync();
  }
  bindAutoHide('doc', $('doc-scroll'));
  $('toc-fold').addEventListener('click', () => { if (state.view === 'edit' && edit.cm) { edit.cm.foldAll(); closeSheet(); return; } $('doc-body').querySelectorAll('[class*="outline-"]').forEach(d => { if (/\boutline-[2-5]\b/.test(d.className)) d.classList.add('collapsed'); }); closeSheet(); });
  $('toc-unfold').addEventListener('click', () => { if (state.view === 'edit' && edit.cm) { edit.cm.unfoldAll(); closeSheet(); return; } $('doc-body').querySelectorAll('.collapsed').forEach(d => d.classList.remove('collapsed')); closeSheet(); });
  $('doc-more').addEventListener('click', () => {
    menuRows(($('doc-title').textContent || 'Document'), [
      { ico: '☰', label: 'Outline', act: openToc },
      docState.path && { ico: '✎', label: 'Edit', act: () => openDoc(docState.path) },
      { ico: 'inbox', label: 'Quick capture', act: () => openCapture() },
      { ico: '⧉', label: 'Copy path', sub: shortPath(docState.path || ''), act: () => navigator.clipboard.writeText(docState.path || '').then(() => toast('Copied'), () => toast('Copy failed', true)) },
    ]);
  });

  function openToc() {
    const list = $('toc-list');
    list.textContent = '';
    const hs = $('doc-body').querySelectorAll('h1, h2, h3, h4, h5');
    for (const h of hs) {
      if (h.classList.contains('title')) continue;
      const lvl = +h.tagName[1] - 2;
      const b = el('button', 'row toc-row');
      b.style.setProperty('--lvl', Math.max(0, lvl));
      b.innerHTML = '<span class="lbl">' + esc(h.textContent.trim()) + '</span>';
      b.addEventListener('click', () => { closeSheet(); setTimeout(() => revealAndScroll(h), 60); });
      list.appendChild(b);
    }
    if (!list.childNodes.length) list.appendChild(el('div', 'empty', 'No headings'));
    openSheet('sheet-toc');
  }
  $('doc-back').addEventListener('click', () => history.back());

  // ================================================================ read
  // The Read tab (papers under readRoots, :article: notes) and the reading
  // position every org-view doc keeps: saved to the server (shared by phone
  // and tablet) ~2 s after scrolling stops and on pagehide, mirrored in
  // localStorage for an instant restore. Docs opened from Read open in
  // reading mode: read-only (no keyboard on tap) until the Edit pen.

  const RP_LS = 'acp-readpos:';
  const rp = { path: null, armed: false, userMoved: false, timer: null, lastSent: '', tok: 0, pending: null, imgT: null };

  function rdMeasure() {
    const cm = edit.cm;
    if (!cm || !cm.view || !edit.real) return null;
    const v = cm.view, sc = v.scrollDOM, rect = sc.getBoundingClientRect();
    if (!rect.height) return null;
    const h = Math.max(0, rect.top - v.documentTop);
    const blk = v.lineBlockAtHeight(h);
    const doc = v.state.doc, line = doc.lineAt(blk.from).number;
    const bot = v.lineBlockAtHeight(h + rect.height - 1);
    let fraction = blk.from / Math.max(1, doc.length);
    if (bot.to >= doc.length - 1) fraction = 1;
    let heading = '';
    for (const hd of cm.headings()) { if (hd.line <= line) heading = hd.title.trim(); else break; }
    return { path: edit.real, heading, line, fraction, point: u16ToCp(doc.toString(), blk.from), scroll: sc.scrollTop / Math.max(1, sc.scrollHeight), offset: Math.round(h - blk.top), at: Date.now() };
  }

  function rdSave(beacon) {
    clearTimeout(rp.timer); rp.timer = null;
    if (!rp.armed || rp.path !== edit.real) return;
    const p = rdMeasure();
    if (!p) return;
    const key = p.path + ':' + p.line + ':' + p.offset;
    if (key === rp.lastSent) return;
    rp.lastSent = key;
    try { localStorage.setItem(RP_LS + p.path, JSON.stringify(p)); } catch (_) { }
    const body = JSON.stringify(p);
    if (beacon && navigator.sendBeacon && navigator.sendBeacon('api/read/position', new Blob([body], { type: 'application/json' }))) return;
    rp.pending = fetch('api/read/position', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body, keepalive: true }).catch(() => { });
  }
  function rdFlush(beacon) { if (rp.timer || beacon) rdSave(beacon); }
  window.addEventListener('pagehide', () => { rdFlush(true); if (edit.dirty) flushEdits(); });
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden' && state.view === 'edit') { rdFlush(true); flushEdits(); } });

  // Scroll so `line` sits `offset` px above the viewport top. CodeMirror
  // estimates the height of unmeasured lines, so re-correct a few frames
  // until it settles (stops as soon as the reader touches the page).
  function rdScrollTo(line, offset) {
    const cm = edit.cm;
    if (!cm || !cm.view) return;
    const v = cm.view, sc = v.scrollDOM, doc = v.state.doc;
    const from = doc.line(Math.min(Math.max(1, line | 0), doc.lines)).from;
    cm.jump(from); // unfolds and brings the line near the top
    let i = 0, calm = 0;
    const step = () => {
      if (edit.cm !== cm || rp.userMoved) return;
      const want = v.lineBlockAt(from).top + (offset || 0);
      const d = want - (sc.getBoundingClientRect().top - v.documentTop);
      if (Math.abs(d) > 1) { sc.scrollTop += d; calm = 0; } else calm++;
      if (++i < 20 && calm < 3) setTimeout(step, 35);
    };
    setTimeout(step, 0);
  }

  function rdOpened(real, anchor) {
    clearTimeout(rp.timer);
    rp.path = real; rp.armed = false; rp.userMoved = false; rp.lastSent = ''; rp.timer = null;
    const cm = edit.cm;
    if (!cm || !cm.view) return;
    const sc = cm.view.scrollDOM;
    const arm = () => { rp.armed = true; rp.userMoved = true; };
    for (const ev of ['touchstart', 'wheel', 'pointerdown', 'keydown']) sc.addEventListener(ev, arm, { passive: true });
    sc.addEventListener('scroll', () => {
      if (!rp.armed || edit.cm !== cm) return;
      clearTimeout(rp.timer);
      rp.timer = setTimeout(() => rdSave(), 2000);
    }, { passive: true });
    // The phone point (from GET /api/doc) already scrolled the view in
    // loadEdit; there is no separate position store to restore from.
  }

  let resumeT;
  function rdShowResume(p) {
    const pct = Math.round((p.fraction || 0) * 100);
    $('rd-resume-t').textContent = 'Resume ' + pct + '%' + (p.heading ? ' · §' + p.heading : '');
    $('rd-resume').hidden = false;
    clearTimeout(resumeT);
    resumeT = setTimeout(rdHideResume, 6000);
  }
  function rdHideResume() { $('rd-resume').hidden = true; }
  $('rd-resume-over').addEventListener('click', () => {
    rdHideResume();
    if (!edit.cm) return;
    rp.userMoved = true; rp.armed = true;
    edit.cm.jump(0);
    setTimeout(() => rdSave(), 150);
  });

  // Reading mode: read-only until Edit in ⋯; the paper⇄card flip.
  function rdSetMode(st) {
    st = st || {};
    edit.reading = !!st.read;
    edit.pair = st.pair || null;
    try { syncAskFab(); } catch (_) { }
    if (edit.cm) edit.cm.setReadOnly(edit.readOnly || edit.reading);
    syncEditChrome();
    const flip = $('edit-flip');
    flip.hidden = !(edit.pair && edit.pair.card && edit.pair.paper);
    if (!flip.hidden) flip.textContent = edit.path === edit.pair.card ? 'Paper' : 'Card';
    $('edit').classList.toggle('reading', edit.reading);
  }
  function editFromReading() {
    edit.reading = false;
    if (edit.cm) edit.cm.setReadOnly(edit.readOnly);
    syncEditChrome();
    $('edit').classList.remove('reading');
    if (history.state && history.state.read) history.replaceState(Object.assign({}, history.state, { read: undefined }), '');
    toast('Editing: tap where you want the cursor');
  }
  $('edit-flip').addEventListener('click', () => {
    const pr = edit.pair;
    if (!pr) return;
    rdSave();
    const path = edit.path === pr.card ? pr.paper : pr.card;
    navigate({ view: 'doc', path, read: edit.reading || undefined, pair: pr }, true);
  });

  // ------------------------------------------------------------ Read list
  // Cards: year tag + title, shortened authors (First … Last), "N min left"
  // only once started, symbol-labelled gist with KaTeX, thumbnail of the
  // paper's main figure. Tap the gist (or More ▾) to expand in place; tap a
  // card to read; long-press for the peek sheet; ⋯ for the menu. The
  // list/grid toggle persists.
  const rd = { items: [], expanded: new Set(), view: 'list' };
  try { if (localStorage.getItem('acp-read-view') === 'grid') rd.view = 'grid'; } catch (_) {}
  async function loadRead() {
    document.title = 'Read';
    if (!rd.items.length) $('read-list').innerHTML = '<div class="empty">Loading…</div>';
    try { if (rp.pending) await Promise.race([rp.pending, new Promise(r => setTimeout(r, 800))]); } catch (_) { }
    try {
      const j = await api('api/read', undefined, 'GET');
      rd.items = j.items || [];
      renderRead();
    } catch (e) {
      const list = $('read-list');
      list.textContent = '';
      list.appendChild(el('div', 'empty', '<b>Could not load</b>' + esc(e.message)));
    }
  }

  function openRead(it, which) {
    const pair = it.cardPath ? { paper: it.paperPath, card: it.cardPath } : undefined;
    navigate({ view: 'doc', path: which === 'card' ? it.cardPath : it.paperPath, read: true, pair });
  }

  async function markRead(it, status) {
    try {
      await api('api/read/mark', { path: it.paperPath, status });
      if (status === 'unread') try { for (const k of Object.keys(localStorage)) if (k.startsWith(RP_LS) && k.endsWith('/' + it.paperPath.split('/').slice(-2).join('/'))) localStorage.removeItem(k); } catch (_) { }
      toast(status === 'done' ? 'Marked done' : status === 'unread' ? 'Marked unread' : 'Status from progress');
      loadRead();
    } catch (e) { toast(e.message, true); }
  }

  function readMenu(it) {
    menuRows(it.title, [
      { ico: '›', label: 'Open paper', sub: it.progress ? 'at ' + Math.round(it.progress.fraction * 100) + '%' : '', act: () => openRead(it, 'paper') },
      it.cardPath && { ico: '❏', label: 'Open card', sub: 'LLM reading card', act: () => openRead(it, 'card') },
      it.status !== 'done' && { ico: '✓', label: 'Mark done', act: () => markRead(it, 'done') },
      it.status !== 'unread' && { ico: '↺', label: 'Mark unread', sub: 'forgets the position', act: () => markRead(it, 'unread') },
      it.source && /^https?:/i.test(it.source) && { ico: '↗', label: 'Source', sub: it.source, act: () => window.open(it.source, '_blank', 'noopener') },
      { ico: '⧉', label: 'Copy path', sub: shortPath(it.paperPath), act: () => navigator.clipboard.writeText(it.paperPath).then(() => toast('Copied'), () => toast('Copy failed', true)) },
    ]);
  }

  function rdMath(root) {
    if (!root || !window.AcpMd || !AcpMd.renderMathInText) return;
    try { AcpMd.renderMathInText(root); } catch (_) { }
  }

  // Org inline markup in a Read-card gist: =verb= and ~code~ become code,
  // *bold* /italic/ _underline_ +strike+ become emphasis. Math delimiters
  // stay as text for rdMath (KaTeX) to typeset afterwards. Content is
  // HTML-escaped first, so nothing from the card can inject markup.
  function rdOrgInline(s) {
    s = esc(String(s == null ? '' : s));
    const keep = [];
    const hold = html => { keep.push(html); return '\u0000' + (keep.length - 1) + '\u0000'; };
    // Math first (its contents are literal), then verbatim/code.
    s = s.replace(/(\\\[[\s\S]+?\\\]|\\\([\s\S]+?\\\)|\$\$[\s\S]+?\$\$|\$[^$\n]+?\$)/g, m => hold(m));
    s = s.replace(/(^|[\s\-({'"])=([^\s=](?:[^=]*?[^\s=])?)=(?=[\s\-.,;:!?'")}\]]|$)/g, (m, pre, body) => pre + hold('<code>' + body + '</code>'));
    s = s.replace(/(^|[\s\-({'"])~([^\s~](?:[^~]*?[^\s~])?)~(?=[\s\-.,;:!?'")}\]]|$)/g, (m, pre, body) => pre + hold('<code>' + body + '</code>'));
    // Emphasis runs last, over the placeholder-masked text.
    s = s.replace(/(^|[\s\-({'"\u2018\u201c])\*([^\s*](?:[^*]*?[^\s*])?)\*(?=[\s\-.,;:!?'")}\]\u2019\u201d]|$)/g, '$1<strong>$2</strong>');
    s = s.replace(/(^|[\s\-({'"\u2018\u201c])\/([^\s/](?:[^/]*?[^\s/])?)\/(?=[\s\-.,;:!?'")}\]\u2019\u201d]|$)/g, '$1<em>$2</em>');
    s = s.replace(/(^|[\s\-({'"\u2018\u201c])_([^\s_](?:[^_]*?[^\s_])?)_(?=[\s\-.,;:!?'")}\]\u2019\u201d]|$)/g, '$1<u>$2</u>');
    s = s.replace(/(^|[\s\-({'"\u2018\u201c])\+([^\s+](?:[^+]*?[^\s+])?)\+(?=[\s\-.,;:!?'")}\]\u2019\u201d]|$)/g, '$1<s>$2</s>');
    return s.replace(/\u0000(\d+)\u0000/g, (m, i) => keep[+i]);
  }

  function rdLeft(it) {
    if (it.status !== 'reading' || !it.minutes) return '';
    const f = (it.progress && it.progress.fraction) || 0;
    return Math.max(1, Math.round(it.minutes * (1 - f)));
  }

  function rdSections(it) {
    const wrap = el('div', 'rd-secs');
    for (const s of it.sections || []) {
      const sec = el('div', 'rd-sec');
      const h = el('div', 'rd-sec-h', esc(s.title));
      const ul = el('ul');
      for (const item of s.items || []) {
        const li = el('li');
        const sp = el('span', '', esc(item));
        rdMath(sp);
        li.appendChild(sp);
        ul.appendChild(li);
      }
      sec.appendChild(h);
      sec.appendChild(ul);
      wrap.appendChild(sec);
    }
    return wrap;
  }

  function readCard(it) {
    const open = rd.expanded.has(it.key);
    const grid = rd.view === 'grid';
    const c = el('div', 'rd-card st-' + it.status + (open ? ' open' : '') + (it.thumb ? ' has-thumb' : ''));
    c.dataset.key = it.key;
    c.setAttribute('role', 'button');
    c.tabIndex = 0;
    const pct = it.progress ? Math.round(it.progress.fraction * 100) : 0;
    const left = rdLeft(it);
    const meta = [];
    if (it.year) meta.push('<span class="rd-year">' + esc(it.year) + '</span>');
    if (!grid && it.authors) meta.push('<span class="rd-authors">' + esc(it.authors) + '</span>');
    if (!grid && left) meta.push('<span class="rd-left">' + left + ' min left</span>');
    // Gist: grid tiles drop it (the long-press peek has it); a collapsed list
    // card shows only the ★ headline; an expanded card shows every point.
    const gist = it.gist || [];
    const gistPts = grid ? [] : (open ? gist : gist.filter(g => g.label === '★'));
    c.innerHTML =
      '<div class="rd-main">' +
      (it.thumb ? '<div class="rd-thumb"><img src="' + esc(it.thumb) + '" alt="" loading="lazy" decoding="async"></div>' : '') +
      '<div class="rd-body">' +
        '<div class="rd-top">' +
          '<div class="rd-t">' + esc(it.title) + '</div>' +
          (it.cardPath ? '<button type="button" class="rd-icon rd-card-ico" aria-label="Card" title="Card"><svg><use href="#i-card"/></svg></button>' : '') +
          '<button type="button" class="rd-icon rd-more" aria-label="More"><svg><use href="#i-more"/></svg></button>' +
        '</div>' +
        (meta.length ? '<div class="rd-m">' + meta.join('<span class="rd-dot"> · </span>') + '</div>' : '') +
        (gistPts.length ? '<ul class="rd-gist">' + gistPts.map(g => {
          const tx = '<span class="rd-gtx"><span class="rd-gin">' + rdOrgInline(g.text) + '</span></span>';
          return '<li><span class="rd-sym">' + esc(g.label || '•') + '</span>' + tx + '</li>';
        }).join('') + '</ul>' : '') +
        (!grid && gist.length ? '<button type="button" class="rd-more-btn" aria-label="' + (open ? 'Fold card' : 'Expand card') + '">' + (open ? 'Less ▴' : 'More ▾') + '</button>' : '') +
        (open && !grid && it.sections && it.sections.length ? '<div class="rd-secs-slot"></div>' : '') +
        (it.progress && it.status !== 'unread' ? '<div class="rd-prog"><i style="width:' + pct + '%"></i></div>' : '') +
      '</div></div>';
    for (const sp of c.querySelectorAll('.rd-gtx')) rdMath(sp);
    const slot = c.querySelector('.rd-secs-slot');
    if (slot) { slot.replaceWith(rdSections(it)); } // math applied inside rdSections
    let lp = null, fired = false, x0 = 0, y0 = 0;
    c.addEventListener('pointerdown', e => {
      fired = false; x0 = e.clientX; y0 = e.clientY;
      clearTimeout(lp);
      lp = setTimeout(() => { fired = true; if (navigator.vibrate) navigator.vibrate(10); rdPeek(it); }, 480);
    });
    c.addEventListener('pointermove', e => { if (Math.abs(e.clientX - x0) + Math.abs(e.clientY - y0) > 10) clearTimeout(lp); });
    for (const ev of ['pointerup', 'pointercancel', 'pointerleave']) c.addEventListener(ev, () => clearTimeout(lp));
    c.addEventListener('contextmenu', e => e.preventDefault());
    c.addEventListener('click', e => {
      if (fired) { fired = false; return; }
      if (e.target.closest('.rd-more')) { readMenu(it); return; }
      if (e.target.closest('.rd-card-ico')) { openRead(it, 'card'); return; }
      if (e.target.closest('.rd-gist, .rd-more-btn')) { toggleRead(it); return; }
      openRead(it, 'paper');
    });
    return c;
  }

  function toggleRead(it) {
    if (rd.expanded.has(it.key)) rd.expanded.delete(it.key); else rd.expanded.add(it.key);
    const cur = Array.from($('read-list').querySelectorAll('.rd-card')).find(x => x.dataset.key === it.key);
    if (cur) cur.replaceWith(readCard(it));
  }

  // Peek sheet (long-press): the card lifts out centred over a dimmed page
  // with the main figure, full title, all authors, year, full gist,
  // progress and Read · Card · Done. Tap outside or swipe down to close.
  let rdPeekEl = null;
  function rdPeekKey(e) { if (e.key === 'Escape') rdPeekClose(); }
  function rdPeekClose() {
    if (!rdPeekEl) return;
    const e = rdPeekEl;
    rdPeekEl = null;
    e.classList.remove('show');
    document.removeEventListener('keydown', rdPeekKey);
    document.body.classList.remove('rd-peek-open');
    setTimeout(() => { if (e.parentNode) e.remove(); }, 220);
  }
  function rdPeek(it) {
    rdPeekClose();
    const pct = it.progress ? Math.round(it.progress.fraction * 100) : 0;
    const left = rdLeft(it);
    const a = it.authorsFull || it.authors || '';
    const e = document.createElement('div');
    e.className = 'rd-peek';
    e.innerHTML =
      '<div class="rd-peek-bd"></div>' +
      '<div class="rd-peek-card" role="dialog" aria-modal="true" aria-label="' + esc(it.title) + '">' +
        (it.thumb ? '<div class="rd-peek-fig"><img src="' + esc(it.thumb) + '" alt=""></div>' : '') +
        '<div class="rd-peek-body">' +
          '<div class="rd-peek-top">' + (it.year ? '<span class="rd-year">' + esc(it.year) + '</span>' : '') + '<div class="rd-peek-t">' + esc(it.title) + '</div></div>' +
          (a ? '<div class="rd-peek-a">' + esc(a) + '</div>' : '') +
          (left ? '<div class="rd-peek-m"><span class="rd-left">' + left + ' min left</span></div>' : '') +
          (it.gist && it.gist.length ? '<ul class="rd-gist rd-peek-gist">' + it.gist.map(g => '<li><span class="rd-sym">' + esc(g.label || '•') + '</span><span class="rd-gtx"><span class="rd-gin">' + rdOrgInline(g.text) + '</span></span></li>').join('') + '</ul>' : '') +
          (it.progress && it.status !== 'unread' ? '<div class="rd-prog"><i style="width:' + pct + '%"></i></div>' : '') +
        '</div>' +
        '<div class="rd-peek-acts">' +
          '<button type="button" class="rd-peek-btn primary" data-act="read">Read</button>' +
          (it.cardPath ? '<button type="button" class="rd-peek-btn" data-act="card">Card</button>' : '') +
          '<button type="button" class="rd-peek-btn" data-act="mark">' + (it.status === 'done' ? 'Unread' : 'Done') + '</button>' +
        '</div>' +
      '</div>';
    for (const sp of e.querySelectorAll('.rd-gtx')) rdMath(sp);
    document.body.appendChild(e);
    document.body.classList.add('rd-peek-open');
    rdPeekEl = e;
    document.addEventListener('keydown', rdPeekKey);
    requestAnimationFrame(() => requestAnimationFrame(() => e.classList.add('show')));
    e.addEventListener('click', ev => {
      if (ev.target.closest('.rd-peek-btn')) {
        const act = ev.target.closest('.rd-peek-btn').dataset.act;
        if (act === 'read') { rdPeekClose(); openRead(it, 'paper'); }
        else if (act === 'card') { rdPeekClose(); openRead(it, 'card'); }
        else { rdPeekClose(); markRead(it, it.status === 'done' ? 'unread' : 'done'); }
        return;
      }
      if (!ev.target.closest('.rd-peek-card')) rdPeekClose();
    });
    const card = e.querySelector('.rd-peek-card');
    const body = e.querySelector('.rd-peek-body');
    let sy = null, dy = 0, st = 0;
    card.addEventListener('pointerdown', ev => {
      if (ev.target.closest('button')) return;
      if (ev.target.closest('.rd-peek-body') && body && body.scrollTop > 0) return;
      sy = ev.clientY; dy = 0; st = Date.now(); card.classList.add('drag');
    });
    card.addEventListener('pointermove', ev => {
      if (sy == null) return;
      dy = ev.clientY - sy;
      if (dy > 0 && (!body || body.scrollTop <= 0)) card.style.setProperty('--rd-dy', dy + 'px');
      if (dy < 0) { card.style.setProperty('--rd-dy', '0px'); card.classList.remove('drag'); }
    });
    const end = () => {
      if (sy == null) return;
      const atTop = !body || body.scrollTop <= 0;
      const drop = atTop && (dy > 56 || (Date.now() - st < 300 && dy > 18));
      sy = null;
      card.classList.remove('drag');
      card.style.setProperty('--rd-dy', '0px');
      if (drop) rdPeekClose();
    };
    card.addEventListener('pointerup', end);
    card.addEventListener('pointercancel', end);
  }

  function setReadViewBtn() {
    const b = $('read-view');
    if (!b) return;
    b.innerHTML = '<svg><use href="#' + (rd.view === 'grid' ? 'i-list' : 'i-grid') + '"/></svg>';
    b.setAttribute('aria-label', rd.view === 'grid' ? 'List view' : 'Grid view');
  }

  function renderRead() {
    const list = $('read-list');
    list.textContent = '';
    list.classList.toggle('grid', rd.view === 'grid');
    setReadViewBtn();
    const items = rd.items;
    const reading = items.filter(i => i.status === 'reading').sort((a, b) => ((b.progress && b.progress.updated) || 0) - ((a.progress && a.progress.updated) || 0));
    const next = items.filter(i => i.status === 'unread');
    const done = items.filter(i => i.status === 'done');
    $('read-sub').textContent = items.length + (items.length === 1 ? ' paper' : ' papers') + (reading.length ? ' · ' + reading.length + ' in progress' : '') + (done.length ? ' · ' + done.length + ' done' : '');
    for (const [title, group] of [['Continue reading', reading], ['Up next', next], ['Done', done]]) {
      if (!group.length) continue;
      list.appendChild(el('div', 'section-h rd-h', esc(title) + ' <span class="count">' + group.length + '</span>'));
      for (const it of group) list.appendChild(readCard(it));
    }
    if (!items.length) list.appendChild(el('div', 'empty', '<b>Nothing to read</b>No papers under the read roots.'));
  }

  $('read-view').addEventListener('click', () => {
    rd.view = rd.view === 'grid' ? 'list' : 'grid';
    try { localStorage.setItem('acp-read-view', rd.view); } catch (_) {}
    renderRead();
  });
  $('dock-read').addEventListener('click', () => navigate({ view: 'read' }));
  $('read-back').addEventListener('click', () => history.back());
  // ============================================================== /read

  // ----------------------------------------------------------- appearance
  // Theme, background image and its strength, kept in localStorage. The
  // inline script in index.html applies the same settings before first paint.

  const AP_KEY = 'acp-appearance', AP_DATA = 'acp-bg-data';
  function apGet() { try { return JSON.parse(localStorage.getItem(AP_KEY) || '{}') || {}; } catch (_) { return {}; } }
  function apApply(a) {
    const d = document.documentElement;
    const theme = a.theme === 'pomegranate' ? 'pomegranate' : 'hermes';
    d.dataset.theme = theme;
    d.dataset.bgs = a.strength === 'off' || a.strength === 'strong' ? a.strength : 'subtle';
    let src = a.bg === 'none' ? '' : a.bg === 'custom' ? (a.url || '') : a.bg === 'upload' ? (localStorage.getItem(AP_DATA) || '') : 'static/art/pomegranate.jpg';
    if (src && !/^data:/.test(src)) { try { src = new URL(src, location.href).href; } catch (_) { src = ''; } }
    if (src) d.style.setProperty('--art', 'url("' + src.replace(/["\\\n]/g, '') + '")'); else d.style.removeProperty('--art');
    const m = document.querySelector('meta[name=theme-color]');
    if (m) m.content = theme === 'pomegranate' ? '#0E0A0A' : '#03042A';
    if (window.AcpMarkup) AcpMarkup.setFab(a.pen === 'on');
  }
  function apRender() {
    const a = apGet(), bg = a.bg || 'pomegranate';
    const mark = (id, v) => $(id).querySelectorAll('button[data-v]').forEach(b => b.classList.toggle('on', b.dataset.v === v));
    mark('ap-theme', a.theme || 'hermes');
    mark('ap-bg', bg);
    mark('ap-strength', a.strength || 'subtle');
    mark('ap-pen', a.pen === 'on' ? 'on' : 'off');
    $('ap-url-row').hidden = $('ap-url-note').hidden = bg !== 'custom';
    if (document.activeElement !== $('ap-bg-url')) $('ap-bg-url').value = a.url || '';
  }
  function apSave(patch) {
    const a = Object.assign(apGet(), patch);
    try { localStorage.setItem(AP_KEY, JSON.stringify(a)); } catch (e) { toast('Could not save: ' + e.message, true); }
    apApply(a);
    apRender();
  }
  const segPick = (id, key) => $(id).addEventListener('click', e => {
    const b = e.target.closest('button[data-v]');
    if (b) apSave({ [key]: b.dataset.v });
  });
  segPick('ap-theme', 'theme');
  segPick('ap-strength', 'strength');
  $('ap-bg').addEventListener('click', e => {
    const b = e.target.closest('button[data-v]');
    if (!b || b.dataset.v === 'upload') return;
    apSave({ bg: b.dataset.v });
    if (b.dataset.v === 'custom') $('ap-bg-url').focus();
  });
  const useUrl = () => apSave({ bg: 'custom', url: $('ap-bg-url').value.trim() });
  $('ap-bg-apply').addEventListener('click', useUrl);
  $('ap-bg-url').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); useUrl(); } });
  // An uploaded image is scaled to at most 1080x1920 and kept as a JPEG data:
  // URL (the CSP allows data: images; blob: would be blocked).
  $('ap-bg-file').addEventListener('change', e => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (!f) return;
    const rd = new FileReader();
    rd.onload = () => {
      const img = new Image();
      img.onload = () => {
        const k = Math.min(1, 1080 / img.naturalWidth, 1920 / img.naturalHeight);
        const c = document.createElement('canvas');
        c.width = Math.max(1, Math.round(img.naturalWidth * k)); c.height = Math.max(1, Math.round(img.naturalHeight * k));
        c.getContext('2d').drawImage(img, 0, 0, c.width, c.height);
        try { localStorage.setItem(AP_DATA, c.toDataURL('image/jpeg', 0.82)); } catch (_) { toast('Image too large to keep', true); return; }
        apSave({ bg: 'upload' });
      };
      img.onerror = () => toast('Not an image', true);
      img.src = rd.result;
    };
    rd.readAsDataURL(f);
  });
  $('dash-settings').addEventListener('click', () => { apRender(); openSheet('sheet-appearance'); });
  // Mark up (markup.js): the gear sheet row, and the optional floating pen.
  function startMarkup() { if (window.AcpMarkup) setTimeout(() => AcpMarkup.start(), 0); }
  $('ap-markup').addEventListener('click', () => { closeSheetNow(); startMarkup(); });
  $('ap-upload').addEventListener('click', () => uploadImagesRow());
  segPick('ap-pen', 'pen');
  apApply(apGet());

  // ========================================================= Home history
  // Past sessions under the live tree: Hermes (state.db) and omp (p14s
  // backup), grouped by agent then day, searchable, infinite scroll. A row
  // opens a preview sheet; Resume opens the session in an Emacs agent-shell
  // (POST api/resume) and we poll api/sessions until it shows up live.

  const hh = {
    q: '', seq: 0, loading: false,
    hermes: [], omp: [], hermesMore: false, ompMore: false, ompTotal: 0,
    hermesError: '', cur: null, resumeSeq: 0, liveKey: '',
  };
  const HH_PAGE = 30;

  function hhLiveSession(it) {
    return it && it.agent === 'hermes' ? sessions.find(s => s.sessionId && s.sessionId === it.id) : null;
  }
  function hhIsLive(it) { return !!(hhLiveSession(it) || it.live); }
  function hhDay(sec) {
    const d = new Date(sec * 1000), now = new Date();
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
    const t = d.getTime();
    if (t >= start) return 'Today';
    if (t >= start - 86400000) return 'Yesterday';
    if (t >= start - 6 * 86400000) return 'This week';
    return 'Older';
  }
  function hhSrcKind(label) {
    const l = String(label || '').toLowerCase();
    return l === 'discord' ? 'discord' : l === 'emacs' ? 'emacs' : l === 'cli' || l === 'tui' ? 'cli' : 'other';
  }
  function hhSrcClass(label) { return hhSrcKind(label); } // inline source pill in the preview sheet
  // Source chips are tiny icons: Discord mark, an italic serif E for Emacs,
  // >_ for CLI/TUI, a dot for anything else.
  const HH_ICO = {
    discord: '<svg viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M19.3 5.3A16 16 0 0 0 15.4 4l-.5 1a14.6 14.6 0 0 0-5.8 0L8.6 4a16 16 0 0 0-3.9 1.3C2.2 9.1 1.5 12.8 1.8 16.4A16 16 0 0 0 6.7 19l1-1.6a10 10 0 0 1-1.6-.8l.4-.3a11.4 11.4 0 0 0 9.8 0l.4.3a10 10 0 0 1-1.6.8l1 1.6a16 16 0 0 0 4.9-2.6c.4-4.2-.7-7.9-2.7-11.1zM8.5 14.3c-1 0-1.7-.9-1.7-1.9s.7-1.9 1.7-1.9 1.8.9 1.7 1.9c0 1-.7 1.9-1.7 1.9zm7 0c-1 0-1.7-.9-1.7-1.9s.7-1.9 1.7-1.9 1.8.9 1.7 1.9c0 1-.7 1.9-1.7 1.9z"/></svg>',
    emacs: '<svg viewBox="0 0 24 24" aria-hidden="true"><text x="12" y="18" text-anchor="middle" font-size="18" font-weight="700" font-style="italic" font-family="Georgia,serif" fill="currentColor">E</text></svg>',
    cli: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7l5 5-5 5M11 17h8" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></svg>',
    other: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="6" fill="currentColor"/></svg>'
  };
  function hhSrcChip(it) {
    const k = hhSrcKind(it.sourceLabel);
    const label = it.sourceLabel || it.source || '';
    return '<span class="hh-src-ico ' + k + '" title="' + esc(label) + '" aria-label="' + esc(label) + '">' + (HH_ICO[k] || '') + '</span>';
  }
  // «…» marks the FTS hit; render it as <mark> after escaping.
  function hhMatchHTML(s) { return esc(s).replace(/«/g, '<mark>').replace(/»/g, '</mark>'); }

  // === pass-home: History view, folding and one-shot filter ===
  // View (agent/project/day), the one-shot filter and folded groups are
  // remembered per device; day groups older than Today start folded.
  hh.view = (() => { const v = localStorage.getItem('acp-hh-view'); return v === 'project' || v === 'day' ? v : 'agent'; })();
  hh.all = localStorage.getItem('acp-hh-oneshot') === '1';
  function hhFoldMap() { try { return JSON.parse(localStorage.getItem('acp-hh-fold') || '{}') || {}; } catch (_) { return {}; } }
  function hhFolded(key) { const m = hhFoldMap(); if (key in m) return !!m[key]; return key.startsWith('d:') && !key.startsWith('d:Today'); }
  function hhToggleFold(key) {
    const m = hhFoldMap();
    m[key] = !hhFolded(key);
    try { localStorage.setItem('acp-hh-fold', JSON.stringify(m)); } catch (_) {}
    hhRender();
  }
  function hhFoldBtn(key, inner, cls) {
    const folded = hhFolded(key);
    const b = el('button', cls + (folded ? ' folded' : ''), inner + '<span class="hh-chev" aria-hidden="true">▾</span>');
    b.type = 'button';
    b.setAttribute('aria-expanded', folded ? 'false' : 'true');
    b.addEventListener('click', e => { e.preventDefault(); hhToggleFold(key); });
    return b;
  }
  function hhDayTree(parent, items, scope) {
    const counts = {};
    for (const it of items) { const d = hhDay(it.lastActive); counts[d] = (counts[d] || 0) + 1; }
    let day = '', tree = null;
    for (const it of items) {
      const d = hhDay(it.lastActive);
      if (d !== day) {
        day = d;
        const key = 'd:' + d + (scope ? '@' + scope : '');
        const folded = hhFolded(key);
        parent.appendChild(hhFoldBtn(key, esc(d) + (folded ? ' <span class="count">' + counts[d] + '</span>' : ''), 'hh-day'));
        if (folded) { tree = null; continue; }
        tree = el('div', 'tree');
        parent.appendChild(tree);
      }
      if (tree) tree.appendChild(hhRow(it));
    }
  }
  function hhAgentGroup(list, name, items, tag) {
    const key = 'a:' + name;
    const folded = hhFolded(key);
    const head = hhFoldBtn(key, blobFor(name) + '<span class="name">' + esc(name) + '</span>' +
      '<span class="tag">' + esc(tag) + '</span>', 'agent hh-agent');
    list.appendChild(head);
    if (!folded) hhDayTree(list, items, name);
  }
  function hhProjectGroups(list, items) {
    const groups = new Map();
    for (const it of items) {
      const p = it.project || 'Other';
      if (!groups.has(p)) groups.set(p, { items: [], last: 0 });
      groups.get(p).items.push(it);
      groups.get(p).last = Math.max(groups.get(p).last, it.lastActive || 0);
    }
    const sorted = [...groups.entries()].sort((a, b) => (a[0] === 'Other') - (b[0] === 'Other') || b[1].last - a[1].last || a[0].localeCompare(b[0]));
    for (const [name, g] of sorted) {
      const key = 'p:' + name;
      const folded = hhFolded(key);
      list.appendChild(hhFoldBtn(key, '<span class="blob">' + esc(initials(name)) + '</span><span class="name">' + esc(name) + '</span>' +
        '<span class="tag">' + g.items.length + (g.items.length === 1 ? ' session' : ' sessions') + '</span>', 'agent hh-agent hh-proj'));
      if (folded) continue;
      const tree = el('div', 'tree');
      for (const it of g.items.slice().sort((a, b) => b.lastActive - a.lastActive)) tree.appendChild(hhRow(it));
      list.appendChild(tree);
    }
  }
  function hhFlatByDay(list, items) {
    const order = ['Today', 'Yesterday', 'This week', 'Older'];
    const buckets = new Map();
    for (const it of items) { const d = hhDay(it.lastActive); if (!buckets.has(d)) buckets.set(d, []); buckets.get(d).push(it); }
    for (const d of order) {
      const arr = buckets.get(d);
      if (!arr || !arr.length) continue;
      arr.sort((a, b) => b.lastActive - a.lastActive);
      const key = 'd:' + d;
      const folded = hhFolded(key);
      list.appendChild(hhFoldBtn(key, esc(d) + (folded ? ' <span class="count">' + arr.length + '</span>' : ''), 'hh-day'));
      if (folded) continue;
      const tree = el('div', 'tree');
      for (const it of arr) tree.appendChild(hhRow(it));
      list.appendChild(tree);
    }
  }
  // === /pass-home: History view, folding and one-shot filter ===

  async function hhLoad(reset) {
    if (reset) {
      hh.seq++;
      Object.assign(hh, { hermes: [], omp: [], hermesMore: false, ompMore: false, ompTotal: 0, hermesError: '', loading: false });
      hhRender();
    }
    if (hh.loading) return;
    const first = !hh.hermes.length && !hh.omp.length;
    let agent = '';
    if (!first) {
      if (hh.hermesMore) agent = 'hermes';
      else if (hh.ompMore) agent = 'omp';
      else return;
    }
    const offset = agent === 'omp' ? hh.omp.length : agent === 'hermes' ? hh.hermes.length : 0;
    const seq = hh.seq;
    hh.loading = true;
    hhRenderMore();
    try {
      const qs = new URLSearchParams({ limit: HH_PAGE, offset });
      if (hh.q) qs.set('q', hh.q);
      if (hh.all) qs.set('oneshot', '1');
      if (agent) qs.set('agent', agent);
      const r = await api('api/history?' + qs, undefined, 'GET');
      if (seq !== hh.seq) return;
      if (!agent || agent === 'hermes') { hh.hermes = hh.hermes.concat(r.hermes || []); hh.hermesMore = !!r.hermesMore; hh.hermesError = r.hermesError || ''; }
      if (!agent || agent === 'omp') { hh.omp = hh.omp.concat(r.omp || []); hh.ompMore = !!r.ompMore; hh.ompTotal = r.ompTotal || 0; }
      hhRender();
    } catch (e) {
      if (seq === hh.seq) $('hh-more').textContent = 'History failed: ' + e.message;
    } finally {
      if (seq === hh.seq) { hh.loading = false; hhRenderMore(); hhMaybeMore(); }
    }
  }

  function hhRenderMore() {
    const m = $('hh-more');
    m.textContent = hh.loading ? 'Loading…' : '';
  }

  function hhRow(it) {
    const r = el('div', 'srow hrow');
    r.setAttribute('role', 'button');
    let line, cls = '';
    if (it.match) line = hhMatchHTML(it.match);
    else {
      const text = it.summary || it.lastAgent || (it.lastUser ? 'You: ' + it.lastUser : shortPath(it.cwd));
      line = previewText(text);
      if (it.summary) cls = ' hh-sum';
    }
    r.innerHTML = '<div class="body"><div class="t">' + esc(it.title) + '</div>' +
      '<div class="p">' + hhSrcChip(it) + (it.warn ? '<span class="hh-warn-dot" title="Discord thread active">●</span>' : '') +
      '<span class="hh-line' + cls + '">' + line + '</span></div></div>' +
      '<span class="tm">' + timeAgo(it.lastActive * 1000) + '</span>';
    r.addEventListener('click', () => hhOpen(it));
    return r;
  }

  function hhRender() {
    const list = $('hh-list');
    list.textContent = '';
    // Live sessions are already in Live / Needs you; keep them out of History.
    const hermes = hh.hermes.filter(it => !hhIsLive(it));
    const omp = hh.omp.filter(it => !hhIsLive(it));
    const nH = hermes.length + (hh.hermesMore ? '+' : '');
    $('hh-count').textContent = hh.q ? (hermes.length + omp.length) + (hh.hermesMore ? '+' : '') + ' found' : '';
    for (const b of $('hh-views').querySelectorAll('button')) b.classList.toggle('on', b.dataset.hhv === hh.view);
    $('hh-oneshot').setAttribute('aria-pressed', hh.all ? 'true' : 'false');
    if (hh.hermesError) list.appendChild(el('div', 'hh-empty', esc(hh.hermesError)));
    const all = hermes.concat(omp);
    if (hh.view === 'project') {
      if (all.length) hhProjectGroups(list, all);
    } else if (hh.view === 'day') {
      if (all.length) hhFlatByDay(list, all);
    } else {
      if (hermes.length) hhAgentGroup(list, 'Hermes', hermes, nH + ' sessions');
      if (omp.length) hhAgentGroup(list, 'omp · p14s', omp, hh.ompTotal + ' sessions · read-only');
    }
    if (!all.length && !hh.loading) {
      list.appendChild(el('div', 'hh-empty', hh.q ? 'Nothing matches “' + esc(hh.q) + '”.'
        : hh.all ? 'No past sessions.' : 'No past sessions. One-shot runs are hidden; tap one-shot to show them.'));
    }
  }

  // History hides live sessions, so a live↔dead transition must re-render the
  // list (the dashboard polls api/sessions every few seconds). Re-render only
  // when membership changed, to avoid resetting the user's scroll otherwise.
  function hhMarkLive() {
    const list = $('hh-list');
    if (!list) return;
    const key = hh.hermes.filter(hhIsLive).map(it => it.id).sort().join(',') + '|' +
      hh.omp.filter(hhIsLive).map(it => it.id).sort().join(',');
    if (key === hh.liveKey) return;
    hh.liveKey = key;
    hhRender();
  }

  // Infinite scroll: load the next page when the footer nears the viewport.
  function hhMaybeMore() {
    if (hh.loading || !(hh.hermesMore || hh.ompMore) || state.view !== 'dash') return;
    const sc = $('dash-list');
    const m = $('hh-more');
    if (m.getBoundingClientRect().top - sc.getBoundingClientRect().bottom < 600) hhLoad(false);
  }
  $('dash-list').addEventListener('scroll', () => { if (!hh.loading) requestAnimationFrame(hhMaybeMore); }, { passive: true });

  // pass2-global: the dock hides on scroll down and returns on scroll up,
  // matching the doc header auto-hide.
  (function dockAutoHide() {
    const dock = document.querySelector('#dash .dock');
    const sc = $('dash-list');
    if (!dock || !sc) return;
    let last = 0;
    sc.addEventListener('scroll', () => {
      const y = sc.scrollTop, dy = y - last;
      if (y <= 12) dock.classList.remove('dock-hidden');
      else if (dy > 6) dock.classList.add('dock-hidden');
      else if (dy < -6) dock.classList.remove('dock-hidden');
      if (Math.abs(dy) > 2 || y <= 12) last = y;
    }, { passive: true });
  })();

  let hhTimer = null;
  $('hh-q').addEventListener('input', () => {
    $('hh-clear').hidden = !$('hh-q').value;
    clearTimeout(hhTimer);
    hhTimer = setTimeout(() => {
      const q = $('hh-q').value.trim();
      if (q === hh.q) return;
      hh.q = q;
      hhLoad(true);
    }, 280);
  });
  $('hh-q').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); e.target.blur(); } });
  $('hh-clear').addEventListener('click', e => {
    e.preventDefault();
    $('hh-q').value = ''; $('hh-clear').hidden = true;
    if (hh.q) { hh.q = ''; hhLoad(true); }
  });
  $('hh-views').addEventListener('click', e => {
    const b = e.target.closest('button[data-hhv]');
    if (!b || hh.view === b.dataset.hhv) return;
    hh.view = b.dataset.hhv;
    try { localStorage.setItem('acp-hh-view', hh.view); } catch (_) {}
    hhRender();
  });
  $('hh-oneshot').addEventListener('click', () => {
    hh.all = !hh.all;
    try { localStorage.setItem('acp-hh-oneshot', hh.all ? '1' : '0'); } catch (_) {}
    hhLoad(true);
  });

  // ---------------------------------------------------------- preview sheet

  function hhFmtTime(sec) {
    if (!sec) return '';
    const d = new Date(sec * 1000);
    const today = d.toDateString() === new Date().toDateString();
    return today ? d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
      : d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' + d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  function hhSetMeta(it) {
    $('hp-title').textContent = it.title || 'Session';
    const src = $('hp-src');
    src.className = 'hh-src ' + hhSrcClass(it.sourceLabel);
    src.textContent = it.sourceLabel || '';
    const bits = [it.agent === 'omp' ? 'omp · p14s' : 'Hermes', shortPath(it.cwd), it.messages ? it.messages + ' messages' : '',
      it.cost >= 0.01 ? usMoney(it.cost) : '',
      'active ' + timeAgo(it.lastActive * 1000) + (timeAgo(it.lastActive * 1000) === 'now' ? '' : ' ago')].filter(Boolean);
    $('hp-meta').innerHTML = (it.summary ? '<div class="hp-sum">' + esc(it.summary) + '</div>' : '') +
      (hhIsLive(it) ? '<span class="hh-live-pill">live</span>' : '') + esc(bits.join(' · '));
  }

  function hhResetActions(it) {
    $('hp-warn').hidden = true;
    $('hp-keep').hidden = true;
    $('hp-progress').hidden = true;
    const note = $('hp-note');
    const btn = $('hp-resume');
    btn.hidden = false;
    btn.disabled = false;
    note.hidden = true;
    if (it.agent === 'omp' || !it.resumable) {
      btn.textContent = 'Resume in Emacs';
      btn.disabled = true;
      note.textContent = it.note || 'Resume is not available for this session.';
      note.hidden = false;
    } else if (hhIsLive(it)) {
      btn.textContent = 'Open live chat';
    } else {
      btn.textContent = 'Resume in Emacs';
    }
  }

  async function hhOpen(it) {
    hh.cur = it;
    hh.resumeSeq++;
    hhSetMeta(it);
    hhResetActions(it);
    const box = $('hp-msgs');
    box.innerHTML = '<div class="doc-loading">Loading…</div>';
    openSheet('sheet-history');
    try {
      const r = await api('api/history/preview?id=' + encodeURIComponent(it.id), undefined, 'GET');
      if (hh.cur !== it) return;
      Object.assign(it, r.session || {}, { title: (r.session && r.session.title) || it.title });
      hhSetMeta(it);
      hhResetActions(it);
      if (it.agent === 'hermes' && !(it.cost >= 0)) {
        api('api/usage/session?id=' + encodeURIComponent(it.id), undefined, 'GET').then(u => {
          const c = u && u.total ? u.total.costUsd : 0;
          if (hh.cur === it && c >= 0.01) { it.cost = c; hhSetMeta(it); }
        }).catch(() => {});
      }
      box.textContent = '';
      const msgs = r.messages || [];
      if (!msgs.length) box.appendChild(el('div', 'hh-empty', 'No messages to show.'));
      for (const m of msgs) {
        if (m.role === 'user') {
          const d = el('div', 'msg-user hp-msg', '<div><div class="bubble"></div><div class="meta"></div></div>');
          AcpMd.renderInto(d.querySelector('.bubble'), m.text.replace(/^\[[^\]\n]{1,40}\]\s+/, '').replace(/([^\n])\n(?!\n)/g, '$1  \n'));
          d.querySelector('.meta').textContent = hhFmtTime(m.time);
          box.appendChild(d);
        } else {
          const d = el('div', 'msg-agent hp-msg', '<div class="md"></div><div class="hp-time"></div>');
          AcpMd.renderInto(d.querySelector('.md'), m.text);
          d.querySelector('.hp-time').textContent = hhFmtTime(m.time);
          box.appendChild(d);
        }
      }
      requestAnimationFrame(() => { box.scrollTop = box.scrollHeight; markHS(box); });
    } catch (e) {
      if (hh.cur === it) box.innerHTML = '<div class="hh-empty">' + esc(e.message) + '</div>';
    }
  }

  function hhProgress(text, done) {
    $('hp-progress').hidden = false;
    $('hp-progress').classList.toggle('done', !!done);
    $('hp-progress-text').textContent = text;
  }

  // resuming: the session was just resumed and is still loading in Emacs;
  // the chat then waits for the end of the loaded history before rendering.
  function hhGoLive(pid, resuming) {
    if (resuming) pendingResumePid = pid;
    closeSheetNow();
    navigate({ view: 'chat', pid });
  }

  // Resume, then open the chat as soon as the session's socket shows up in
  // api/sessions (the chat itself shows the replay loading). A long history
  // can take Emacs a while, so after RESUME_POLL_MAX we ask instead of
  // giving up: Keep waiting restarts the clock.
  const RESUME_POLL_MAX = 90000;
  async function hhResume(force) {
    const it = hh.cur;
    if (!it || it.agent !== 'hermes') return;
    const liveNow = hhLiveSession(it);
    if (liveNow) { hhGoLive(liveNow.pid); return; }
    if (it.warn && !force) {
      const n = it.warnMinutes || 0;
      $('hp-warn-text').textContent = 'This Discord thread was active ' + (n < 1 ? 'just now' : n + ' min ago') +
        '; resuming from two places can split its history. Resume anyway?';
      $('hp-warn').hidden = false;
      return;
    }
    $('hp-warn').hidden = true;
    $('hp-keep').hidden = true;
    const btn = $('hp-resume');
    btn.disabled = true;
    const seq = ++hh.resumeSeq;
    hh.resumeT0 = Date.now();
    hhProgress('Opening in Emacs…');
    let r;
    try {
      r = await api('api/resume', { id: it.id });
    } catch (e) {
      if (seq !== hh.resumeSeq) return;
      hhProgress('Resume failed: ' + e.message, true);
      btn.disabled = false;
      return;
    }
    if (seq !== hh.resumeSeq) return;
    if (r.live && r.pid) { hhGoLive(r.pid); return; }
    hhPoll(it, seq, Date.now());
  }
  function hhPoll(it, seq, t0) {
    const poll = async () => {
      if (seq !== hh.resumeSeq) return;
      await refreshSessions();
      if (seq !== hh.resumeSeq) return;
      const s = hhLiveSession(it);
      if (s) {
        hhProgress('Loading latest messages…');
        hhGoLive(s.pid, true);
        hhLoad(true);
        return;
      }
      const waited = Date.now() - t0;
      const secs = Math.round((Date.now() - hh.resumeT0) / 1000);
      if (waited < RESUME_POLL_MAX) {
        hhProgress('Opening in Emacs…' + (secs >= 3 ? ' (' + secs + ' s)' : ''));
        setTimeout(poll, 1000);
      } else {
        hhProgress('Not live after ' + secs + ' s. Long sessions can take Emacs a while to load; check the buffer there, or keep waiting.', true);
        $('hp-keep').hidden = false;
        $('hp-keep').onclick = () => {
          $('hp-keep').hidden = true;
          hhProgress('Opening in Emacs… (' + secs + ' s)');
          hhPoll(it, seq, Date.now());
        };
        $('hp-resume').disabled = false;
      }
    };
    setTimeout(poll, 800);
  }
  $('hp-resume').addEventListener('click', () => hhResume(false));
  $('hp-warn-go').addEventListener('click', () => hhResume(true));
  $('hp-warn-cancel').addEventListener('click', () => { $('hp-warn').hidden = true; });
  $('hp-copy').addEventListener('click', async () => {
    const id = hh.cur && hh.cur.id;
    if (!id) return;
    try { await navigator.clipboard.writeText(id); toast('Copied ' + id); }
    catch (_) {
      const ta = el('textarea'); ta.value = id; document.body.appendChild(ta); ta.select();
      try { document.execCommand('copy'); toast('Copied ' + id); } catch (e) { toast(id); }
      ta.remove();
    }
  });

  hhLoad(true);
  // ======================================================= /Home history

  // ================================================================ Usage
  // Claude pool quotas (api/usage: personal + NEU, 5-hour and 7-day, burn
  // rate, projection) as a Home card and a detail sheet; per-session usage
  // (api/usage/session) as a chip in the chat header. Context comes live
  // from usage_update notifications, else a rough estimate from state.db.

  const us = { data: null, loading: false, at: 0, sess: null, sessId: '', sessAt: 0, costs: new Map(), costAt: 0 };
  const US_WIN = ['5h', '7d'];

  function usLeft(ms) {
    const m = Math.max(0, Math.round(ms / 60000));
    if (m < 60) return m + 'm';
    const h = Math.floor(m / 60);
    if (h < 48) return h + 'h ' + String(m % 60).padStart(2, '0') + 'm';
    return Math.floor(h / 24) + 'd ' + (h % 24) + 'h';
  }
  function usLeftShort(ms) {
    const m = Math.max(0, Math.round(ms / 60000));
    if (m < 60) return m + 'm';
    const h = Math.floor(m / 60);
    return h < 48 ? h + 'h' : Math.floor(h / 24) + 'd';
  }
  function usAt(ms) {
    const d = new Date(ms), soon = ms - Date.now() < 20 * 3600e3;
    const t = d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
    return soon ? t : d.toLocaleDateString([], { weekday: 'short' }) + ' ' + t;
  }
  function usLevel(p) { return p >= 80 ? 3 : p >= 60 ? 2 : p >= 40 ? 1 : 0; }
  function usPct(p) { return (p < 10 && p % 1 ? p.toFixed(1) : Math.round(p)) + '%'; }
  function usMoney(c) { return c >= 100 ? '$' + Math.round(c) : c >= 10 ? '$' + c.toFixed(1) : '$' + (c || 0).toFixed(2); }
  function usTok(n) {
    n = n || 0;
    return n >= 1e9 ? (n / 1e9).toFixed(1) + 'B' : n >= 1e6 ? (n / 1e6).toFixed(1) + 'M' : n >= 1e3 ? (n / 1e3).toFixed(n >= 1e5 ? 0 : 1) + 'k' : String(n);
  }
  function usLimit(pool, win) { return pool && (pool.limits || []).find(l => l.window === win); }

  async function usageLoad(refresh) {
    if (us.loading) return;
    us.loading = true;
    if (refresh) $('us-refresh').textContent = 'Refreshing…';
    try {
      us.data = await api('api/usage' + (refresh ? '?refresh=1' : ''), undefined, 'GET');
      us.at = Date.now();
    } catch (e) {
      if (!us.data) us.data = { error: e.message, pools: [] };
    } finally {
      us.loading = false;
      $('us-refresh').textContent = 'Refresh';
      usageCard();
      if (openSheetId === 'sheet-usage') usageSheet();
    }
  }

  // === pass-home: usage card ===
  // One compact row per subscription, only the windows it actually has
  // (NEU has no 7d; OpenCode Go has 5h, 7d and monthly). The warning line
  // only appears when the projection nears 100%.
  const US_WIN_SHORT = { '5h': '5h', '7d': '7d', 'monthly': 'mo' };
  function usWinShort(w) { return US_WIN_SHORT[w] || w; }
  function usCell(l) {
    if (!l) return '';
    const lv = usLevel(l.pct);
    const proj = l.projectedAtReset != null && l.projectedAtReset > l.pct ? Math.min(100, l.projectedAtReset) : 0;
    const warn = l.hitsFullAt ? '<div class="uc-r"><span class="uc-hot">100% in ' + usLeftShort(l.hitsFullAt - Date.now()) + '</span></div>' : '';
    return '<div class="uc-cell lv' + lv + '"><div class="uc-top"><span class="uc-w">' + esc(usWinShort(l.window)) + '</span><span class="uc-p">' + usPct(l.pct) + '</span></div>' +
      '<div class="ubar">' + (proj ? '<b style="width:' + proj + '%"></b>' : '') + '<i style="width:' + Math.min(100, l.pct) + '%"></i></div>' + warn + '</div>';
  }

  function usageCard() {
    const c = $('uc'), d = us.data;
    if (!d) { c.hidden = true; return; }
    c.hidden = false;
    const pools = d.pools || [];
    let h = '<div class="uc-head"><span class="uc-t">Usage</span><span class="uc-sub">' +
      (d.error ? 'unavailable' : d.lastFetched ? (d.stale ? '<span class="uc-stale">stale · </span>' : '') + timeAgo(d.lastFetched) + (timeAgo(d.lastFetched) === 'now' ? '' : ' ago') : 'loading…') +
      '</span><span class="chev">›</span></div>';
    for (const p of pools) {
      const limits = p.limits || [];
      if (!limits.length && p.id === 'opencode-go') continue;
      h += '<div class="uc-row"><span class="uc-pool">' + esc(p.label) + (p.error ? ' <span class="uc-stale">!</span>' : '') + '</span>' +
        (limits.length ? limits.map(usCell).join('')
          : '<div class="uc-cell none"><span class="uc-note">' + (p.error ? 'unavailable' : 'loading…') + '</span></div>') + '</div>';
    }
    c.innerHTML = h;
    if (state.view === 'dash' && sessionsLoadedAt) dashStatus();
  }
  $('uc').addEventListener('click', () => { usageSheet(); openSheet('sheet-usage'); if (!us.data || Date.now() - us.at > 60000) usageLoad(false); });

  function usBurn(l) {
    if (!l.resetsAt) return l.pct ? '' : 'Window not started: it begins with the next request.';
    const left = l.resetsAt - Date.now();
    const parts = [];
    if (l.ratePerHour != null) parts.push('<b>' + l.ratePerHour.toFixed(1) + '%/h</b> ' + (l.rateSource === '1h' ? 'over the last hour' : 'average this window'));
    if (l.hitsFullAt) parts.push('<span class="uc-hot">at this rate: hits 100% in ' + usLeft(l.hitsFullAt - Date.now()) + '</span>');
    else if (l.projectedAtReset != null) parts.push('at this rate: ~' + Math.round(Math.min(100, l.projectedAtReset)) + '% when it resets in ' + usLeft(left));
    return parts.join(' · ');
  }

  function usageSheet() {
    const d = us.data || { pools: [] };
    // Quiet by design: one line per window (name · bar · % · resets in),
    // a warning only when the window is on track to hit 100% before reset.
    $('us-sub').textContent = d.error ? 'Error: ' + d.error
      : d.lastFetched ? 'Updated ' + usAt(d.lastFetched) + (d.stale ? ' (stale)' : '') : 'Loading…';
    let h = '';
    for (const p of d.pools || []) {
      if (!(p.limits || []).length && !p.error) continue;
      h += '<div class="us-pool"><div class="us-pn">' + esc(p.label) + '</div>';
      if (p.error) h += '<div class="us-err">' + esc(p.error) + '</div>';
      for (const l of p.limits || []) {
        const lv = usLevel(l.pct);
        const left = l.resetsAt ? usLeft(l.resetsAt - Date.now()) : '';
        const hot = l.hitsFullAt && l.resetsAt && l.hitsFullAt < l.resetsAt;
        h += '<div class="us-row lv' + lv + '"><span class="us-w">' + esc(l.label.replace(/^Claude\s+/i, '')) + '</span>' +
          '<span class="ubar"><i style="width:' + Math.min(100, l.pct) + '%"></i></span>' +
          '<span class="us-p">' + usPct(l.pct) + '</span><span class="us-r">' + (left ? esc(left) : '') + '</span></div>' +
          (hot ? '<div class="us-hot">hits 100% in ' + usLeft(l.hitsFullAt - Date.now()) + '</div>' : '');
      }
      h += '</div>';
    }
    if (d.spend && d.spend.length) {
      const tot = d.spend.reduce((a, s) => a + (s.costUsd || 0), 0);
      h += '<div class="us-foot">Hermes today ≈ ' + usMoney(tot) + ' API-equivalent</div>';
    }
    $('us-body').innerHTML = h || '<div class="us-note">Loading…</div>';
  }
  $('us-refresh').addEventListener('click', () => {
    if (us.data && us.data.lastFetched && Date.now() - us.data.lastFetched < 60000) { toast('Fetched under a minute ago'); return; }
    usageLoad(true);
  });

  // ----- chat header chip

  function usCtxSize() { return +localStorage.getItem('acp-usage-ctx-size') || 0; }
  // The model's context window in tokens, so the chip can show a % from the
  // first paint (stored-transcript estimate ÷ window) instead of a bare token
  // count that flips to a % later. Hermes model names carry the window as a
  // suffix ([1m], [200k]); the shorthands cover the legacy names in state.db.
  function ctxWindow(model) {
    const m = (model || '').trim().toLowerCase();
    const enc = m.match(/\[(\d+(?:\.\d+)?)\s*(m|k)\]$/);
    if (enc) return Math.round(parseFloat(enc[1]) * (enc[2] === 'm' ? 1e6 : 1e3));
    if (m === 'opus' || /(?:^|[^a-z])opus(?:[^a-z]|$)/.test(m)) return 1000000;
    if (/sonnet|haiku/.test(m)) return 200000;
    if (/deepseek/.test(m)) return 128000;
    if (/gpt|gemini|claude|^o[0-9]/.test(m)) return 200000;
    return 0;
  }
  function usageChipRender() {
    const b = $('chat-usage');
    let pct = null, approx = false, tokOnly = 0;
    if (chat.usage && chat.usage.size) {
      pct = 100 * chat.usage.used / chat.usage.size;
    } else if (us.sess && us.sess.id === chat.sessionId && us.sess.contextEstimate) {
      const size = usCtxSize() || ctxWindow(us.sess.model);
      if (size) { pct = 100 * us.sess.contextEstimate / size; approx = true; }
      else tokOnly = us.sess.contextEstimate;
    } else if (chat.usage && chat.usage.used) {
      const size = usCtxSize() || ctxWindow(us.sess && us.sess.model);
      if (size) { pct = 100 * chat.usage.used / size; approx = true; }
      else tokOnly = chat.usage.used;
    }
    if (pct == null && !tokOnly) { b.hidden = true; b.textContent = ''; return; }
    b.hidden = false;
    if (pct != null) {
      b.className = 'uchip lv' + usLevel(pct) + (approx ? ' approx' : '');
      b.textContent = (approx ? '~' : '') + Math.round(pct) + '%';
      b.title = 'Context used · tap for usage';
    } else {
      b.className = 'uchip lv0 approx';
      b.textContent = '~' + usTok(tokOnly);
      b.title = 'Context tokens (estimated) · tap for usage';
    }
  }
  async function usageSessLoad(force) {
    const id = chat.sessionId;
    if (!id || !/^(\d{8}_\d{6}_[0-9a-f]+|local-[0-9a-f]+)$/.test(id)) { usageChipRender(); return; }
    // Only skip when the cached data is this session's (a prefetched neighbour
    // may have filled us.sess in the meantime).
    if (!force && us.sess && us.sess.id === id && Date.now() - us.sessAt < 30000) return;
    us.sessId = id; us.sessAt = Date.now();
    try { us.sess = await api('api/usage/session?id=' + encodeURIComponent(id), undefined, 'GET'); }
    catch (_) { us.sess = null; }
    if (chat.sessionId === id) { usageChipRender(); if (openSheetId === 'sheet-susage') sessionUsageSheet(); }
  }
  function usageChipSync() {
    if (!chat.pid) return;
    if (chat.sessionId !== us.sessId) { us.sess = null; }
    usageChipRender();
    usageSessLoad(false);
  }
  function usageChipLive(live) {
    if (chat.usage && chat.usage.size) localStorage.setItem('acp-usage-ctx-size', chat.usage.size);
    if (chat.usage && chat.usage.size && chat.sessionId) {
      try {
        const m = JSON.parse(localStorage.getItem('acp-ctx-pct') || '{}');
        m[chat.sessionId] = 100 * chat.usage.used / chat.usage.size;
        localStorage.setItem('acp-ctx-pct', JSON.stringify(m));
      } catch (_) {}
    }
    if (!live) return;
    usageChipRender();
    // A usage_update follows each turn: the tokens in state.db moved too.
    setTimeout(() => usageSessLoad(true), 1500);
    if (openSheetId === 'sheet-susage') sessionUsageSheet();
  }

  function sessionUsageSheet() {
    const s = us.sess && us.sess.id === chat.sessionId ? us.sess : null;
    $('su-title').textContent = chat.title || 'Session usage';
    $('su-pool').textContent = s ? (s.pool === 'neu' ? 'NEU pool' : s.pool === 'personal' ? 'Personal pool' : 'Other') : '';
    let h = '<div class="us-sh">Context</div>';
    if (chat.usage && chat.usage.size) {
      const p = 100 * chat.usage.used / chat.usage.size;
      h += '<div class="us-lim lv' + usLevel(p) + '"><div class="us-lh"><span>' + usTok(chat.usage.used) + ' of ' + usTok(chat.usage.size) + ' tokens</span><span class="us-big">' + Math.round(p) + '%</span></div>' +
        '<div class="ubar big"><i style="width:' + Math.min(100, p) + '%"></i></div><div class="us-note">Live, from the agent\'s last usage update.</div></div>';
    } else if (s && s.contextEstimate) {
      const size = usCtxSize();
      h += '<div class="us-lim"><div class="us-lh"><span>~' + usTok(s.contextEstimate) + (size ? ' of ' + usTok(size) : '') + ' tokens</span><span class="us-big">' + (size ? '~' + Math.round(100 * s.contextEstimate / size) + '%' : '') + '</span></div>' +
        '<div class="us-note">Estimated from the stored transcript; the live figure arrives after the next turn.</div></div>';
    } else h += '<div class="us-note">No context figure yet; it arrives after the next turn.</div>';
    if (s && s.total) {
      const t = s.total, sub = s.subagents || {};
      const kv = (k, v) => '<div class="us-kv"><span>' + k + '</span><span>' + v + '</span></div>';
      h += '<div class="us-sh">This session' + (s.model ? ' · ' + esc(s.model) : '') + '</div>' +
        kv('Cost (API-equivalent)', '<b>' + usMoney(t.costUsd) + '</b>' + (s.costStatus ? ' <small>' + esc(s.costStatus) + '</small>' : '')) +
        kv('Calls', t.calls) + kv('Input', usTok(t.input)) + kv('Output', usTok(t.output)) +
        kv('Cache read / write', usTok(t.cacheRead) + ' / ' + usTok(t.cacheWrite)) + (t.reasoning ? kv('Reasoning', usTok(t.reasoning)) : '');
      const extra = (s.rows || []).filter(r => r.task);
      if (extra.length) h += extra.map(r => kv('of which ' + esc(r.task.replace(/_/g, ' ')), usMoney(r.costUsd) + ' <small>' + r.calls + ' calls</small>')).join('');
      if (sub.count) h += '<div class="us-sh">Subagents · NEU pool</div>' + kv(sub.count + ' subagent' + (sub.count === 1 ? '' : 's'), '<b>' + usMoney(sub.costUsd) + '</b> <small>' + sub.calls + ' calls</small>') +
        kv('Input / output', usTok(sub.input) + ' / ' + usTok(sub.output)) +
        kv('Total with subagents', '<b>' + usMoney(t.costUsd + sub.costUsd) + '</b>');
    } else if (!s) h += '<div class="us-note">' + (chat.sessionId ? 'No token records for this session (only Hermes sessions are tracked).' : 'Connecting…') + '</div>';
    $('su-body').innerHTML = h;
  }
  $('chat-usage').addEventListener('click', e => { e.stopPropagation(); sessionUsageSheet(); openSheet('sheet-susage'); usageSessLoad(true); });
  $('su-pools').addEventListener('click', () => { usageSheet(); openSheet('sheet-usage'); if (!us.data) usageLoad(false); });

  // History rows no longer show cost; it lives in the preview sheet and
  // the per-session usage sheet (pass-home).

  // Home card: on boot, then every minute while Home is visible (the server
  // caches; it refetches from omp every 5 minutes on its own).
  usageLoad(false);
  setInterval(() => { if (state.view === 'dash' && document.visibilityState === 'visible') usageLoad(false); else if (us.data) usageCard(); }, 60000);
  // ============================================================== /Usage

  // ------------------------------------------------------------ lifecycle

  let pollTimer = null;
  function schedulePoll() {
    clearTimeout(pollTimer);
    const every = state.view === 'dash' ? 6000 : state.view === 'chat' ? 15000 : 30000;
    pollTimer = setTimeout(async () => {
      if (document.visibilityState === 'visible' && (state.view === 'dash' || state.view === 'chat')) await refreshSessions();
      schedulePoll();
    }, every);
  }
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState !== 'visible') return;
    if (Date.now() - sessionsLoadedAt > 3000) refreshSessions();
    if (state.view === 'chat' && chat.pid && !wsOpen() && !(chat.ws && chat.ws.readyState === 0)) {
      chat.reconnectDelay = 0; scheduleReconnect();
    }
  });

  const ro = new ResizeObserver(measureComposer);
  ro.observe($('composer'));
  ro.observe($('belt'));

  if ('serviceWorker' in navigator && window.isSecureContext) {
    navigator.serviceWorker.register('sw.js').catch(() => {});
  }

  // Boot
  fitViewport();
  const params = new URLSearchParams(location.search);
  const last = [...params.keys()].length ? null : savedState();
  history.replaceState({ view: 'dash' }, '');
  if (last && last.dash) requestAnimationFrame(() => { $('dash-list').scrollTop = last.dash; });
  // Paint the last known sessions immediately so the status line (and list)
  // do not wait on the first /api/sessions round-trip.
  try {
    const c = JSON.parse(localStorage.getItem(SESS_LS) || 'null');
    if (c && Array.isArray(c.sessions)) {
      sessions = c.sessions;
      sessionsLoadedAt = c.at || 0;
      renderDash();
    }
  } catch (_) { /* ignore a corrupt cache */ }
  refreshSessions().then(() => {
    if (last && last.st && last.st.view !== 'dash') {
      const st = last.st;
      if (st.view !== 'chat' || sessions.some(s => s.pid === st.pid)) navigate(st);
    }
    const pid = +params.get('pid');
    if (pid && sessions.some(s => s.pid === pid)) navigate({ view: 'chat', pid });
    // Deep links: ?doc=<path>[&read=1][&h=<heading>] (from Discord, notes,
    // agents). The query is cleared once used so a reload lands on Home.
    if (params.get('doc')) {
      const d = params.get('doc'), h = params.get('h') || undefined;
      const read = params.get('read') === '1' || /\/papers\/[^/]+\/(paper|card)\.org$/.test(d);
      navigate(Object.assign({ view: 'doc', path: d }, h ? { anchor: h } : {}, read ? { read: true } : {}));
    }
    if (params.get('edit')) openEdit(params.get('edit'));
    if (location.search) history.replaceState(history.state, '', location.pathname + location.hash);
    if (params.get('view') === 'reports') navigate({ view: 'reports' });
    if (params.get('view') === 'read') navigate({ view: 'read' });
  });
  if (params.get('capture')) setTimeout(openCapture, 100);
  // Warm the org view's CodeMirror bundle once the app is idle, so the
  // first document opens without waiting for it.
  setTimeout(() => (window.requestIdleCallback || setTimeout)(() => loadEditorLib().catch(() => {})), 2500);

  // Prefill from a native share (Android wrapper): #compose=<text>[&target=new|recent][&pid=N].
  // A fragment keeps the text out of server logs. target=new (default) opens the
  // New agent sheet with the task filled in; target=recent (or a known pid) opens
  // that chat with the composer prefilled. Nothing is sent automatically.
  function handleCompose() {
    if (!location.hash.startsWith('#compose=')) return;
    const hp = new URLSearchParams(location.hash.slice(1));
    const text = hp.get('compose') || '';
    history.replaceState(history.state, '', location.pathname + location.search);
    if (!text) return;
    const pid = +hp.get('pid');
    const recent = ordered().slice().sort((a, b) => (b.lastActivity || 0) - (a.lastActivity || 0))[0];
    const target = pid && sessions.some(s => s.pid === pid) ? pid : hp.get('target') === 'recent' && recent ? recent.pid : 0;
    if (target) {
      navigate({ view: 'chat', pid: target });
      const p = $('prompt');
      p.value = text; autosize(); updateComposer();
    } else {
      openNewAgent();
      $('new-task').value = text;
    }
  }
  window.addEventListener('hashchange', () => refreshSessions().then(handleCompose));
  if (location.hash.startsWith('#compose=')) refreshSessions().then(handleCompose);
  schedulePoll();
  measureComposer();

  // ------------------------------------------------------ escape hatch (m1-hatch)
  // Long-press the header ⋯ stops the turn and unsticks Emacs (T45). The tap
  // fallback is the ⋯ menu's "Stop" row while busy. On Home and in the org
  // view the same sheet opens without step 1 (no turn to cancel).

  // Bind a long-press (480 ms, no movement): haptic tick then onFire. The
  // click that follows is suppressed via lpConsumed(el).
  // The click that ends a long-press lands on whatever the press opened
  // (a sheet's backdrop would close it at once): swallow it.
  let lpSwallowUntil = 0;
  window.addEventListener('click', e => {
    if (Date.now() < lpSwallowUntil) { lpSwallowUntil = 0; e.stopPropagation(); e.preventDefault(); }
  }, true);
  function lpBind(el, onFire) {
    let lp = null, x0 = 0, y0 = 0;
    el.addEventListener('pointerdown', e => {
      el._lpFired = false; x0 = e.clientX; y0 = e.clientY;
      clearTimeout(lp);
      lp = setTimeout(() => { el._lpFired = true; lpSwallowUntil = Date.now() + 800; if (navigator.vibrate) navigator.vibrate(10); onFire(); }, 480);
    });
    el.addEventListener('pointermove', e => { if (Math.abs(e.clientX - x0) + Math.abs(e.clientY - y0) > 10) clearTimeout(lp); });
    for (const ev of ['pointerup', 'pointercancel', 'pointerleave']) el.addEventListener(ev, () => clearTimeout(lp));
    el.addEventListener('contextmenu', e => e.preventDefault());
  }
  function lpConsumed(el) {
    const f = !!el._lpFired; el._lpFired = false; return f;
  }

  const STOP_DOT = { done: 'done', failed: 'failed', notneeded: 'skip' };
  let stopState = null; // last steps + needsRestart, for the restart cancel path

  function renderStopSteps(steps) {
    const list = $('stop-list');
    list.textContent = '';
    for (const s of steps || []) {
      if (s.status === 'notneeded') continue; // show only what ran
      const d = el('div', 'stop-row');
      d.innerHTML = '<i class="stop-dot ' + (STOP_DOT[s.status] || 'skip') + '"></i>' +
        '<span class="lbl">' + esc(s.label || '') + (s.note ? '<small>' + esc(s.note) + '</small>' : '') + '</span>';
      list.appendChild(d);
    }
  }
  function renderStopSheet() {
    if (!stopState) return;
    renderStopSteps(stopState.steps);
    $('stop-restart').hidden = !stopState.needsRestart;
  }

  async function stopSheet(withCancel) {
    openSheet('sheet-stop');
    $('stop-restart').hidden = true;
    stopState = null;
    let cancelStatus = 'notneeded', cancelNote = '';
    if (withCancel) {
      if (chat.sessionId) {
        try { cancelTurn(); cancelStatus = 'done'; }
        catch (e) { cancelStatus = 'failed'; cancelNote = String(e && e.message || e); }
      } else {
        cancelNote = 'no open turn';
      }
    }
    renderStopSteps([{ id: 'cancel', label: 'Turn stopped', status: cancelStatus, note: cancelNote }]);
    const body = { cancelStatus };
    if (cancelNote) body.cancelNote = cancelNote;
    try {
      const r = await api('api/quit', body);
      stopState = { steps: r.steps || [], needsRestart: !!r.needsRestart };
      renderStopSheet();
    } catch (e) {
      stopState = { steps: [
        { id: 'quit', label: 'Emacs answered', status: 'failed', note: String(e && e.message || e) },
        { id: 'usr2', label: 'Emacs unstuck (SIGUSR2)', status: 'failed', note: 'server unreachable' },
      ], needsRestart: false };
      renderStopSheet();
      toast('Stop failed: ' + (e && e.message || 'unknown'), true);
    }
  }

  $('stop-restart').addEventListener('click', async () => {
    const ok = await confirmSheet({ title: 'Restart Emacs?', body: 'Stops the daemon and starts it again; chats and your place come back.', action: 'Restart', danger: true });
    if (!ok) { if (stopState) { openSheet('sheet-stop'); renderStopSheet(); } return; }
    try {
      await api('api/restart-emacs');
      toast('Emacs restarting');
      closeSheetNow();
    } catch (e) { toast('Restart failed: ' + e.message, true); }
  });

  lpBind($('chat-menu'), () => stopSheet(true));
  lpBind($('edit-more'), () => stopSheet(false));
  lpBind($('dash-menu'), () => stopSheet(false));
  $('dash-menu').addEventListener('click', e => {
    if (lpConsumed($('dash-menu'))) return;
    menuRows('Home', [
      { label: 'Appearance', act: () => { apRender(); openSheet('sheet-appearance'); } },
    ]);
  });

  // === m1-ow: Open work (T16) ===
  // Recent file buffers and the daemon's agent-shell sessions from
  // /api/openwork (dl/open-work-json), read-only, folded under Live like
  // Settled. Hidden when the daemon reports none (or lacks the command).
  const OW_LS = 'acp-ow-open', OW_POLL_MS = 15000;
  let owOpen = false;
  try { owOpen = localStorage.getItem(OW_LS) === '1'; } catch (_) {}
  let owData = null, owSig = '', owAt = 0, owInflight = null;

  function loadOpenWork(force) {
    if (owInflight) return owInflight;
    if (!force && Date.now() - owAt < OW_POLL_MS) return Promise.resolve(owData);
    owInflight = api('api/openwork').then(d => {
      owAt = Date.now();
      owData = d && d.ok ? d : null;
      renderOpenWork();
      return owData;
    }).catch(() => { owAt = Date.now(); return owData; }).finally(() => { owInflight = null; });
    return owInflight;
  }

  function owFileRow(f) {
    const r = el('div', 'srow ow-row');
    r.setAttribute('role', 'button');
    r.innerHTML = '<svg class="ow-ico" aria-hidden="true"><use href="#i-doc"/></svg>' +
      '<div class="body"><div class="t">' + esc(f.name || String(f.path || '').split('/').pop()) + '</div>' +
      '<div class="p">' + esc(openedPath(f.dir || '')) + '</div></div>' +
      (f.modified ? '<span class="ow-unsaved">unsaved</span>' : '');
    r.addEventListener('click', () => { if (f.path) openDoc(f.path); });
    return r;
  }

  function owAgentRow(s) {
    const r = el('div', 'srow ow-row');
    r.setAttribute('role', 'button');
    const live = sessions.find(x => x.pid === s.pid);
    const title = String(s.buffer || '').replace(/^\*/, '').replace(/\*$/, '').replace(/^agent:\s*/, '');
    const sub = [s.harness, openedPath(s.dir || '')].filter(Boolean).join(' · ');
    r.innerHTML = '<div class="body"><div class="t">' + esc(live ? sessionName(live) : title) + '</div>' +
      '<div class="p">' + esc(sub) + '</div></div>' +
      (s.busy ? '<span class="dot" aria-label="working"></span>' : '');
    r.addEventListener('click', () => {
      if (live) navigate({ view: 'chat', pid: live.pid });
      else toast('Not a live session');
    });
    return r;
  }

  function renderOpenWork() {
    const sec = $('ow');
    if (!sec) return;
    const files = (owData && Array.isArray(owData.files)) ? owData.files : [];
    const agents = (owData && Array.isArray(owData.sessions)) ? owData.sessions : [];
    const total = files.length + agents.length;
    if (!owData || !total) { sec.hidden = true; return; }
    const sig = JSON.stringify([owOpen, files, agents.map(s => [s.buffer, s.pid, s.busy, s.harness, s.dir])]);
    if (sig === owSig) return;
    owSig = sig;
    sec.hidden = false;
    const fold = $('ow-fold'), list = $('ow-list');
    $('ow-fold-label').textContent = 'Open work · ' + total;
    fold.classList.toggle('open', owOpen);
    fold.setAttribute('aria-expanded', owOpen ? 'true' : 'false');
    list.hidden = !owOpen;
    if (!owOpen) return;
    list.textContent = '';
    if (files.length) {
      list.appendChild(el('div', 'ow-sub', 'Files · ' + files.length));
      for (const f of files) list.appendChild(owFileRow(f));
    }
    if (agents.length) {
      list.appendChild(el('div', 'ow-sub', 'Agents · ' + agents.length));
      for (const s of agents) list.appendChild(owAgentRow(s));
    }
  }

  $('ow-fold').addEventListener('click', () => {
    owOpen = !owOpen;
    try { localStorage.setItem(OW_LS, owOpen ? '1' : '0'); } catch (_) {}
    owSig = '';
    renderOpenWork();
    if (owOpen) loadOpenWork(true);
  });
  // === /m1-ow ===

  // Exposed for tests and debugging.
  window.AcpApp = { chat, handle, finishReplay, sessions: () => sessions, refreshSessions, openDoc, openCapture, openWaiting, navigate, setQuote, openEdit, edit, openCommands, loadOpenWork, openWork: () => owData,
    // Mark up (markup.js) reaches the app through these.
    api, toast, esc, openSheet, closeSheet, closeSheetNow, sessionName, sessionMeta, timeAgo, state, apGet, stopSheet, confirmSheet };
})();
