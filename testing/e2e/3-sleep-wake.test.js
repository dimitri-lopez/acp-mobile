// Test 3 — sleep/wake: the scroll position survives a socket loss and the
// wake reconnect. Opens the long chat, scrolls to the middle, hides the page,
// drops the socket, wakes, and asserts the same item is still at the top and
// no smooth/long scroll happened during the restore.
const c = require('./common');
const net = require('net');

const drop = path => new Promise(res => {
  const s = net.connect(path, () => s.write('drop\n'));
  s.on('data', () => s.end());
  s.on('error', () => res());
  s.on('close', () => res());
  setTimeout(res, 1000);
});

const setVis = (page, v) => page.evaluate(v => {
  Object.defineProperty(document, 'visibilityState', { value: v, configurable: true });
  document.dispatchEvent(new Event('visibilitychange'));
}, v);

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

    await c.openChat(page, pid, false);
    await c.loadAllEarlier(page);
    await c.scrollTo(page, 0.5);
    const before = await c.topItem(page);
    console.log('before', JSON.stringify(before));
    check(before.index > 5 && before.index < before.count - 5, 'scrolled to the middle (item ' + before.index + '/' + before.count + ')');

    // Sleep.
    await setVis(page, 'hidden');
    // Socket loss while the phone is asleep.
    await drop(m.sessions.long.ctl);
    await c.sleep(500);

    // Wake: sample scrollTop every 16 ms through the reconnect + replay.
    await setVis(page, 'visible');
    const samples = [];
    const t0 = Date.now();
    while (Date.now() - t0 < 1600) {
      samples.push(await page.evaluate(() => document.getElementById('thread').scrollTop));
      await c.sleep(16);
    }
    await page.waitForFunction(() => !window.AcpApp.chat.replaying, { timeout: 20000 }).catch(() => {});
    await c.sleep(400);

    const after = await c.topItem(page);
    const snap = await c.threadSnap(page);
    let moves = 0;
    for (let i = 1; i < samples.length; i++) if (Math.abs(samples[i] - samples[i - 1]) > 2) moves++;
    console.log('after', JSON.stringify(after), 'atBottom=' + snap.atBottom, 'scrollMoves=' + moves, 'scrollTop=' + snap.st);

    // Compare by model id: a reconnect may render fewer earlier items above it.
    const sameItem = before.iid != null && after.iid != null ? Math.abs(after.iid - before.iid) <= 1
      : before.index >= 0 && after.index >= 0 && Math.abs(after.index - before.index) <= 1;
    check(sameItem && after.text === before.text, 'same item still at top after wake (iid ' + before.iid + ' -> ' + after.iid + ', "' + after.text.slice(0, 30) + '")');
    check(moves <= 2, 'no smooth/long scroll during restore (' + moves + ' scroll moves)');
    await c.shot(page, '3-sleep-wake.png');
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
