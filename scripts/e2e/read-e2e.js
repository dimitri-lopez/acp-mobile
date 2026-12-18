// Run from ~/.hermes/cache/scratch/jsd (puppeteer-core lives there) against a dev instance:
//   node read-e2e.js $CHROMIUM "$(cat $STATE/link)" $OUTDIR
// Read tab e2e: list, open paper (not focused), scroll ~40%, reload,
// restore (localStorage, then server only), paper⇄card flip, screenshots.
// node read-e2e.js CHROMIUM LINK OUTDIR
const pp = require('puppeteer-core');
const [CH, L, OUT] = process.argv.slice(2);
const sl = ms => new Promise(r => setTimeout(r, ms));
const fails = [];
const check = (ok, msg) => { console.log((ok ? 'ok   ' : 'FAIL ') + msg); if (!ok) fails.push(msg); };
(async () => {
  const b = await pp.launch({ executablePath: CH, args: ['--no-sandbox', '--disable-gpu'], headless: 'new' });
  const p = await b.newPage();
  const errs = [];
  p.on('pageerror', e => errs.push(e.message));
  await p.emulate({ viewport: { width: 412, height: 892, isMobile: true, hasTouch: true, deviceScaleFactor: 1 }, userAgent: 'Mozilla/5.0 (Linux; Android 14) Mobile' });
  await p.goto(L, { waitUntil: 'load' });
  const base = L.split('?')[0];
  const setTheme = async t => p.evaluate(t => { const k = 'acp-appearance'; let o = {}; try { o = JSON.parse(localStorage.getItem(k) || '{}') } catch (_) { } o.theme = t; localStorage.setItem(k, JSON.stringify(o)); document.documentElement.dataset.theme = t; }, t);
  const shot = n => p.screenshot({ path: OUT + '/' + n + '.png' });
  const openRead = async () => {
    await p.goto(base, { waitUntil: 'load' }); await sl(600);
    await p.click('#dock-read');
    await p.waitForSelector('.rd-card', { timeout: 8000 }); await sl(400);
  };
  const openPaper = async key => {
    const ok = await p.evaluate(key => {
      const c = [...document.querySelectorAll('.rd-card')].find(c => c.querySelector('.rd-t').textContent.includes(key));
      if (!c) return false; c.click(); return true;
    }, key);
    await p.waitForFunction(() => document.querySelector('#edit.active .cm-content') && !/Opening/.test(document.getElementById('edit-host').textContent.slice(0, 20)), { timeout: 15000 });
    await sl(1500);
    return ok;
  };
  const topLine = () => p.evaluate(() => {
    const sc = document.querySelector('#edit .cm-scroller'), r = sc.getBoundingClientRect();
    const lines = [...document.querySelectorAll('#edit .cm-line')];
    const l = lines.find(l => { const q = l.getBoundingClientRect(); return q.bottom > r.top + 2; });
    return { text: l ? l.textContent.slice(0, 80) : '', scrollTop: sc.scrollTop, max: sc.scrollHeight - sc.clientHeight, h: r.height };
  });
  const lineVisible = t => p.evaluate(t => {
    const sc = document.querySelector('#edit .cm-scroller'), r = sc.getBoundingClientRect();
    const l = [...document.querySelectorAll('#edit .cm-line')].find(l => l.textContent.slice(0, 80) === t);
    if (!l) return null;
    const q = l.getBoundingClientRect();
    return Math.round(q.top - r.top);
  }, t);

  await setTheme('hermes');
  await p.evaluate(() => { for (const k of Object.keys(localStorage)) if (k.startsWith('acp-readpos:')) localStorage.removeItem(k); });
  await p.goto(base, { waitUntil: 'load' }); await sl(800);
  await shot('hermes-1-home');
  await openRead();
  await shot('hermes-2-read');
  check(await p.evaluate(() => document.querySelectorAll('.rd-card').length) >= 2, 'read list has paper cards');

  // Open the ERA paper: read-only, not focused.
  check(await openPaper('expert-level empirical software'), 'tap card opens paper');
  const ro = await p.evaluate(() => ({ ce: document.querySelector('#edit .cm-content').getAttribute('contenteditable'), focused: document.activeElement && !!document.activeElement.closest('.cm-editor'), pen: !document.getElementById('edit-pen').hidden, flip: document.getElementById('edit-flip').textContent }));
  check(ro.ce === 'false' && !ro.focused, 'paper opens read-only and unfocused ' + JSON.stringify(ro));
  check(ro.pen && ro.flip === 'Card', 'Edit pen and Card flip shown');
  await shot('hermes-3-paper');

  // Scroll to ~40% (a wheel first: positions are saved only after the reader moves).
  await p.mouse.move(200, 400); await p.mouse.wheel({ deltaY: 300 }); await sl(300);
  for (let i = 0; i < 6; i++) { await p.evaluate(() => { const sc = document.querySelector('#edit .cm-scroller'); sc.scrollTop = 0.4 * (sc.scrollHeight - sc.clientHeight); }); await sl(250); }
  await sl(2600);
  const before = await topLine();
  console.log('before', JSON.stringify(before));
  const srv = await p.evaluate(async () => { const st = history.state; const r = await fetch('api/read/position?path=' + encodeURIComponent(st.path)); return r.json(); });
  console.log('server', JSON.stringify(srv));
  check(srv.line > 10 && srv.fraction > 0.25 && srv.fraction < 0.6, 'position saved on the server at ~40% (' + srv.fraction + ', §' + srv.heading + ')');
  await shot('hermes-4-scrolled');

  // Reload with localStorage, then reload without (the other device's case).
  for (const mode of ['localStorage', 'server']) {
    if (mode === 'server') await p.evaluate(() => { for (const k of Object.keys(localStorage)) if (k.startsWith('acp-readpos:')) localStorage.removeItem(k); });
    await openRead();
    await openPaper('expert-level empirical software');
    await sl(1200);
    const off = await lineVisible(before.text);
    const after = await topLine();
    console.log(mode, 'after', JSON.stringify(after), 'offset of saved line', off);
    check(off !== null && Math.abs(off) < after.h, 'restored within one screen from ' + mode + ' (line at ' + off + 'px)');
    const toastT = await p.evaluate(() => !document.getElementById('rd-resume').hidden && document.getElementById('rd-resume-t').textContent);
    check(!!toastT && /^Resume \d+%/.test(toastT), 'resume toast: ' + toastT);
    if (mode === 'server') await shot('hermes-5-restored');
  }

  // Paper ⇄ card.
  await p.click('#edit-flip'); await sl(2500);
  const card = await p.evaluate(() => ({ t: document.getElementById('edit-title').textContent, flip: document.getElementById('edit-flip').textContent, ce: document.querySelector('#edit .cm-content').getAttribute('contenteditable') }));
  check(/^Card:/.test(card.t) && card.flip === 'Paper' && card.ce === 'false', 'flip to card ' + JSON.stringify(card));
  await shot('hermes-6-card');
  await p.click('#edit-flip'); await sl(2500);
  const back = await lineVisible(before.text);
  check(back !== null && /expert-level/.test(await p.$eval('#edit-title', e => e.textContent)), 'flip back to paper keeps the position (line at ' + back + 'px)');
  // Edit pen enables editing.
  await p.click('#edit-pen'); await sl(300);
  check(await p.evaluate(() => document.querySelector('#edit .cm-content').getAttribute('contenteditable') === 'true' && !document.getElementById('edit-save').hidden), 'Edit pen makes the doc editable');

  // Back to the list: progress shows.
  await p.goBack(); await sl(1500);
  const cont = await p.evaluate(() => [...document.querySelectorAll('.rd-h')].map(h => h.textContent));
  check(cont.some(t => /Continue reading/.test(t)), 'list has Continue reading ' + JSON.stringify(cont));
  await shot('hermes-7-read-progress');

  // Pomegranate.
  await setTheme('pomegranate');
  await openRead();
  await shot('pomegranate-2-read');
  await p.evaluate(() => document.querySelector('.rd-card .rd-more').click()); await sl(500);
  await shot('pomegranate-3-menu');
  await p.goBack(); await sl(400);
  await openPaper('expert-level empirical software'); await sl(800);
  await shot('pomegranate-4-paper');
  await p.click('#edit-flip'); await sl(2500);
  await shot('pomegranate-5-card');
  await setTheme('hermes');
  check(!errs.length, 'no page errors ' + JSON.stringify(errs));
  console.log(fails.length ? 'FAILED ' + fails.length : 'ALL OK');
  await b.close();
  process.exit(fails.length ? 1 : 0);
})().catch(e => { console.log('ERR', e.message); process.exit(1); });
