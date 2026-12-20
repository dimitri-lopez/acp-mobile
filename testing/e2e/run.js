// Tiny test runner: runs every *.test.js in this directory in sequence,
// re-emits their ok/FAIL lines, and exits non-zero if any test failed.
// Env: ACP_E2E_MANIFEST, ACP_E2E_CHROMIUM, ACP_E2E_NODE_PATH (node_modules
// for puppeteer-core). No test framework.
const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');

const dir = __dirname;
const tests = fs.readdirSync(dir).filter(f => f.endsWith('.test.js')).sort();
if (!tests.length) { console.error('no *.test.js files found in ' + dir); process.exit(1); }

const env = { ...process.env };
if (process.env.ACP_E2E_NODE_PATH) env.NODE_PATH = process.env.ACP_E2E_NODE_PATH;

let failed = 0;
const t0 = Date.now();
for (const t of tests) {
  const start = Date.now();
  const r = spawnSync(process.execPath, [path.join(dir, t)], { env, stdio: ['ignore', 'pipe', 'pipe'] });
  const ms = Date.now() - start;
  const out = (r.stdout || '').toString();
  const err = (r.stderr || '').toString();
  const status = r.status === 0 ? 'PASS' : 'FAIL';
  // Emit the test's lines and the === line in one write so piping keeps the order.
  process.stdout.write(out + err + '=== ' + t + '  ' + status + '  (' + ms + ' ms) ===\n');
  if (r.status !== 0) failed++;
}

console.log('\n' + (tests.length - failed) + '/' + tests.length + ' passed' + (failed ? ' — ' + failed + ' FAILED' : '') + '  (total ' + Math.round(Date.now() - t0) + ' ms)');
process.exit(failed ? 1 : 0);
