// Takes the console screenshots used in the README, from a running server.
// Needs Node 22+ and Google Chrome; downloads nothing.
//   scripts/demo.sh                       (in one terminal; note a token and the port)
//   node scripts/screenshots.mjs http://127.0.0.1:8080 <approver-token> docs/assets
import { spawn } from 'node:child_process';
import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [base, token, out = 'docs/assets'] = process.argv.slice(2);
if (!base || !token) { console.error('usage: node scripts/screenshots.mjs <base-url> <token> [outdir]'); process.exit(2); }
const chrome = process.env.CHROME || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
mkdirSync(out, { recursive: true });
const port = 9400 + Math.floor(Math.random() * 400);
const proc = spawn(chrome, ['--headless=new', `--remote-debugging-port=${port}`, `--user-data-dir=${mkdtempSync(join(tmpdir(), 'ip-shot-'))}`, '--hide-scrollbars', '--force-device-scale-factor=2', 'about:blank'], { stdio: 'ignore' });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
try {
  let target;
  for (let i = 0; i < 50 && !target; i++) { try { target = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === 'page'); } catch { await sleep(200); } }
  const ws = new WebSocket(target.webSocketDebuggerUrl); await new Promise((r) => (ws.onopen = r));
  let n = 0; const waiting = new Map();
  ws.onmessage = (m) => { const d = JSON.parse(m.data); if (d.id && waiting.has(d.id)) { waiting.get(d.id)(d); waiting.delete(d.id); } };
  const send = (method, params = {}) => new Promise((r) => { const id = ++n; waiting.set(id, r); ws.send(JSON.stringify({ id, method, params })); });
  const js = async (expression) => (await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })).result.result.value;
  const shot = async (name) => { const r = await send('Page.captureScreenshot', { format: 'png' }); writeFileSync(join(out, name), Buffer.from(r.result.data, 'base64')); console.log('wrote', join(out, name)); };
  await send('Page.enable');
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 1060, deviceScaleFactor: 2, mobile: false });
  const scheme = process.env.SCHEME || 'light'; // light or dark
  await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: scheme }] });
  await send('Page.navigate', { url: `${base}/console/` }); await sleep(1200);
  await shot(`console-welcome${scheme === 'dark' ? '-dark' : ''}.png`);
  await js(`(() => { const i = document.getElementById('tok'); i.value = ${JSON.stringify(token)}; i.dispatchEvent(new Event('input')); [...document.querySelectorAll('button')].find((b) => b.textContent === 'Sign in').click(); })()`);
  await sleep(1500);
  if (process.env.PAGE) { // PAGE=ops: sign in and capture that page only
    await js(`location.hash = '#/${process.env.PAGE}'`); await sleep(1500);
    await shot(`console-${process.env.PAGE}${scheme === 'dark' ? '-dark' : ''}.png`); 
  } else {
  await js(`(() => { const r = [...document.querySelectorAll('tr, [role=row], li, .row')].find((e) => e.textContent.includes('acme.orders.events')); if (r) r.click(); })()`);
  await sleep(1000);
  await js(`(() => { const d = document.querySelector('[data-hist]'); if (d) d.open = true; })()`);
  await sleep(1200);
  await js('window.scrollTo(0, 0)'); await sleep(300);
  await shot(`console-request${scheme === 'dark' ? '-dark' : ''}.png`);
  }
  ws.close();
} finally { proc.kill(); }
