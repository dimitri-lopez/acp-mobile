// markup.js — Mark up mode: annotate the app's own UI and send it to an agent.
//
// Pin mode: a tap selects the element under the finger (elementsFromPoint,
// skipping this overlay), outlines it, drops a numbered pin and opens a note
// field; parent/child widen or narrow the selection. Ink mode draws freehand
// strokes. The page underneath stays as it is (the overlay takes every touch,
// so nothing scrolls). Next captures the viewport with pins and ink — through
// the Android app's AgentNative.screenshot bridge when present, else a DOM
// render (vendor/modern-screenshot.js) with pins and ink composited on top —
// and opens the send sheet. Send = POST api/markup: the server saves an .org
// report + JPEG and, if a live session was picked, prompts it with both.
//
// Talks to app.js only through window.AcpApp.
(function () {
  'use strict';

  const A = () => window.AcpApp;
  const $ = id => document.getElementById(id);
  const LAST_TARGET = 'acp-markup-target';
  const STYLE_PROPS = ['font-family', 'font-size', 'font-weight', 'line-height', 'letter-spacing', 'color',
    'background-color', 'background-image', 'border', 'border-radius', 'box-shadow', 'opacity',
    'padding', 'margin', 'gap', 'width', 'height', 'display', 'position'];
  const DEFAULTS = { 'background-image': 'none', 'box-shadow': 'none', opacity: '1', 'letter-spacing': 'normal', gap: 'normal', position: 'static' };
  // Containers too big to be what anyone means by a tap.
  const SKIP_IDS = new Set(['app', 'dash', 'chat', 'reports', 'doc', 'edit']);

  const mk = {
    on: false, mode: 'pin', pins: [], strokes: [], undo: [], active: -1, stroke: null,
    shot: null, shotKind: '', ctxInfo: null, sending: false, rules: null,
  };

  // ------------------------------------------------------------ overlay DOM

  const root = document.createElement('div');
  root.id = 'mk';
  root.className = 'mk';
  root.hidden = true;
  root.innerHTML =
    '<canvas class="mk-ink"></canvas>' +
    '<div class="mk-boxes"></div>' +
    '<div class="mk-pins"></div>' +
    '<div class="mk-hint" id="mk-hint">Tap an element to pin it</div>' +
    '<div class="mk-note" id="mk-note" hidden>' +
      '<div class="mk-note-head"><span class="mk-num" id="mk-note-num">1</span>' +
        '<code class="mk-sel" id="mk-note-sel"></code>' +
        '<button type="button" class="mk-nudge" id="mk-parent" aria-label="Select parent">▲</button>' +
        '<button type="button" class="mk-nudge" id="mk-child" aria-label="Select child">▼</button>' +
        '<button type="button" class="mk-nudge danger" id="mk-del" aria-label="Delete pin">✕</button></div>' +
      '<textarea id="mk-note-text" rows="2" placeholder="What should change here?" enterkeyhint="done" autocapitalize="sentences" spellcheck="true"></textarea>' +
      '<div class="mk-note-foot"><button type="button" class="mk-done" id="mk-note-done">Done</button></div>' +
    '</div>' +
    '<div class="mk-bar" id="mk-bar" role="toolbar" aria-label="Mark up">' +
      '<span class="mk-grip" id="mk-grip" title="Drag to move">⠿</span>' +
      '<button type="button" data-mk="pin" class="on">Pin</button>' +
      '<button type="button" data-mk="ink">Ink</button>' +
      '<button type="button" data-mk="undo">Undo</button>' +
      '<button type="button" data-mk="clear">Clear</button>' +
      '<span class="mk-gap"></span>' +
      '<button type="button" data-mk="cancel">Cancel</button>' +
      '<button type="button" data-mk="next" class="primary">Next</button>' +
    '</div>';
  document.body.appendChild(root);
  // Floating toolbar: drag the grip to move it anywhere (so it never covers
  // what you want to pin); double-tap the grip to dock it back.
  (() => {
    const bar = root.querySelector('#mk-bar'), grip = root.querySelector('#mk-grip');
    let sx = 0, sy = 0, bx = 0, by = 0, drag = false, lastTap = 0;
    const place = (x, y) => {
      const w = bar.offsetWidth, h = bar.offsetHeight;
      x = Math.max(4, Math.min(innerWidth - w - 4, x)); y = Math.max(4, Math.min(innerHeight - h - 4, y));
      bar.classList.add('floating'); bar.style.left = x + 'px'; bar.style.top = y + 'px';
    };
    grip.addEventListener('pointerdown', e => {
      e.preventDefault(); e.stopPropagation();
      const r = bar.getBoundingClientRect();
      sx = e.clientX; sy = e.clientY; bx = r.left; by = r.top; drag = true;
      grip.setPointerCapture(e.pointerId);
    });
    grip.addEventListener('pointermove', e => { if (drag) { e.stopPropagation(); place(bx + e.clientX - sx, by + e.clientY - sy); } });
    grip.addEventListener('pointerup', e => {
      e.stopPropagation(); drag = false;
      const now = Date.now();
      if (Math.abs(e.clientX - sx) < 4 && Math.abs(e.clientY - sy) < 4 && now - lastTap < 350) {
        bar.classList.remove('floating'); bar.style.left = bar.style.top = '';
      }
      lastTap = now;
    });
  })();
  const canvas = root.querySelector('.mk-ink');
  const boxes = root.querySelector('.mk-boxes');
  const pinsEl = root.querySelector('.mk-pins');
  const note = $('mk-note'), noteText = $('mk-note-text');
  const sheet = $('sheet-markup');

  // ------------------------------------------------------------- start/stop

  function start() {
    if (mk.on) return;
    const app = A();
    // Open popups (settings, usage, menus) stay: they can be marked up too.
    if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
    Object.assign(mk, { on: true, mode: 'pin', pins: [], strokes: [], undo: [], active: -1, stroke: null, shot: null, shotKind: '', rules: null });
    root.hidden = false;
    document.body.classList.add('mk-on');
    history.pushState(Object.assign({}, history.state, { markup: 1, sheet: undefined }), '');
    sizeCanvas();
    setMode('pin');
    render();
  }

  function stop() {
    if (!mk.on) return;
    mk.on = false;
    closeNote();
    root.hidden = true;
    root.classList.remove('mk-capturing');
    document.body.classList.remove('mk-on', 'mk-send');
    pinsEl.textContent = '';
    boxes.textContent = '';
    canvas.getContext('2d').clearRect(0, 0, canvas.width, canvas.height);
    mk.pins = []; mk.strokes = []; mk.shot = null;
  }

  // Cancel = leave through history, so Android back and the button agree.
  function cancel() {
    if (history.state && history.state.markup) history.back(); else stop();
  }

  window.addEventListener('popstate', e => {
    if (!mk.on) return;
    const st = e.state || {};
    if (!st.markup) stop();
    else if (!st.sheet && sheet.classList.contains('done')) {
      // Closed the send sheet after a save: the markup is done.
      stop();
      history.replaceState(Object.assign({}, st, { markup: undefined }), '');
    }
  });

  function setMode(m) {
    mk.mode = m;
    root.dataset.mode = m;
    root.querySelectorAll('.mk-bar [data-mk=pin], .mk-bar [data-mk=ink]').forEach(b => b.classList.toggle('on', b.dataset.mk === m));
    $('mk-hint').textContent = m === 'pin' ? 'Tap an element to pin it' : 'Draw with your finger';
    if (m === 'ink') closeNote();
  }

  root.querySelector('.mk-bar').addEventListener('click', e => {
    const b = e.target.closest('button[data-mk]');
    if (!b) return;
    const a = b.dataset.mk;
    if (a === 'pin' || a === 'ink') setMode(a);
    else if (a === 'undo') undo();
    else if (a === 'clear') { if (mk.pins.length || mk.strokes.length) { mk.undo.push({ clear: { pins: mk.pins, strokes: mk.strokes } }); mk.pins = []; mk.strokes = []; closeNote(); render(); } }
    else if (a === 'cancel') cancel();
    else if (a === 'next') next();
  });

  function undo() {
    const u = mk.undo.pop();
    if (!u) return;
    if (u.clear) { mk.pins = u.clear.pins; mk.strokes = u.clear.strokes; }
    else if (u.pin) { const i = mk.pins.indexOf(u.pin); if (i >= 0) mk.pins.splice(i, 1); }
    else if (u.stroke) { const i = mk.strokes.indexOf(u.stroke); if (i >= 0) mk.strokes.splice(i, 1); }
    closeNote();
    render();
  }

  // ------------------------------------------------------- picking elements

  const inOverlay = n => n === root || root.contains(n);

  // The tap stack: elements under the point, innermost first, minus the
  // overlay and page-sized containers.
  function stackAt(x, y) {
    return document.elementsFromPoint(x, y).filter(n => !inOverlay(n) && n !== document.documentElement && n !== document.body &&
      !SKIP_IDS.has(n.id) && !n.classList.contains('bg-art') && !(n.closest && n.closest('.bg-art')) && !n.classList.contains('backdrop'));
  }

  function selectable(n) { return n && n !== document.body && n !== document.documentElement && !SKIP_IDS.has(n.id) && !inOverlay(n); }

  // Pins sit on the element at the tap point, kept as a fraction of its box
  // so they follow it when the layout shifts (keyboard open/close).
  function placePin(x, y) {
    const stack = stackAt(x, y);
    if (!stack.length) { A().toast('Nothing to pin there'); return; }
    // SVG internals (<use>, <path>) are not what anyone means: use the icon's owner.
    let el = stack[0];
    while (el && el.ownerSVGElement) el = el.ownerSVGElement;
    if (el && el.tagName && el.tagName.toLowerCase() === 'svg' && el.parentElement && selectable(el.parentElement)) el = el.parentElement;
    const r = el.getBoundingClientRect();
    const pin = { el, stack, x, y, fx: r.width ? (x - r.left) / r.width : 0.5, fy: r.height ? (y - r.top) / r.height : 0.5, note: '' };
    mk.pins.push(pin);
    mk.undo.push({ pin });
    openNote(mk.pins.length - 1);
    render();
  }

  function nudge(dir) {
    const p = mk.pins[mk.active];
    if (!p) return;
    let el = p.el;
    if (dir < 0) {
      const up = el.parentElement;
      if (!selectable(up)) { A().toast('Widest selection'); return; }
      el = up;
    } else {
      const down = p.stack.find(n => n.parentElement === el) || Array.from(el.children).find(c => { const r = c.getBoundingClientRect(); return r.width && r.height; });
      if (!down) { A().toast('Narrowest selection'); return; }
      el = down;
    }
    p.el = el;
    const r = el.getBoundingClientRect();
    p.fx = r.width ? Math.min(1, Math.max(0, (p.x - r.left) / r.width)) : 0.5;
    p.fy = r.height ? Math.min(1, Math.max(0, (p.y - r.top) / r.height)) : 0.5;
    $('mk-note-sel').textContent = shortSel(el);
    render();
  }

  // --------------------------------------------------------------- note card

  function openNote(i) {
    mk.active = i;
    const p = mk.pins[i];
    $('mk-note-num').textContent = String(i + 1);
    $('mk-note-sel').textContent = shortSel(p.el);
    noteText.value = p.note;
    note.hidden = false;
    root.classList.add('mk-editing');
    setTimeout(() => noteText.focus(), 30);
  }
  function closeNote() {
    if (mk.active >= 0 && mk.pins[mk.active]) mk.pins[mk.active].note = noteText.value.trim();
    mk.active = -1;
    note.hidden = true;
    root.classList.remove('mk-editing');
    if (document.activeElement === noteText) noteText.blur();
    render();
  }
  noteText.addEventListener('input', () => { if (mk.pins[mk.active]) mk.pins[mk.active].note = noteText.value; });
  noteText.addEventListener('keydown', e => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); closeNote(); } });
  $('mk-note-done').addEventListener('click', closeNote);
  $('mk-parent').addEventListener('click', () => nudge(-1));
  $('mk-child').addEventListener('click', () => nudge(1));
  $('mk-del').addEventListener('click', () => {
    const p = mk.pins[mk.active];
    mk.active = -1;
    if (p) mk.pins.splice(mk.pins.indexOf(p), 1);
    closeNote();
  });

  // ------------------------------------------------------------ pointer input

  // The overlay itself catches touches; the bar, note card and pins are its
  // children and handle their own clicks.
  root.addEventListener('pointerdown', e => {
    if (!mk.on || e.target.closest('.mk-bar, .mk-note, .mk-pin')) return;
    if (e.pointerType === 'mouse' && e.button !== 0) return;
    e.preventDefault();
    if (mk.mode === 'ink') {
      root.setPointerCapture(e.pointerId);
      mk.stroke = { id: e.pointerId, pts: [[e.clientX, e.clientY, e.pressure || 0.5]] };
      drawInk();
    } else {
      mk.tap = { id: e.pointerId, x: e.clientX, y: e.clientY };
    }
  });
  root.addEventListener('pointermove', e => {
    if (!mk.stroke || e.pointerId !== mk.stroke.id) return;
    const evs = e.getCoalescedEvents ? e.getCoalescedEvents() : [e];
    for (const c of (evs.length ? evs : [e])) mk.stroke.pts.push([c.clientX, c.clientY, c.pressure || 0.5]);
    drawInk();
  });
  const endStroke = e => {
    if (mk.stroke && e.pointerId === mk.stroke.id) {
      const s = mk.stroke;
      mk.stroke = null;
      if (s.pts.length > 1 || e.type === 'pointerup') { mk.strokes.push(s); mk.undo.push({ stroke: s }); }
      drawInk();
      return;
    }
    if (mk.tap && e.pointerId === mk.tap.id && e.type === 'pointerup') {
      const t = mk.tap;
      mk.tap = null;
      if (Math.hypot(e.clientX - t.x, e.clientY - t.y) > 12) return;
      if (mk.active >= 0) { closeNote(); return; } // first tap outside just closes the note
      placePin(t.x, t.y);
    }
  };
  root.addEventListener('pointerup', endStroke);
  root.addEventListener('pointercancel', endStroke);
  root.addEventListener('wheel', e => e.preventDefault(), { passive: false });
  root.addEventListener('touchmove', e => { if (!e.target.closest('.mk-note textarea')) e.preventDefault(); }, { passive: false });
  pinsEl.addEventListener('click', e => {
    const b = e.target.closest('.mk-pin');
    if (b) { if (mk.active >= 0) closeNote(); openNote(+b.dataset.i); }
  });

  // ------------------------------------------------------------------ render

  function pinPos(p) {
    if (!p.el.isConnected) return { x: p.x, y: p.y, r: null };
    const r = p.el.getBoundingClientRect();
    return { x: r.left + p.fx * r.width, y: r.top + p.fy * r.height, r };
  }

  function render() {
    boxes.textContent = '';
    pinsEl.textContent = '';
    mk.pins.forEach((p, i) => {
      const pos = pinPos(p);
      if (pos.r) {
        const b = document.createElement('div');
        b.className = 'mk-box' + (i === mk.active ? ' active' : '');
        Object.assign(b.style, { left: pos.r.left + 'px', top: pos.r.top + 'px', width: pos.r.width + 'px', height: pos.r.height + 'px' });
        boxes.appendChild(b);
      }
      const n = document.createElement('button');
      n.type = 'button';
      n.className = 'mk-pin' + (i === mk.active ? ' active' : '') + (p.note ? ' noted' : '');
      n.dataset.i = i;
      n.textContent = String(i + 1);
      n.style.left = pos.x + 'px';
      n.style.top = pos.y + 'px';
      pinsEl.appendChild(n);
    });
    $('mk-hint').hidden = mk.pins.length > 0 || mk.strokes.length > 0;
    root.querySelector('[data-mk=undo]').disabled = !mk.undo.length;
    drawInk();
  }

  function sizeCanvas() {
    const dpr = window.devicePixelRatio || 1;
    canvas.width = Math.round(innerWidth * dpr);
    canvas.height = Math.round(innerHeight * dpr);
    canvas.style.width = innerWidth + 'px';
    canvas.style.height = innerHeight + 'px';
  }

  function inkColor() { return getComputedStyle(root).getPropertyValue('--mk-ink').trim() || '#F26B3A'; }

  // Strokes: width follows pressure when the device reports it.
  function paintStrokes(ctx, k, list) {
    ctx.save();
    ctx.scale(k, k);
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    ctx.strokeStyle = inkColor();
    for (const s of list) {
      const pts = s.pts;
      if (pts.length === 1) {
        ctx.fillStyle = ctx.strokeStyle;
        ctx.beginPath(); ctx.arc(pts[0][0], pts[0][1], 2.5, 0, Math.PI * 2); ctx.fill();
        continue;
      }
      for (let i = 1; i < pts.length; i++) {
        const [x0, y0, p0] = pts[i - 1], [x1, y1, p1] = pts[i];
        ctx.lineWidth = 1.6 + 3.2 * ((p0 + p1) / 2);
        ctx.beginPath(); ctx.moveTo(x0, y0); ctx.lineTo(x1, y1); ctx.stroke();
      }
    }
    ctx.restore();
  }

  function drawInk() {
    const ctx = canvas.getContext('2d');
    ctx.clearRect(0, 0, canvas.width, canvas.height);
    paintStrokes(ctx, canvas.width / innerWidth, mk.stroke ? mk.strokes.concat([mk.stroke]) : mk.strokes);
  }

  window.addEventListener('resize', () => { if (mk.on) { sizeCanvas(); render(); } });

  // ------------------------------------------------------------ element facts

  const IMPLICIT_ROLE = { a: 'link', button: 'button', h1: 'heading', h2: 'heading', h3: 'heading', h4: 'heading', h5: 'heading', h6: 'heading',
    textarea: 'textbox', select: 'combobox', nav: 'navigation', main: 'main', header: 'banner', footer: 'contentinfo', ul: 'list', ol: 'list', li: 'listitem',
    img: 'img', section: 'region', dialog: 'dialog', form: 'form', article: 'article' };
  function roleOf(el) {
    const r = el.getAttribute('role');
    if (r) return r;
    const t = el.tagName.toLowerCase();
    if (t === 'input') return ({ checkbox: 'checkbox', radio: 'radio', range: 'slider', search: 'searchbox', button: 'button', submit: 'button' })[el.type] || 'textbox';
    return IMPLICIT_ROLE[t] || '';
  }

  const cssId = s => (window.CSS && CSS.escape ? CSS.escape(s) : s.replace(/[^\w-]/g, '\\$&'));
  // Transient state classes would make a selector that stops matching.
  const STATE_CLASS = /^(active|open|on|show|hidden|dragging|armed|collapsed|dirty|busy|unread|mk-.*)$/;

  function segment(el) {
    const tag = el.tagName.toLowerCase();
    if (el.id && document.querySelectorAll('#' + cssId(el.id)).length === 1) return { s: '#' + cssId(el.id), done: true };
    const cls = Array.from(el.classList).filter(c => !STATE_CLASS.test(c)).slice(0, 3);
    let s = tag + cls.map(c => '.' + cssId(c)).join('');
    const par = el.parentElement;
    if (par) {
      const same = Array.from(par.children).filter(c => c.tagName === el.tagName && cls.every(k => c.classList.contains(k)));
      if (same.length > 1) s += ':nth-child(' + (Array.from(par.children).indexOf(el) + 1) + ')';
    }
    return { s, done: false };
  }

  // A CSS selector path up to the nearest unique id, at most 6 segments.
  function cssPath(el) {
    const parts = [];
    for (let n = el; n && n.nodeType === 1 && n !== document.body && n !== document.documentElement; n = n.parentElement) {
      const seg = segment(n);
      parts.unshift(seg.s);
      if (seg.done || parts.length >= 6) break;
    }
    return parts.join(' > ');
  }
  function shortSel(el) {
    const p = cssPath(el).split(' > ');
    return p.length > 2 ? '… > ' + p.slice(-2).join(' > ') : p.join(' > ');
  }

  function visibleText(el) {
    const t = el.tagName.toLowerCase();
    if (t === 'input' || t === 'textarea') return el.getAttribute('aria-label') || el.placeholder || '';
    const s = (el.innerText || el.textContent || el.getAttribute('aria-label') || '').replace(/\s+/g, ' ').trim();
    return s.length > 200 ? s.slice(0, 199) + '…' : s;
  }

  function stylesOf(el) {
    const cs = getComputedStyle(el), out = {};
    for (const k of STYLE_PROPS) {
      let v = cs.getPropertyValue(k);
      if (k === 'border') {
        const w = cs.borderTopWidth;
        v = w === '0px' ? '' : w + ' ' + cs.borderTopStyle + ' ' + cs.borderTopColor;
      }
      if (!v || DEFAULTS[k] === v) continue;
      out[k] = v.length > 240 ? v.slice(0, 239) + '…' : v;
    }
    return out;
  }

  // Style rules flattened out of @media/@supports/@layer, once per session.
  function allRules() {
    if (mk.rules) return mk.rules;
    const out = [];
    const walk = list => {
      for (const r of list) {
        if (r.selectorText !== undefined && r.style) out.push(r);
        else if (r.cssRules) { if (r.media && !matchMedia(r.media.mediaText).matches) continue; walk(r.cssRules); }
      }
    };
    for (const sh of document.styleSheets) { try { walk(sh.cssRules); } catch (_) { /* cross-origin */ } }
    return (mk.rules = out);
  }

  // Custom properties (theme tokens) used by the rules that style el (and,
  // for inherited text styles, its nearest ancestors).
  function varsOf(el) {
    const found = new Set();
    const scan = (node, inheritedOnly) => {
      const texts = [node.getAttribute('style') || ''];
      for (const r of allRules()) {
        let ok = false;
        try { ok = node.matches(r.selectorText); } catch (_) {}
        if (ok) texts.push(inheritedOnly ? inheritedDecls(r.style) : r.style.cssText);
      }
      for (const t of texts) for (const m of t.matchAll(/var\(\s*(--[\w-]+)/g)) found.add(m[1]);
    };
    scan(el, false);
    for (let n = el.parentElement, i = 0; n && i < 2 && n !== document.body; n = n.parentElement, i++) scan(n, true);
    return Array.from(found).slice(0, 40);
  }
  function inheritedDecls(st) {
    let t = '';
    for (let i = 0; i < st.length; i++) {
      const k = st[i];
      if (/^(font|color|line-height|letter-spacing)/.test(k)) t += k + ':' + st.getPropertyValue(k) + ';';
    }
    return t;
  }

  function rectOf(r) { return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) }; }

  function pinReport(p) {
    const el = p.el;
    return {
      note: (p.note || '').trim(), selector: cssPath(el), tag: el.tagName.toLowerCase(), role: roleOf(el),
      text: visibleText(el), rect: rectOf(el.getBoundingClientRect()), at: { x: Math.round(p.x), y: Math.round(p.y), w: 0, h: 0 },
      styles: stylesOf(el), vars: varsOf(el),
    };
  }

  // Ink: bounding box, and the elements the stroke passes over.
  function strokeReport(s) {
    let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
    for (const [x, y] of s.pts) { x0 = Math.min(x0, x); y0 = Math.min(y0, y); x1 = Math.max(x1, x); y1 = Math.max(y1, y); }
    // Sample the stroke; climb from tiny/inline hits to the block they sit
    // in, then keep only the outermost of the elements hit.
    const hit = [], step = Math.max(1, Math.floor(s.pts.length / 24));
    for (let i = 0; i < s.pts.length; i += step) {
      let el = stackAt(s.pts[i][0], s.pts[i][1])[0];
      while (el && el.ownerSVGElement) el = el.ownerSVGElement;
      while (el && !el.id && selectable(el.parentElement)) {
        const r = el.getBoundingClientRect(), d = getComputedStyle(el).display;
        if (r.width * r.height >= 48 * 32 && d !== 'inline' && d !== 'contents') break;
        el = el.parentElement;
      }
      if (el && !hit.includes(el)) hit.push(el);
    }
    const covers = hit.filter(e => !hit.some(o => o !== e && o.contains(e))).slice(0, 6).map(cssPath);
    return { bbox: { x: Math.round(x0), y: Math.round(y0), w: Math.round(x1 - x0), h: Math.round(y1 - y0) }, covers };
  }

  function appContext() {
    const app = A() || {};
    const st = history.state || {};
    const view = (app.state && app.state.view) || st.view || 'dash';
    const active = document.querySelector('.view.active');
    const h1 = active && active.querySelector('header h1');
    let native = '';
    try { native = window.AgentNative && AgentNative.version ? AgentNative.version() : ''; } catch (_) {}
    const ua = navigator.userAgent;
    const shell = native ? 'Android app ' + native : /AgentAndroid/.test(ua) ? 'Android app (no bridge)' : /Android/.test(ua) ? 'Android browser' : 'browser';
    const clean = Object.assign({}, st); delete clean.markup; delete clean.sheet;
    return {
      view, viewName: (h1 && h1.textContent.trim()) || document.title || view,
      theme: document.documentElement.dataset.theme || 'hermes',
      viewportW: innerWidth, viewportH: innerHeight, dpr: Math.round((window.devicePixelRatio || 1) * 1000) / 1000,
      url: location.pathname + location.search + (Object.keys(clean).length ? ' ' + JSON.stringify(clean) : ''),
      app: 'acp-mobile web · ' + shell + (window.ACP_BUILD ? ' · ' + window.ACP_BUILD : '') + (window.ACP_EDITOR_V ? ' · editor ' + window.ACP_EDITOR_V : ''),
    };
  }

  // ------------------------------------------------------------------ capture

  const frame = () => new Promise(r => requestAnimationFrame(() => r()));
  const sleep = ms => new Promise(r => setTimeout(r, ms));

  // Wait for the on-screen keyboard to go away so the capture shows the
  // layout the pins were placed on.
  async function keyboardClosed() {
    for (let i = 0; i < 12 && getComputedStyle(document.documentElement).getPropertyValue('--kb-open').trim() === '1'; i++) await sleep(60);
  }

  let shotSeq = 0;
  const shotWaits = new Map();
  window.__agentShot = (id, data, err) => {
    const w = shotWaits.get(id);
    if (!w) return;
    shotWaits.delete(id);
    if (data) w.ok(data); else w.fail(new Error(err || 'screenshot failed'));
  };
  function nativeShot() {
    return new Promise((ok, fail) => {
      const id = 'mk' + (++shotSeq);
      shotWaits.set(id, { ok, fail });
      setTimeout(() => { if (shotWaits.delete(id)) fail(new Error('screenshot timed out')); }, 6000);
      try { AgentNative.screenshot(id); } catch (e) { shotWaits.delete(id); fail(e); }
    });
  }

  let libP = null;
  function loadLib() {
    if (window.modernScreenshot) return Promise.resolve(window.modernScreenshot);
    return libP || (libP = new Promise((ok, fail) => {
      const s = document.createElement('script');
      s.src = 'static/vendor/modern-screenshot.js';
      s.onload = () => window.modernScreenshot ? ok(window.modernScreenshot) : fail(new Error('screenshot library missing'));
      s.onerror = () => { libP = null; fail(new Error('could not load the screenshot library')); };
      document.head.appendChild(s);
    }));
  }

  function outW() { return Math.min(1080, Math.round(innerWidth * Math.min(window.devicePixelRatio || 1, 3))); }

  // Pins and boxes drawn into a canvas, for the DOM-render path (the native
  // path photographs them on screen).
  function compositeMarks(ctx, k) {
    const css = getComputedStyle(root);
    const accent = css.getPropertyValue('--mk-pin').trim() || '#F26B3A';
    const onAccent = css.getPropertyValue('--mk-on-pin').trim() || '#fff';
    ctx.save();
    ctx.scale(k, k);
    mk.pins.forEach(p => {
      const pos = pinPos(p);
      if (pos.r) { ctx.strokeStyle = accent; ctx.lineWidth = 1.5; ctx.setLineDash([4, 3]); ctx.strokeRect(pos.r.left, pos.r.top, pos.r.width, pos.r.height); ctx.setLineDash([]); }
    });
    ctx.restore();
    paintStrokes(ctx, k, mk.strokes);
    ctx.save();
    ctx.scale(k, k);
    mk.pins.forEach((p, i) => {
      const pos = pinPos(p);
      ctx.fillStyle = accent;
      ctx.beginPath(); ctx.arc(pos.x, pos.y, 11, 0, Math.PI * 2); ctx.fill();
      ctx.strokeStyle = onAccent; ctx.lineWidth = 2; ctx.stroke();
      ctx.fillStyle = onAccent;
      ctx.font = '700 12px ' + (getComputedStyle(document.body).fontFamily || 'sans-serif');
      ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
      ctx.fillText(String(i + 1), pos.x, pos.y + 0.5);
    });
    ctx.restore();
  }

  async function domShot() {
    const lib = await loadLib();
    const w = outW(), k = w / innerWidth;
    const bg = getComputedStyle(document.documentElement).getPropertyValue('--bg').trim() || '#000';
    const shot = await lib.domToCanvas(document.body, {
      width: innerWidth, height: innerHeight, scale: k, backgroundColor: bg,
      filter: n => !(n.nodeType === 1 && (n.id === 'mk' || n.id === 'toast' || (n.classList && n.classList.contains('edge-back')))),
      timeout: 8000,
    });
    const c = document.createElement('canvas');
    c.width = w; c.height = Math.round(innerHeight * k);
    const ctx = c.getContext('2d');
    ctx.fillStyle = bg; ctx.fillRect(0, 0, c.width, c.height);
    ctx.drawImage(shot, 0, 0, c.width, c.height);
    compositeMarks(ctx, k);
    return c.toDataURL('image/jpeg', 0.8).replace(/^data:image\/jpeg;base64,/, '');
  }

  async function capture() {
    root.classList.add('mk-capturing');
    await frame(); await frame(); await sleep(60);
    try {
      if (window.AgentNative && AgentNative.screenshot) {
        try { mk.shot = await nativeShot(); mk.shotKind = 'native'; return; } catch (e) { console.warn('native screenshot:', e); }
      }
      try { mk.shot = await domShot(); mk.shotKind = 'dom'; } catch (e) {
        console.warn('dom screenshot:', e);
        mk.shot = null; mk.shotKind = 'none';
        A().toast('Screenshot failed: ' + e.message, true);
      }
    } finally {
      root.classList.remove('mk-capturing');
    }
  }

  async function next() {
    if (mk.active >= 0) closeNote();
    if (!mk.pins.length && !mk.strokes.length) { A().toast('Pin an element or draw first'); return; }
    const btn = root.querySelector('[data-mk=next]');
    btn.disabled = true;
    try {
      await keyboardClosed();
      mk.ctxInfo = appContext();
      mk.report = { pins: mk.pins.map(pinReport), ink: mk.strokes.map(strokeReport) };
      await capture();
      openSend();
    } finally {
      btn.disabled = false;
    }
  }

  // --------------------------------------------------------------- send sheet

  function hermesish(s) { return /hermes/i.test((s.bufferName || '') + ' ' + (s.title || '')); }

  function targets() {
    const list = (A().sessions() || []).filter(s => s.sessionId || s.bufferName);
    return list.slice().sort((a, b) => (hermesish(b) - hermesish(a)) || ((b.lastActivity || 0) - (a.lastActivity || 0)));
  }

  function defaultTarget(list) {
    const last = +localStorage.getItem(LAST_TARGET) || 0;
    if (last === -1) return 0;
    if (last && list.some(s => s.pid === last)) return last;
    const h = list.filter(hermesish).sort((a, b) => (b.lastActivity || 0) - (a.lastActivity || 0))[0];
    return h ? h.pid : 0;
  }

  function renderTargets(sel) {
    const app = A(), esc = app.esc;
    const list = targets();
    const box = $('mks-targets');
    box.textContent = '';
    const row = (pid, label, sub) => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'row mks-target' + (pid === sel ? ' on' : '');
      b.dataset.pid = pid;
      b.innerHTML = '<span class="ico">' + (pid === sel ? '●' : '○') + '</span><span class="lbl">' + esc(label) + (sub ? '<small>' + esc(sub) + '</small>' : '') + '</span>';
      box.appendChild(b);
    };
    for (const s of list) row(s.pid, app.sessionName(s), [app.sessionMeta(s), s.state, s.lastActivity ? app.timeAgo(s.lastActivity * 1000) : ''].filter(Boolean).join(' · '));
    row(0, 'Save only', 'report goes to Reports, no agent');
    mk.target = sel;
  }
  $('mks-targets').addEventListener('click', e => {
    const b = e.target.closest('.mks-target');
    if (b) renderTargets(+b.dataset.pid);
  });

  function renderPinList() {
    const box = $('mks-pins');
    box.textContent = '';
    mk.report.pins.forEach((p, i) => {
      const d = document.createElement('div');
      d.className = 'mks-pin';
      d.innerHTML = '<span class="mk-num">' + (i + 1) + '</span><div class="mks-pin-body"><code></code><textarea rows="1" placeholder="Note for pin ' + (i + 1) + '"></textarea></div>';
      d.querySelector('code').textContent = p.selector + (p.text ? ' · “' + p.text.slice(0, 40) + '”' : '');
      const ta = d.querySelector('textarea');
      ta.value = p.note;
      const fit = () => { ta.style.height = 'auto'; ta.style.height = Math.min(ta.scrollHeight, 120) + 'px'; };
      ta.addEventListener('input', () => { p.note = ta.value; mk.pins[i].note = ta.value; fit(); });
      box.appendChild(d);
      requestAnimationFrame(fit);
    });
    if (mk.report.ink.length) {
      const d = document.createElement('div');
      d.className = 'mks-ink';
      d.textContent = mk.report.ink.length + ' ink stroke' + (mk.report.ink.length === 1 ? '' : 's');
      box.appendChild(d);
    }
  }

  function openSend() {
    const app = A();
    $('mks-title').textContent = 'Send markup · ' + mk.report.pins.length + ' pin' + (mk.report.pins.length === 1 ? '' : 's');
    $('mks-sub').textContent = mk.ctxInfo.viewName + ' · ' + mk.ctxInfo.theme + ' · ' + mk.ctxInfo.viewportW + '×' + mk.ctxInfo.viewportH;
    const img = $('mks-thumb');
    img.hidden = !mk.shot;
    if (mk.shot) img.src = 'data:image/jpeg;base64,' + mk.shot;
    $('mks-shotkind').textContent = mk.shotKind === 'native' ? 'screenshot · app' : mk.shotKind === 'dom' ? 'screenshot · rendered' : 'no screenshot';
    $('mks-result').hidden = true;
    $('mks-send').disabled = false;
    $('mks-send').hidden = false;
    $('mks-open').hidden = true;
    renderPinList();
    renderTargets(defaultTarget(targets()));
    sheet.classList.remove('done');
    document.body.classList.add('mk-send');
    app.openSheet('sheet-markup');
    // Refresh the live list in the background.
    app.refreshSessions().then(() => { if (!mk.sending && sheet.classList.contains('open') && !sheet.classList.contains('done')) renderTargets(mk.target && targets().some(s => s.pid === mk.target) ? mk.target : defaultTarget(targets())); });
  }

  async function send() {
    if (mk.sending) return;
    const app = A();
    mk.sending = true;
    const btn = $('mks-send');
    btn.disabled = true;
    btn.textContent = mk.target ? 'Sending…' : 'Saving…';
    const body = Object.assign({}, mk.ctxInfo, {
      image: mk.shot || '', capture: mk.shotKind, note: $('mks-note').value.trim(),
      pins: mk.report.pins.map(p => Object.assign({}, p, { note: (p.note || '').trim() })),
      ink: mk.report.ink, pid: mk.target || 0,
    });
    try {
      const r = await app.api('api/markup', body);
      localStorage.setItem(LAST_TARGET, String(mk.target || -1));
      const res = $('mks-result');
      res.hidden = false;
      res.classList.toggle('err', !!r.sendError);
      const where = (r.path || '').replace(/^\/home\/[^/]+/, '~');
      res.textContent = (r.sent ? 'Sent to ' + r.sent + ' · saved' : r.sendError ? 'Saved, but not sent: ' + r.sendError : 'Saved') + '\n' + where;
      mk.savedPath = r.path;
      sheet.classList.add('done');
      btn.hidden = true;
      $('mks-open').hidden = false;
      $('mks-note').value = '';
      if (r.sendError) app.toast('Not sent: ' + r.sendError, true);
    } catch (e) {
      app.toast('Markup failed: ' + e.message, true);
      btn.disabled = false;
    } finally {
      mk.sending = false;
      btn.textContent = 'Send';
    }
  }
  $('mks-send').addEventListener('click', send);

  // Leaving after a save: drop the overlay and its history entries.
  function finish(openPath) {
    const app = A();
    app.closeSheetNow();
    stop();
    if (history.state && history.state.markup) history.replaceState(Object.assign({}, history.state, { markup: undefined }), '');
    if (openPath) app.openDoc(openPath);
  }
  $('mks-open').addEventListener('click', () => finish(mk.savedPath));
  $('mks-back').addEventListener('click', () => { if (sheet.classList.contains('done')) finish(); else { document.body.classList.remove('mk-send'); A().closeSheet(); } });

  // --------------------------------------------------------- entry points

  // Long-press on any view header starts Mark up. The click that ends the
  // press (on the header button under the finger) is swallowed.
  let lp = null, lpFired = 0;
  document.addEventListener('pointerdown', e => {
    if (mk.on || !e.isPrimary) return;
    const bar = e.target.closest && e.target.closest('.view > header.bar');
    if (!bar) return;
    // Header buttons with their own long-press (⋯ → Stop sheet) keep it.
    if (e.target.closest('[data-longpress]')) return;
    const x = e.clientX, y = e.clientY;
    lp = { x, y, t: setTimeout(() => {
      lp = null;
      lpFired = Date.now();
      if (navigator.vibrate) try { navigator.vibrate(12); } catch (_) {}
      start();
    }, 650) };
  }, true);
  const lpCancel = e => { if (lp && (e.type !== 'pointermove' || Math.hypot(e.clientX - lp.x, e.clientY - lp.y) > 10)) { clearTimeout(lp.t); lp = null; } };
  document.addEventListener('pointermove', lpCancel, true);
  document.addEventListener('pointerup', e => { lpCancel(e); if (lpFired) lpFired = Date.now(); }, true);
  document.addEventListener('pointercancel', lpCancel, true);
  window.addEventListener('click', e => {
    if (lpFired && Date.now() - lpFired < 500 && !inOverlay(e.target)) { e.stopPropagation(); e.preventDefault(); }
    lpFired = 0;
  }, true);
  document.addEventListener('contextmenu', e => { if (mk.on || (e.target.closest && e.target.closest('.view > header.bar'))) e.preventDefault(); });

  // Optional floating pen button (Appearance → Mark up button).
  const fab = document.createElement('button');
  fab.type = 'button';
  fab.className = 'mk-fab';
  fab.setAttribute('aria-label', 'Mark up this screen');
  fab.innerHTML = '<svg viewBox="0 0 24 24"><use href="#i-markup"/></svg>';
  fab.addEventListener('click', start);
  document.body.appendChild(fab);
  function setFab(on) { fab.hidden = !on; }
  setFab(!!(A() && A().apGet && A().apGet().pen === 'on'));

  window.AcpMarkup = { start, stop, setFab, state: mk, cssPath, varsOf };
})();
