// Test 1 — open a long chat: lands at the bottom and stays there through
// replay end and late layout. Polls #thread scrollTop/scrollHeight every
// 100 ms and asserts the thread is never more than 4 px from the bottom
// once content first paints.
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
    const pid = m.sessions.long.pid;
    await page.evaluate(pid => { localStorage.removeItem('acp-chat-snap'); window.AcpApp.navigate({ view: 'chat', pid }, false); }, pid);

    const t0 = Date.now();
    let firstPaint = null;
    let maxDev = 0;
    let sawBottom = false;
    let maxItems = 0;
    while (Date.now() - t0 < 5000) {
      const s = await c.threadSnap(page);
      if (s) {
        if (s.items > 0 && firstPaint === null) firstPaint = Date.now() - t0;
        if (firstPaint !== null) { maxDev = Math.max(maxDev, s.bottom); if (s.atBottom) sawBottom = true; }
        maxItems = Math.max(maxItems, s.items);
      }
      await c.sleep(100);
    }
    console.log('firstPaintMs=' + firstPaint + ' maxDevPx=' + maxDev.toFixed(1) + ' sawBottom=' + sawBottom + ' items=' + maxItems);
    check(firstPaint !== null && maxItems >= 1, 'thread painted with content (items=' + maxItems + ')');
    check(maxDev <= 4, 'never more than 4px from bottom after first paint (max ' + maxDev.toFixed(1) + 'px)');
    await c.shot(page, '1-open-chat.png');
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
