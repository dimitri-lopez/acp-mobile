// gestures.js — touch gestures that leave native vertical scrolling alone.
//
// Horizontal swipes use pointer events on elements with touch-action: pan-y,
// so the browser keeps vertical panning and hands us horizontal moves. The
// axis is locked after the first 10px: a vertical start is ignored entirely.
// Pull-down uses touch events because a vertical pan belongs to the browser
// (pointer events would be cancelled as soon as it scrolls).
(function () {
  'use strict';

  const LOCK = 10;
  const EDGE = 24; // px from the right edge where a back swipe starts

  // Elements that scroll horizontally on their own keep their gestures.
  function inHScroller(target, root) {
    for (let el = target; el && el !== root; el = el.parentElement) {
      if (el.scrollWidth > el.clientWidth + 2) {
        const ox = getComputedStyle(el).overflowX;
        if (ox === 'auto' || ox === 'scroll') return true;
      }
    }
    return false;
  }

  // hswipe(el, handlers): handlers.start(event) -> truthy to accept,
  // handlers.move(dx, dy, event), handlers.end(dx, vx, cancelled).
  function hswipe(el, h) {
    let s = null;
    el.addEventListener('pointerdown', e => {
      if (e.pointerType === 'mouse' && e.button !== 0) return;
      if (e.clientX > window.innerWidth - EDGE) return; // right edge belongs to edgeBack
      if (inHScroller(e.target, el)) return;
      if (e.target.closest('input, textarea, select')) return;
      s = { id: e.pointerId, x: e.clientX, y: e.clientY, t: e.timeStamp, axis: null, target: e.target, lx: e.clientX, lt: e.timeStamp, vx: 0 };
    });
    el.addEventListener('pointermove', e => {
      if (!s || e.pointerId !== s.id) return;
      const dx = e.clientX - s.x, dy = e.clientY - s.y;
      if (!s.axis) {
        if (Math.abs(dx) < LOCK && Math.abs(dy) < LOCK) return;
        // Lax: anything flatter than ~48° counts as horizontal.
        if (Math.abs(dx) > Math.abs(dy) * 0.9) {
          if (!h.start(s.target, dx)) { s = null; return; }
          s.axis = 'x';
          try { el.setPointerCapture(s.id); } catch (_) {}
        } else { s = null; return; } // vertical: native scroll wins
      }
      const dt = e.timeStamp - s.lt;
      if (dt > 0) s.vx = (e.clientX - s.lx) / dt;
      s.lx = e.clientX; s.lt = e.timeStamp;
      h.move(dx, dy, e);
    });
    const finish = cancelled => e => {
      if (!s || e.pointerId !== s.id) return;
      if (s.axis === 'x') {
        h.end(e.clientX - s.x, s.vx, cancelled);
        // Swallow the click that follows a horizontal drag.
        const stop = ev => { ev.stopPropagation(); ev.preventDefault(); };
        window.addEventListener('click', stop, { capture: true, once: true });
        setTimeout(() => window.removeEventListener('click', stop, { capture: true }), 50);
      }
      s = null;
    };
    el.addEventListener('pointerup', finish(false));
    el.addEventListener('pointercancel', finish(true));
  }

  // pulldown(scrollEl, indicator, onTrigger): pulling down while scrolled to
  // the top reveals the indicator; releasing past the threshold triggers.
  function pulldown(scrollEl, indicator, onTrigger) {
    const THRESH = 72;
    let y0 = null, x0 = 0, pulling = false, dist = 0;
    scrollEl.addEventListener('touchstart', e => {
      if (e.touches.length !== 1 || scrollEl.scrollTop > 0) { y0 = null; return; }
      y0 = e.touches[0].clientY; x0 = e.touches[0].clientX; pulling = false; dist = 0;
    }, { passive: true });
    scrollEl.addEventListener('touchmove', e => {
      if (y0 === null) return;
      const dy = e.touches[0].clientY - y0, dx = e.touches[0].clientX - x0;
      if (!pulling) {
        if (dy > LOCK && dy > Math.abs(dx) * 1.5 && scrollEl.scrollTop <= 0) pulling = true;
        else if (Math.abs(dy) > LOCK || Math.abs(dx) > LOCK) { y0 = null; return; }
        else return;
      }
      e.preventDefault();
      dist = Math.max(0, dy - LOCK) * 0.5;
      indicator.classList.add('dragging');
      indicator.style.height = Math.min(dist, 110) + 'px';
      indicator.classList.toggle('armed', dist >= THRESH * 0.5 + 10);
    }, { passive: false });
    const end = () => {
      if (pulling) {
        const fire = indicator.classList.contains('armed');
        indicator.classList.remove('dragging', 'armed');
        indicator.style.height = '0px';
        if (fire) onTrigger();
      }
      y0 = null; pulling = false;
    };
    scrollEl.addEventListener('touchend', end);
    scrollEl.addEventListener('touchcancel', end);
  }

  // edgeBack(onBack): swiping inwards from the right edge goes back, like Boox
  // devices. A round arrow follows the finger and arms past THRESH; releasing
  // armed calls onBack(). Taps at the edge still reach the page.
  function edgeBack(onBack) {
    const THRESH = 72;
    const ind = document.createElement('div');
    ind.className = 'edge-back';
    ind.innerHTML = '<svg viewBox="0 0 24 24"><path d="M15 6l-6 6 6 6"/></svg>';
    document.body.appendChild(ind);
    let s = null;
    const reset = () => { ind.classList.remove('dragging', 'armed'); ind.style.transform = ''; s = null; };
    window.addEventListener('touchstart', e => {
      if (e.touches.length !== 1 || document.body.classList.contains('mk-on')) { s = null; return; }
      const t = e.touches[0];
      s = t.clientX > window.innerWidth - EDGE ? { x: t.clientX, y: t.clientY, on: false } : null;
    }, { passive: true, capture: true });
    window.addEventListener('touchmove', e => {
      if (!s) return;
      const t = e.touches[0], dx = s.x - t.clientX, dy = t.clientY - s.y;
      if (!s.on) {
        if (dx > LOCK && dx > Math.abs(dy) * 1.2) { s.on = true; ind.classList.add('dragging'); }
        else if (Math.abs(dy) > LOCK || dx < -LOCK) { s = null; return; }
        else return;
      }
      e.preventDefault(); e.stopPropagation();
      const d = Math.min(dx, 140);
      ind.style.top = (t.clientY - 24) + 'px';
      ind.style.transform = 'translateX(' + (-d * 0.6) + 'px)';
      ind.classList.toggle('armed', dx >= THRESH);
    }, { passive: false, capture: true });
    const end = () => {
      if (s && s.on) { const fire = ind.classList.contains('armed'); reset(); if (fire) onBack(); return; }
      s = null;
    };
    window.addEventListener('touchend', end, { capture: true });
    window.addEventListener('touchcancel', () => reset(), { capture: true });
  }

  window.Gestures = { hswipe, pulldown, edgeBack };
})();
