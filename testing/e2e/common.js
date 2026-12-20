// Shared helpers for the acp-mobile e2e harness. Each test is a standalone
// script that prints ok/FAIL lines and exits non-zero on any FAIL; the tiny
// runner (run.js) aggregates them. No test framework.
const fs = require('fs');
const pp = require('puppeteer-core');

const sleep = ms => new Promise(r => setTimeout(r, ms));

function manifest() {
  const p = process.env.ACP_E2E_MANIFEST;
  if (!p) throw new Error('ACP_E2E_MANIFEST is not set');
  return JSON.parse(fs.readFileSync(p, 'utf8'));
}

async function launch() {
  const exe = process.env.ACP_E2E_CHROMIUM;
  if (!exe) throw new Error('ACP_E2E_CHROMIUM is not set');
  return pp.launch({ executablePath: exe, args: ['--no-sandbox', '--disable-gpu'], headless: 'new' });
}

async function openPage(browser) {
  const page = await browser.newPage();
  const errs = [];
  page.on('pageerror', e => errs.push('pageerror ' + e.message));
  page.on('console', m => {
    if (m.type() !== 'error') return;
    const url = (m.location() && m.location().url) || '';
    // The hermetic instance has an empty Hermes DB; usage/history endpoints
    // answer empty or 404 for the fake sessions. Those network errors are
    // expected noise, not page bugs.
    if (/\/api\/(usage|history)/.test(url)) return;
    errs.push(m.type() + ' ' + m.text().slice(0, 120) + ' @' + url.slice(-80));
  });
  page.on('dialog', d => d.dismiss());
  await page.emulate({
    viewport: { width: 384, height: 783, isMobile: true, hasTouch: true, deviceScaleFactor: 2 },
    userAgent: 'Mozilla/5.0 (Linux; Android 14; SM-A546B) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/148.0 Mobile Safari/537.36 acp-mobile-e2e',
  });
  return { page, errs };
}

async function login(page, m) {
  await page.goto(m.base + '/?authkey=' + m.authkey, { waitUntil: 'load' });
  await page.waitForFunction(() => !!window.AcpApp, { timeout: 20000 });
}

async function waitForSessions(page, min = 1) {
  await page.waitForFunction(n => window.AcpApp.sessions().length >= n, { timeout: 20000 }, min);
}

// Thread scroll metrics: scrollTop/scrollHeight/clientHeight, distance from
// bottom, whether it is pinned within 4px, replaying/busy flags, item count.
const threadSnap = page => page.evaluate(() => {
  const t = document.getElementById('thread');
  if (!t) return null;
  return {
    st: t.scrollTop, sh: t.scrollHeight, ch: t.clientHeight,
    bottom: t.scrollHeight - t.clientHeight - t.scrollTop,
    atBottom: t.scrollHeight - t.clientHeight - t.scrollTop < 4,
    replaying: window.AcpApp.chat.replaying,
    busy: window.AcpApp.chat.busy,
    items: document.querySelectorAll('#thread-inner > .item').length,
  };
});

// The first item whose box overlaps the thread's visible top edge, plus its
// index among all items and a stable text key.
const topItem = page => page.evaluate(() => {
  const t = document.getElementById('thread');
  const items = [...document.querySelectorAll('#thread-inner > .item')];
  const tr = t.getBoundingClientRect();
  for (let i = 0; i < items.length; i++) {
    const r = items[i].getBoundingClientRect();
    if (r.bottom > tr.top + 2 && r.top < tr.bottom - 2) {
      // iid is the model id (stable when fewer earlier items are rendered);
      // index is the DOM position (shifts when they are).
      return { index: i, iid: items[i].dataset.iid != null ? +items[i].dataset.iid : null, count: items.length, text: (items[i].textContent || '').replace(/\s+/g, ' ').trim().slice(0, 60) };
    }
  }
  return { index: -1, count: items.length, text: '' };
});

// Scroll to a fraction of the thread height, as a user (wheel), so the app
// records userScrolled.
async function scrollTo(page, fraction) {
  await page.evaluate(f => {
    const t = document.getElementById('thread');
    t.scrollTop = Math.round((t.scrollHeight - t.clientHeight) * f);
    t.dispatchEvent(new WheelEvent('wheel', { deltaY: -200 }));
  }, fraction);
  await sleep(250);
}

// Open a chat by pid via AcpApp.navigate and wait for its replay to finish.
async function openChat(page, pid, replace) {
  await page.evaluate(([pid, replace]) => window.AcpApp.navigate({ view: 'chat', pid }, replace), [pid, replace]);
  await page.waitForFunction(() => !window.AcpApp.chat.replaying, { timeout: 20000 });
}

// The app renders only the last turn on a cold open; click "Load earlier"
// until the whole history is on screen, so the thread is tall enough to
// scroll. Keep the view pinned where it was (the app scroll-anchors).
async function loadAllEarlier(page) {
  for (let i = 0; i < 40; i++) {
    const clicked = await page.evaluate(() => {
      const b = document.querySelector('#thread-inner .load-more');
      if (!b) return false;
      b.click();
      return true;
    });
    if (!clicked) break;
    await sleep(300);
  }
}

async function shot(page, name) {
  const m = manifest();
  fs.mkdirSync(m.shotsDir, { recursive: true });
  await page.screenshot({ path: require('path').join(m.shotsDir, name) });
}

module.exports = { sleep, manifest, launch, openPage, login, waitForSessions, threadSnap, topItem, scrollTo, openChat, loadAllEarlier, shot };
