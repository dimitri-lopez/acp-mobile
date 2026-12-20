// Test 8 — Open work (T16, limited): /api/openwork lists file buffers and
// agent sessions from the harness's throwaway Emacs daemon, and Home shows an
// "Open work" fold with the file (unsaved marked); tapping it opens the doc.
// Never reaches the user's daemon: EMACS_SOCKET_NAME points at the harness's.
const c = require('./common');
const { execFileSync } = require('child_process');
const fs = require('fs');
const os = require('os');
const path = require('path');

(async () => {
  const m = c.manifest();
  const b = await c.launch();
  const { page, errs } = await c.openPage(b);
  const fails = [];
  const check = (ok, msg) => { console.log((ok ? 'ok   ' : 'FAIL ') + msg); if (!ok) fails.push(msg); };
  const sock = process.env.EMACS_SOCKET_NAME;
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ow-e2e-'));
  const file = path.join(dir, 'open-work-e2e.org');
  try {
    fs.writeFileSync(file, '#+title: Open work e2e\n* A\nbody\n');
    // Visit it in the throwaway daemon and make an unsaved edit.
    execFileSync('emacsclient', ['-s', sock, '-e',
      `(with-current-buffer (find-file-noselect "${file}") (goto-char (point-max)) (insert "unsaved line\\n") t)`]);
    // The server caches /api/openwork for 5 s; earlier tests' page loads
    // filled it with an empty list, so let it expire before asking.
    await c.sleep(5500);
    await c.login(page, m);
    await c.waitForSessions(page, 1);

    const d = await page.evaluate(() => AcpApp.api('api/openwork'));
    console.log('openwork', JSON.stringify({ ok: d.ok, files: (d.files || []).map(f => [f.name, f.modified]), sessions: (d.sessions || []).length }));
    check(d.ok === true, '/api/openwork ok');
    const f = (d.files || []).find(x => x.name === 'open-work-e2e.org');
    check(!!f, 'file buffer listed');
    check(f && f.modified === true, 'unsaved buffer marked modified');
    check(Array.isArray(d.sessions), 'sessions array present');

    await page.evaluate(() => AcpApp.loadOpenWork(true));
    await page.waitForFunction(() => !document.getElementById('ow').hidden, { timeout: 5000 }).catch(() => {});
    const before = await page.evaluate(() => ({
      hidden: document.getElementById('ow').hidden,
      label: document.getElementById('ow-fold-label').textContent,
      listHidden: document.getElementById('ow-list').hidden,
    }));
    console.log('ow collapsed', JSON.stringify(before));
    check(!before.hidden, 'Open work section visible');
    check(/^Open work · \d+$/.test(before.label), 'fold label has count: ' + before.label);
    check(before.listHidden, 'collapsed by default');

    await page.evaluate(() => document.getElementById('ow-fold').click());
    await c.sleep(400);
    const after = await page.evaluate(() => ({
      listHidden: document.getElementById('ow-list').hidden,
      subs: [...document.querySelectorAll('#ow-list .ow-sub')].map(e => e.textContent),
      row: [...document.querySelectorAll('#ow-list .ow-row')].map(e => e.textContent),
      unsaved: document.querySelectorAll('#ow-list .ow-unsaved').length,
    }));
    console.log('ow open', JSON.stringify({ subs: after.subs, rows: after.row.length, unsaved: after.unsaved }));
    check(!after.listHidden, 'expands on tap');
    check(after.subs.some(s => /^Files · /.test(s)), 'Files group shown');
    check(after.row.some(t => /open-work-e2e\.org/.test(t)), 'file row shown');
    check(after.unsaved >= 1, 'unsaved badge shown');
    await c.shot(page, '8-openwork.png');

    // Rows are role=button like the live session rows (tap = openDoc; the
    // e2e file lives outside docRoots, so /api/doc would 403 here).
    const rowRole = await page.evaluate(() => {
      const r = [...document.querySelectorAll('#ow-list .ow-row')].find(e => /open-work-e2e\.org/.test(e.textContent));
      return r ? r.getAttribute('role') : null;
    });
    check(rowRole === 'button', 'file row is a tappable row');

    check(errs.length === 0, 'no page errors ' + JSON.stringify(errs));
  } catch (e) {
    console.log('ERR ' + e.message);
    fails.push(e.message);
  } finally {
    try { execFileSync('emacsclient', ['-s', sock, '-e', '(progn (let ((b (get-file-buffer "' + file + '"))) (when b (with-current-buffer b (set-buffer-modified-p nil)) (kill-buffer b))))']); } catch (_) {}
    try { fs.rmSync(dir, { recursive: true, force: true }); } catch (_) {}
    await b.close();
  }
  console.log(fails.length ? 'FAILED ' + fails.length : 'ALL OK');
  process.exit(fails.length ? 1 : 0);
})();
