// Test 6 — Home: every fake session renders a live row, and /api/sessions
// answers warm in under 50 ms.
const c = require('./common');

(async () => {
  const m = c.manifest();
  const b = await c.launch();
  const { page, errs } = await c.openPage(b);
  const fails = [];
  const check = (ok, msg) => { console.log((ok ? 'ok   ' : 'FAIL ') + msg); if (!ok) fails.push(msg); };
  try {
    await c.login(page, m);
    await c.waitForSessions(page, 1);

    // Warm latency: one call, then measure the second (any caches are warm).
    await page.evaluate(() => fetch('api/sessions', { method: 'POST' }));
    const r = await page.evaluate(async () => {
      const t0 = performance.now();
      const res = await fetch('api/sessions', { method: 'POST' });
      const j = await res.json();
      return { ms: performance.now() - t0, sessions: j.sessions };
    });
    const pids = r.sessions.map(s => s.pid);
    console.log('sessions', JSON.stringify(r.sessions.map(s => ({ pid: s.pid, state: s.state, title: (s.sessionTitle || s.bufferName || '').slice(0, 24) }))), 'latencyMs=' + Math.round(r.ms));

    let all = true;
    for (const k of ['long', 'short', 'busy', 'stream']) {
      if (!pids.includes(m.sessions[k].pid)) { console.log('FAIL  missing session ' + k + ' (pid ' + m.sessions[k].pid + ')'); all = false; }
    }
    check(all, 'all fake sessions listed by /api/sessions');

    // Live rows render: match by the title each fixture sets.
    const titles = ['Long test thread', 'Short idle thread', 'Looks busy thread', 'Working thread'];
    // Needs-you shows 3 rows then "+N more"; expand it. Titles carry a project
    // chip after the text, so read the title's own text nodes only.
    await page.evaluate(() => { const m = document.querySelector('#dash-live .needs-more'); if (m) m.click(); });
    await c.sleep(300);
    const found = await page.evaluate(() => {
      const txt = [...document.querySelectorAll('#dash-live .srow .t')]
        .map(e => [...e.childNodes].filter(n => n.nodeType === 3).map(n => n.textContent).join('').trim());
      return txt;
    });
    console.log('row titles', JSON.stringify(found));
    const rowsOk = titles.every(t => found.includes(t));
    check(rowsOk, 'every fake session has a live row');

    check(r.ms < 50, '/api/sessions warm latency < 50ms (got ' + Math.round(r.ms) + 'ms)');
    await c.shot(page, '6-home.png');
    check(errs.length === 0, 'no page errors ' + JSON.stringify(errs));
  } catch (e) {
    console.log('ERR ' + e.message);
    fails.push(e.message);
  } finally {
    await b.close();
  }
  console.log(fails.length ? 'FAILED ' + fails.length : 'ALL OK');
  process.exit(fails.length ? 1 : 0);
})();
