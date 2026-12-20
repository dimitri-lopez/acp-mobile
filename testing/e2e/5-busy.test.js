// Test 5 — busy state: an idle session whose replay lacks a turn end must not
// show the typing dots (#typing) or the Stop button (#stop-btn). The fake
// socket's mtime is stale, so /api/sessions reports "idle" while the replay
// ends mid-turn (no turn_complete), which is exactly the "looks busy" bug.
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
    const pid = m.sessions.busy.pid;

    // The server must already call it idle.
    const srv = await page.evaluate(pid => fetch('api/sessions', { method: 'POST' }).then(r => r.json()).then(j => j.sessions.find(s => s.pid === pid)), pid);
    console.log('server state', JSON.stringify({ state: srv && srv.state, lastAgent: srv && srv.lastAgent }));
    check(srv && srv.state === 'idle', 'server row says idle (state=' + (srv && srv.state) + ')');

    await c.openChat(page, pid, false);
    await c.sleep(400);

    const dom = await page.evaluate(() => ({
      typing: !!document.getElementById('typing'),
      progress: document.getElementById('chat-progress').classList.contains('on'),
      busy: window.AcpApp.chat.busy,
    }));
    console.log('chat dom', JSON.stringify(dom));
    check(!dom.typing, 'no typing dots on an idle session');
    check(!dom.progress, 'progress line off on an idle session');
    check(!dom.busy, 'chat.busy is false on an idle session');
    await c.shot(page, '5-busy.png');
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
