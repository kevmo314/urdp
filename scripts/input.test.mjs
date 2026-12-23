import { test } from 'node:test';
import assert from 'node:assert/strict';
import { InputSender } from '../web/assets/input.js';
import { setupClipboard } from '../web/assets/clipboard.js';

function setup({ ready = true } = {}) {
  let now = 1000, timers = [];
  const clock = {
    now: () => now,
    set(f, ms) { const t = { f, at: now + ms }; timers.push(t); return t; },
    clear(t) { timers = timers.filter(x => x !== t); },
  };
  const advance = ms => {
    for (const end = now + ms; ;) {
      const next = timers.sort((a, b) => a.at - b.at)[0];
      if (!next || next.at > end) { now = end; return; }
      timers.shift();
      now = next.at;
      next.f();
    }
  };
  const channel = () => Object.assign(new EventTarget(), {
    readyState: 'open', bufferedAmount: 0, sent: [],
    send(m) { this.sent.push(JSON.parse(m)); },
  });
  const reliable = channel(), fast = channel();
  const h = { reliable, fast, advance, failed: 0, timers: () => timers.length };
  h.sender = new InputSender(reliable, fast, () => h.failed++, clock);
  h.ack = (p, ack) => fast.dispatchEvent(new MessageEvent('message', { data: JSON.stringify({ p, ack }) }));
  if (ready) { h.sender.ready(); reliable.sent = []; }
  return h;
}

// A host that receives packets in the order sent, minus those lost.
function host(h, lost = () => false) {
  const pending = new Map(), applied = [];
  let read = 0;
  return {
    applied,
    pump() {
      for (; read < h.fast.sent.length; read++) {
        const { p, s, e } = h.fast.sent[read];
        if (lost()) continue;
        e.forEach((x, i) => { if (s + i > applied.length) pending.set(s + i, x); });
        while (pending.has(applied.length + 1)) applied.push(pending.get(applied.length + 1));
        if (!lost()) h.ack(p, applied.length);
      }
    },
  };
}

test('an old host gets every event on the reliable channel', () => {
  const h = setup({ ready: false });
  h.sender.send({ t: 'kd', c: 'KeyA' });
  h.sender.send({ t: 'paste', id: 1, c: 'x' });
  h.fast.readyState = 'closed'; // the old controller endpoint refuses it
  h.fast.dispatchEvent(new Event('close'));
  h.sender.send({ t: 'ku', c: 'KeyA' });
  assert.deepEqual(h.reliable.sent, [{ t: 'kd', c: 'KeyA' }, { t: 'paste', id: 1, c: 'x' }, { t: 'ku', c: 'KeyA' }]);
  assert.deepEqual(h.fast.sent, []);
  assert.equal(h.failed, 0);
});

test('the stream starts after input sent reliably, whichever of open and ready is last', () => {
  const h = setup({ ready: false });
  h.fast.readyState = 'connecting';
  h.sender.ready();
  h.sender.send({ t: 'kd', c: 'KeyA' });
  h.fast.readyState = 'open';
  h.fast.dispatchEvent(new Event('open'));
  h.sender.ready();
  h.sender.send({ t: 'ku', c: 'KeyA' });
  assert.deepEqual(h.reliable.sent, [{ t: 'kd', c: 'KeyA' }, { t: 'input-start' }]);
  assert.deepEqual(h.fast.sent, [{ p: 1, s: 1, e: [{ t: 'ku', c: 'KeyA' }] }]);
});

test('input before the channels open is not sent and does not hold up later input', () => {
  const h = setup({ ready: false });
  h.reliable.readyState = 'connecting';
  h.sender.send({ t: 'kd', c: 'KeyA' });
  h.reliable.readyState = 'open';
  h.sender.ready();
  h.sender.send({ t: 'kd', c: 'KeyB' });
  assert.deepEqual(h.fast.sent, [{ p: 1, s: 1, e: [{ t: 'kd', c: 'KeyB' }] }]);
});

test('events repeat until acknowledged', () => {
  const { sender, fast, ack, advance, timers } = setup();
  sender.send({ t: 'kd', c: 'KeyA' });
  advance(2);
  sender.send({ t: 'ku', c: 'KeyA' });
  const events = [{ t: 'kd', c: 'KeyA' }, { t: 'ku', c: 'KeyA' }];
  assert.deepEqual(fast.sent, [{ p: 1, s: 1, e: events.slice(0, 1) }, { p: 2, s: 1, e: events }]);
  advance(25);
  assert.deepEqual(fast.sent.at(-1), { p: 3, s: 1, e: events });
  ack(1, 1);
  advance(25);
  assert.deepEqual(fast.sent.at(-1), { p: 4, s: 2, e: events.slice(1) });
  ack(4, 2);
  const n = fast.sent.length;
  advance(1000);
  assert.equal(fast.sent.length, n);
  assert.equal(timers(), 0);
});

