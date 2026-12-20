// Test 7 — escape-hatch stop sheet (T45): long-pressing ⋯ on Home opens the
// Stop sheet without a turn to cancel, and the app reports each escape step.
// The harness runs a throwaway Emacs daemon (EMACS_SOCKET_NAME), so step 2
// ("Emacs answered") should succeed and step 3 be skipped.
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

    // Run the stop sheet without a turn (Home long-press → no step 1).
    await page.evaluate(() => window.AcpApp.stopSheet(false));

    const res = await page.evaluate(() => {
      const rows = [...document.querySelectorAll('#stop-list .stop-row')].map(r => {
        const dot = r.querySelector('.stop-dot');
        const lbl = r.querySelector('.lbl');
        return { label: (lbl.firstChild.textContent || '').trim(), status: dot.className.replace('stop-dot', '').trim() };
      });
      return {
        open: document.getElementById('sheet-stop').classList.contains('open'),
        rows,
        restart: !document.getElementById('stop-restart').hidden,
      };
    });
    console.log('stop sheet', JSON.stringify(res));

    check(res.open, 'stop sheet is open');
    check(res.rows.length === 3, 'three step rows shown (got ' + res.rows.length + ')');
    check(res.rows[0] && res.rows[0].label === 'Turn stopped' && res.rows[0].status === 'skip', 'step 1 not needed (no turn)');
    check(res.rows[1] && res.rows[1].label === 'Emacs answered' && res.rows[1].status === 'done', 'step 2 done (daemon answered)');
    check(res.rows[2] && res.rows[2].label === 'Emacs unstuck (SIGUSR2)' && res.rows[2].status === 'skip', 'step 3 not needed');
    check(!res.restart, 'no restart offered when the daemon answered');

    await c.shot(page, '7-stop.png');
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
