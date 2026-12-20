// Test 2 — replay end must not yank a user who scrolled up during the replay.
// Opens the long chat, scrolls to the middle, parks it (navigate Home), drops
// the socket (so coming back shows the snapshot and replays), returns, scrolls
// up while the snapshot is on screen, and asserts the replay end does not yank
// back to the bottom.
const c = require('./common');
const net = require('net');

const drop = path => new Promise(res => {
  const s = net.connect(path, () => s.write('drop\n'));
  s.on('data', () => s.end());
  s.on('error', () => res());
  s.on('close', () => res());
  setTimeout(res, 1000);
});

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

    // Park A on Home, then kill the socket so returning replays with a snapshot.
    await page.evaluate(() => window.AcpApp.navigate({ view: 'dash' }, false));
    await c.sleep(250);
    await drop(m.sessions.long.ctl);
    await c.sleep(300);

    // Return: snapshot shows the middle, then the socket reconnects and replays.
    await page.evaluate(pid => window.AcpApp.navigate({ view: 'chat', pid }, false), pid);
    await c.sleep(20);
    // Scroll up while the replay is still running (snapshot is on screen).
    await page.evaluate(() => {
      const t = document.getElementById('thread');
      t.scrollTop = Math.max(0, t.scrollTop - 200);
      t.dispatchEvent(new WheelEvent('wheel', { deltaY: -200 }));
    });
    await page.waitForFunction(() => !window.AcpApp.chat.replaying, { timeout: 20000 });
    await c.sleep(400);

    const after = await c.topItem(page);
    const snap = await c.threadSnap(page);
    console.log('after', JSON.stringify(after), 'atBottom=' + snap.atBottom, 'scrollTop=' + snap.st);
    check(!snap.atBottom, 'replay end does not yank to bottom (scrollTop=' + snap.st + ', height=' + snap.sh + ')');
    await c.shot(page, '2-replay-yank.png');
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