test('clicks, caret probes, resizes and pastes share one order', () => {
  const { sender, reliable, fast, advance } = setup();
  const events = [{ t: 'd', b: 0 }, { t: 'u', b: 0 }, { t: 'caret', c: '1' }, { t: 'resize', width: 640, height: 480 }];
  for (const e of events) sender.send(e);
  sender.send({ t: 'paste', id: 7, c: 'text' });
  sender.send({ t: 'kd', c: 'Tab' });
  advance(2);
  assert.deepEqual(reliable.sent, [{ t: 'paste-text', id: 7, c: 'text' }]);
  assert.deepEqual(fast.sent.at(-1).e, [...events, { t: 'paste', id: 7 }, { t: 'kd', c: 'Tab' }]);
});

test('a rejected paste sends nothing and later input continues', async t => {
  const h = setup();
  const messages = [], buttons = { copy: {}, paste: {} };
  const globals = {
    document: { getElementById: id => buttons[id], hasFocus: () => true }, window: {},
    navigator: { platform: 'Linux', clipboard: { readText: async () => 'x'.repeat(32769) } },
  };
  for (const [name, value] of Object.entries(globals)) {
    const old = Object.getOwnPropertyDescriptor(globalThis, name);
    Object.defineProperty(globalThis, name, { configurable: true, value });
    t.after(() => old ? Object.defineProperty(globalThis, name, old) : delete globalThis[name]);
  }
  setupClipboard(() => h.reliable, m => messages.push(m), m => h.sender.send(m));
  await buttons.paste.onclick();
  assert.match(messages[0], /too large/);
  const server = host(h);
  h.sender.send({ t: 'kd', c: 'KeyA' });
  server.pump();
  assert.deepEqual(h.reliable.sent, []);
  assert.deepEqual(server.applied, [{ t: 'kd', c: 'KeyA' }]);
});

test('bulk typing is paced, not dropped', () => {
  for (const loss of [0, 0.2]) {
    const h = setup();
    let x = 1; // deterministic loss
    const server = host(h, () => (x = x * 16807 % 2147483647) / 2147483647 < loss);
    const want = [];
    for (let i = 0; i < 5000; i++) want.push({ t: 'text', c: String(i) });
    for (const e of want) h.sender.send(e);
    assert(h.fast.sent.every(p => JSON.stringify(p).length < 1200));
    const events = new Set(h.fast.sent.flatMap(p => p.e.map((_, i) => p.s + i)));
    assert(events.size < 1024, `${events.size} in flight`);
    let ms = 0;
    for (; server.applied.length < want.length && ms < 60000; ms += 5) { server.pump(); h.advance(5); }
    assert.deepEqual(server.applied, want);
    assert.equal(h.failed, 0);
  }
});

test('losing several packets of a burst costs one round trip, not one each', () => {
  const h = setup();
  h.sender.rtt = 100;
  for (let i = 0; i < 400; i++) h.sender.send({ t: 'text', c: String(i) });
  h.advance(2); // the rest of the synchronous burst goes out together
  const first = h.fast.sent.splice(0);
  const seqs = new Set(first.flatMap(p => p.e.map((_, i) => p.s + i)));
  assert(first.length <= 10, `${first.length} packets`);
  assert(seqs.size > 200 && seqs.size < 400, `${seqs.size} events in the window`);
  // Everything after the first packet is lost. All of it repeats at once.
  h.advance(135);
  const again = new Set(h.fast.sent.flatMap(p => p.e.map((_, i) => p.s + i)));
  assert.equal(again.size, seqs.size);
  // Later packets repeated once, the first one several times.
  const copies = h.fast.sent.filter(p => p.s === Math.max(...first.map(q => q.s))).length;
  assert.equal(copies, 1);
});

test('typing does not repeat old packets or use up tries', () => {
  const h = setup();
  for (let i = 0; i < 60; i++) h.sender.send({ t: 'text', c: String(i) }); // more than a packet
  h.advance(3);
  h.fast.sent = [];
  for (let i = 0; i < 5; i++) { h.sender.send({ t: 'text', c: 'x' }); h.advance(3); }
  assert(h.fast.sent.every(p => p.s > 1), 'repeated the oldest packet');
  // Waking after a long sleep and typing at once must wait for an ack.
  h.sender.progress -= 3600000;
  for (let i = 0; i < 40; i++) { h.sender.send({ t: 'kd', c: 'KeyA' }); h.advance(3); }
  assert.equal(h.failed, 0);
});

