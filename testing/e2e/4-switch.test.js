// Test 4 — switch A → B → A: a working (streaming) session scrolled to the
// middle comes back to the same item, instantly, with no animated scroll.
// The streaming session keeps producing messages while it is parked on B, so
// returning replays the buffered updates (the yank path on the unfixed code).
const c = require('./common');

(async () => {
  const m = c.manifest();
  const b = await c.launch();
  const { page, errs } = await c.openPage(b);
  const fails = [];
  const check = (ok, msg) => { console.log((ok ? 'ok   ' : 'FAIL ') + msg); if (!ok) fails.push(msg); };
  try {
    await c.login(page, m);
    await c.waitForSessions(page, 2);
    const pidA = m.sessions.stream.pid;
    const pidB = m.sessions.short.pid;

    // Open the streaming session; wait for the replay and a couple of live updates.
    await c.openChat(page, pidA, false);
    await c.sleep(800);
    await c.loadAllEarlier(page);
    await c.scrollTo(page, 0.5);
    const before = await c.topItem(page);
    console.log('before', JSON.stringify(before));
    check(before.index > 3 && before.index < before.count - 3, 'A scrolled to the middle (item ' + before.index + '/' + before.count + ')');

    // Switch to B and let A keep streaming (buffered while parked).
    await page.evaluate(pid => window.AcpApp.navigate({ view: 'chat', pid }, true), pidB);
    await page.waitForFunction(() => !window.AcpApp.chat.replaying, { timeout: 20000 });
    await c.sleep(1200);

    // Switch back to A; time the restore.
    const tb = Date.now();
    await page.evaluate(pid => window.AcpApp.navigate({ view: 'chat', pid }, true), pidA);
    const restoreMs = Date.now() - tb;

    const samples = [];
    const t0 = Date.now();
    while (Date.now() - t0 < 600) {
      samples.push(await page.evaluate(() => document.getElementById('thread').scrollTop));
      await c.sleep(16);
    }
    await c.sleep(300);
    const after = await c.topItem(page);
    const snap = await c.threadSnap(page);
    let moves = 0;
    for (let i = 1; i < samples.length; i++) if (Math.abs(samples[i] - samples[i - 1]) > 2) moves++;
    console.log('after', JSON.stringify(after), 'atBottom=' + snap.atBottom, 'restoreMs=' + restoreMs, 'scrollMoves=' + moves);

    const sameItem = before.index >= 0 && after.index >= 0 && Math.abs(after.index - before.index) <= 1;
    check(sameItem, 'A comes back at the same item (item ' + before.index + ' -> ' + after.index + ')');
    check(restoreMs < 100, 'switch back is instant (<100ms), got ' + restoreMs + 'ms');
    check(moves <= 2, 'no animated scroll on restore (' + moves + ' scroll moves)');
    await c.shot(page, '4-switch.png');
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
