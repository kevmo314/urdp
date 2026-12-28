// End-to-end check: launches Chrome on $DISPLAY viewing a running urdp
// server's own desktop with the latency probe, then reports the probe's
// p50 and fails if no video arrives or latency exceeds a ceiling.
//
//   node scripts/e2e.mjs [url] [seconds] [max-p50-ms]
import { spawn } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [url = 'http://localhost:8000/?probe', secs = '10', maxP50 = '200'] = process.argv.slice(2);
const chromeBin = process.env.CHROME || 'google-chrome';
const profile = mkdtempSync(join(tmpdir(), 'urdp-e2e-'));
const chrome = spawn(chromeBin, ['--kiosk', '--no-first-run', '--no-default-browser-check',
  '--autoplay-policy=no-user-gesture-required',
  `--user-data-dir=${profile}`, '--remote-debugging-port=0', url], { stdio: 'ignore' });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const done = async (code) => {
  chrome.kill();
  await new Promise((r) => chrome.once('exit', r));
  try { rmSync(profile, { recursive: true, force: true, maxRetries: 5 }); } catch { /* best effort */ }
  process.exit(code);
};

let ws;
for (let i = 0; i < 100 && !ws; i++) {
  await sleep(200);
  try {
    const port = parseInt(readFileSync(join(profile, 'DevToolsActivePort'), 'utf8'), 10);
    const page = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === 'page' && t.url.startsWith(url));
    if (page) ws = new WebSocket(page.webSocketDebuggerUrl);
  } catch { /* not up yet */ }
}
if (!ws) { console.error('chrome did not start'); await done(1); }
await new Promise((r) => ws.addEventListener('open', r));
let id = 0;
const pending = new Map();
ws.addEventListener('message', (e) => { const m = JSON.parse(e.data); pending.get(m.id)?.(m); });
const evaluate = (expression) => new Promise((r) => {
  const i = ++id;
  pending.set(i, (m) => r(m.result?.result?.value));
  ws.send(JSON.stringify({ id: i, method: 'Runtime.evaluate', params: { expression, awaitPromise: true, returnByValue: true } }));
});

// Chrome can expose the target before the viewer module has installed its handler.
let started = false;
for (let i = 0; i < 100 && !started; i++) {
  started = await evaluate(`(() => {
    const button = document.getElementById('start');
    if (!button?.onclick || button.disabled) return false;
    button.click();
    return true;
  })()`);
  if (!started) await sleep(100);
}
if (!started) { console.error('viewer Connect button never became ready'); await done(1); }
const p50s = [];
const transport = new URL(url).searchParams.get('transport');
for (let i = 0; i < +secs; i++) {
  await sleep(1000);
  const stats = await evaluate("document.getElementById('stats').textContent");
  console.log(stats?.replace(/\n/g, ' | '));
  const m = /e2e p50 (\d+)ms/.exec(stats ?? '');
  if (transport && /\dfps/.test(stats) && !stats.includes(`/${transport} `)) { console.error(`fell back from transport=${transport}`); await done(1); }
  if (m && (!transport || stats.includes(`/${transport} `))) p50s.push(+m[1]);
}
const width = await evaluate(transport ? "document.querySelector('#display canvas')?.width" : "document.getElementById('video').videoWidth");
if (!width) { console.error('no video decoded'); await done(1); }
if (!p50s.length) { console.error('latency probe produced no samples'); await done(1); }
const median = p50s.sort((a, b) => a - b)[p50s.length >> 1];
console.log(`median e2e p50: ${median}ms (ceiling ${maxP50}ms)`);
await done(median <= +maxP50 ? 0 : 1);