test('a send that throws is retried, or fails the stream if the channel is gone', () => {
  const h = setup();
  const send = h.fast.send;
  h.fast.send = () => { throw new Error('OperationError'); };
  h.sender.send({ t: 'ku', c: 'KeyA' });
  assert.equal(h.sender.queue[0].at, undefined);
  h.advance(100);
  h.fast.send = send;
  h.advance(25);
  assert.deepEqual(h.fast.sent[0].e, [{ t: 'ku', c: 'KeyA' }]);
  h.fast.readyState = 'closing';
  h.advance(25);
  assert.deepEqual([h.failed, h.timers()], [1, 0]);
});

test('losing the reliable channel fails in any state, once', () => {
  for (const ready of [false, true]) {
    const h = setup({ ready });
    h.reliable.readyState = 'closed';
    h.reliable.dispatchEvent(new Event('close'));
    h.fast.dispatchEvent(new Event('close'));
    h.sender.ready();
    h.sender.send({ t: 'kd', c: 'KeyA' });
    assert.deepEqual([h.failed, h.reliable.sent.length, h.fast.sent.length], [1, 0, 0]);
  }
  // It can also close before the fast channel opens.
  const h = setup({ ready: false });
  h.fast.readyState = 'connecting';
  h.sender.ready();
  h.reliable.readyState = 'closing';
  h.fast.readyState = 'open';
  h.fast.dispatchEvent(new Event('open'));
  assert.equal(h.sender.state, 'reliable');
  assert.equal(h.reliable.sent.length, 0);
});

test('wheel events share packets without losing distance', () => {
  const { sender, fast, advance } = setup();
  for (let i = 0; i < 100; i++) { sender.send({ t: 'w', dx: 1, dy: 2 }); advance(1); }
  advance(50);
  const { s, e } = fast.sent.at(-1);
  assert.equal(s, 1);
  assert(e.length < 15, `${e.length} events`);
  assert.equal(e.reduce((sum, w) => sum + w.dy, 0), 200);
  // A click after unsent motion goes out right after it.
  sender.send({ t: 'w', dx: 0, dy: 1 });
  sender.send({ t: 'w', dx: 0, dy: 1 });
  sender.send({ t: 'd', b: 0 });
  advance(2);
  assert.deepEqual(fast.sent.at(-1).e.slice(-2).map(x => x.t), ['w', 'd']);
});

test('a merged wheel event stays within what the host applies', () => {
  const h = setup();
  h.fast.bufferedAmount = 1e5;
  for (let i = 0; i < 10; i++) h.sender.send({ t: 'w', dx: 0, dy: -800 });
  h.fast.bufferedAmount = 0;
  h.advance(30);
  const sizes = h.fast.sent.at(-1).e.map(w => w.dy);
  assert.equal(sizes.reduce((a, b) => a + b), -8000);
  assert(sizes.every(dy => dy >= -2000), String(sizes));
});

test('resends slow down on a dead path, and the stream fails after ten seconds', () => {
  const h = setup();
  h.sender.send({ t: 'kd', c: 'KeyA' });
  h.advance(1000);
  const n = h.fast.sent.length;
  h.advance(1000);
  assert.equal(h.fast.sent.length, n + 10);
  h.fast.bufferedAmount = 1e5;
  h.advance(1000);
  assert.equal(h.fast.sent.length, n + 10);
  h.fast.bufferedAmount = 0;
  h.advance(6900);
  assert.equal(h.failed, 0);
  h.advance(200);
  assert.equal(h.failed, 1);
  h.sender.send({ t: 'kd', c: 'KeyB' }); // nothing out of order afterwards
  h.fast.dispatchEvent(new Event('close'));
  assert.deepEqual([h.failed, h.reliable.sent.length, h.timers()], [1, 0, 0]);
});

test('waking from sleep is not a stall, losing the channel is', () => {
  const h = setup();
  h.sender.send({ t: 'kd', c: 'KeyA' });
  h.advance(5);
  h.sender.progress -= 3600000;
  h.advance(200);
  assert.equal(h.failed, 0);
  h.ack(1, 1);
  h.fast.dispatchEvent(new Event('close'));
  assert.equal(h.failed, 1);
});

test('an ICE restart is not a stall, but the host has to answer after it', () => {
  const h = setup();
  h.sender.send({ t: 'kd', c: 'KeyA' }); // just before the path is lost
  h.advance(3000);
  h.sender.pauseStall(true);
  h.sender.send({ t: 'reset' });
  h.advance(9000);
  assert.equal(h.failed, 0);
  h.fast.sent = [];
  h.sender.pauseStall(false);
  assert.deepEqual(h.fast.sent[0].e.map(e => e.t), ['kd', 'reset']); // at once
  h.advance(9000);
  assert.equal(h.failed, 0);
  h.advance(1200);
  assert.equal(h.failed, 1);
  h.sender.pauseStall(false);
  assert.deepEqual([h.failed, h.timers()], [1, 0]);
});
