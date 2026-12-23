import { test } from 'node:test';
import assert from 'node:assert/strict';
import { InputSender, LostKeys } from '../web/assets/input.js';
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
      now = Math.max(now, next.at); // timers are late after sleep()
      next.f();
    }
  };
  const channel = () => Object.assign(new EventTarget(), {
    readyState: 'open', bufferedAmount: 0, sent: [],
    send(m) { this.sent.push(JSON.parse(m)); },
  });
  const reliable = channel(), fast = channel();
  const h = { reliable, fast, advance, failed: 0, restarted: 0, sleep: ms => { now += ms; }, timers: () => timers.length };
  h.sender = new InputSender(reliable, fast, () => h.failed++, () => h.restarted++, clock);
  h.ack = (p, ack, g) => fast.dispatchEvent(new MessageEvent('message', { data: JSON.stringify({ p, ack, g }) }));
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

test('typing does not repeat old packets, and waking from sleep is not a stall', () => {
  const h = setup();
  for (let i = 0; i < 60; i++) h.sender.send({ t: 'text', c: String(i) }); // more than a packet
  h.advance(3);
  h.fast.sent = [];
  for (let i = 0; i < 5; i++) { h.sender.send({ t: 'text', c: 'x' }); h.advance(3); }
  assert(h.fast.sent.every(p => p.s > 1), 'repeated the oldest packet');
  // Waking after a long sleep and typing at once must wait for an ack.
  h.sleep(3600000);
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
  h.sleep(3600000);
  h.advance(200);
  assert.equal(h.failed, 0);
  h.ack(1, 1);
  h.fast.dispatchEvent(new Event('close'));
  assert.equal(h.failed, 1);
});

test('a channel that stays congested or keeps refusing fails after ten seconds', () => {
  for (const block of [f => { f.bufferedAmount = 1e5; }, f => { f.send = () => { throw new Error('full'); }; }]) {
    const h = setup();
    h.sender.send({ t: 'kd', c: 'KeyA' });
    h.ack(1, 1); // the host now holds it
    block(h.fast);
    h.sender.send({ t: 'ku', c: 'KeyA' });
    h.advance(9900);
    assert.equal(h.failed, 0);
    h.advance(200);
    assert.deepEqual([h.failed, h.timers()], [1, 0]);
  }
});

test('a burst without loss is sent once', () => {
  for (const rtt of [20, 100]) {
    const h = setup();
    h.sender.rtt = rtt;
    for (let i = 0; i < 2000; i++) h.sender.send({ t: 'text', c: String(i) });
    let read = 0, applied = 0, repeats = 0;
    const seen = new Set(), wire = [];
    for (let ms = 0; ms < 5000 && h.sender.queue.length; ms++) {
      for (; read < h.fast.sent.length; read++) {
        const { p, s, e } = h.fast.sent[read];
        if (seen.has(s + e.length - 1)) repeats++;
        seen.add(s + e.length - 1);
        // One packet a millisecond, and the round trip on top.
        wire.push({ p, end: s + e.length - 1, at: Math.max(ms, (wire.at(-1)?.at ?? 0) - rtt + 1) + rtt });
      }
      while (wire[0]?.at <= ms) { const m = wire.shift(); applied = Math.max(applied, m.end); h.ack(m.p, applied); }
      h.advance(1);
    }
    assert.equal(applied, 2000);
    // Only the oldest may repeat, while a round trip passes without news.
    assert(repeats < read / 4, `${repeats} of ${read} packets repeated at ${rtt} ms`);
  }
});

test('the queue is bounded', () => {
  const h = setup();
  for (let i = 0; i < 60000; i++) h.sender.send({ t: 'text', c: 'x' });
  assert.deepEqual([h.failed, h.sender.queue.length], [1, 0]);
});

test('typing into a full window waits for an acknowledgement', () => {
  const h = setup();
  let flushes = 0;
  const flush = h.sender.flush;
  h.sender.flush = function () { flushes++; flush.call(this); };
  for (let i = 0; i < 2000; i++) h.sender.send({ t: 'text', c: 'x' });
  h.advance(3);
  flushes = 0;
  h.sender.lastSend -= 100; // the batching interval has passed
  for (let i = 0; i < 1000; i++) h.sender.send({ t: 'text', c: 'y' });
  assert.equal(flushes, 0);
  const n = h.fast.sent.length;
  h.ack(h.sender.packet, 100);
  assert(h.fast.sent.length > n);
});

test('wheel events merge only in the same direction', () => {
  const h = setup();
  h.fast.bufferedAmount = 1e5;
  for (const [dx, dy] of [[0, 20], [0, 20], [0, -20], [5, -20], [-5, -20]]) h.sender.send({ t: 'w', dx, dy });
  h.fast.bufferedAmount = 0;
  h.advance(30);
  assert.deepEqual(h.fast.sent.at(-1).e.map(e => [e.dx, e.dy]), [[0, 40], [5, -40], [-5, -20]]);
});

test('packet limits count UTF-8 bytes', () => {
  const h = setup();
  const wire = [];
  const send = h.fast.send;
  h.fast.send = function (m) { wire.push(new TextEncoder().encode(m).length); send.call(this, m); };
  for (let i = 0; i < 2000; i++) h.sender.send({ t: 'text', c: '漢字漢字' });
  h.advance(3);
  assert(Math.max(...wire) < 1200, `${Math.max(...wire)} bytes`);
  assert(wire.reduce((a, b) => a + b) < 10 * 1200);
});

test('nothing from before or during an ICE restart is sent after it', () => {
  const h = setup();
  h.sender.send({ t: 'reset' }); // an ordinary one, just before the path is lost
  h.sender.send({ t: 'd', b: 0 });
  h.sender.send({ t: 'paste', id: 1, c: 'x' });
  h.advance(3000);
  h.sender.suspend();
  h.fast.sent = [];
  h.sender.send({ t: 'kd', c: 'KeyB' });
  h.ack(1, 0, 2); // the host noticed too
  h.advance(18000);
  assert.deepEqual([h.failed, h.fast.sent.length, h.timers(), h.restarted], [0, 0, 0, 0]);
  h.sender.onrestart = () => { h.restarted++; h.sender.send({ t: 'reset' }); }; // still suspended
  h.sender.resume();
  h.sender.send({ t: 'kd', c: 'KeyC' });
  h.advance(3);
  const last = h.fast.sent.at(-1);
  assert.equal(h.restarted, 1);
  assert(last.g > 100); // ahead of the host, however often it moved on
  assert.deepEqual([last.s, last.e], [1, [{ t: 'reset' }, { t: 'kd', c: 'KeyC' }]]);
  h.sender.send({ t: 'paste', id: 2, c: 'y' });
  assert.equal(h.reliable.sent.at(-1).g, last.g);
  h.ack(1, 1, 2); // an old ack says nothing about this generation
  assert.equal(h.sender.queue.length, 3);
});

test('the host can start a new generation', () => {
  const h = setup();
  h.sender.send({ t: 'kd', c: 'ControlLeft' });
  h.ack(1, 1);
  h.sender.send({ t: 'kd', c: 'KeyS' });
  h.advance(3);
  h.ack(2, 0, 1); // it has released Ctrl
  assert.deepEqual([h.restarted, h.sender.queue.length, h.timers()], [1, 0, 0]);
  h.ack(2, 0, 1);
  assert.equal(h.restarted, 1);
  h.advance(100);
  h.sender.send({ t: 'kd', c: 'KeyA' });
  const { g, s, e } = h.fast.sent.at(-1);
  assert.deepEqual([g, s, e], [1, 1, [{ t: 'kd', c: 'KeyA' }]]);
});

test('acknowledgements for events never sent are ignored, and long round trips are clamped', () => {
  const h = setup();
  for (let i = 0; i < 5000; i++) h.sender.send({ t: 'text', c: 'x' });
  h.ack(1, 5000);
  assert.equal(h.sender.queue.length, 5000);
  h.sleep(3600000);
  h.ack(1, 1);
  assert.equal(h.sender.queue.length, 4999);
  assert(h.sender.rtt < 1000);
});

test('pastes stay within what the host holds', () => {
  const h = setup();
  for (let id = 0; id < 8; id++) h.sender.send({ t: 'paste', id, c: 'x' });
  assert.throws(() => h.sender.send({ t: 'paste', id: 8, c: 'x' }), /busy/);
  assert.equal(h.reliable.sent.length, 8);
  h.advance(3);
  h.ack(h.sender.packet, 1);
  h.sender.send({ t: 'paste', id: 9, c: 'x' });
  assert.equal(h.reliable.sent.length, 9);
});

test('congestion does not cause a flush for every event', () => {
  const h = setup();
  h.fast.bufferedAmount = 1e5;
  h.sender.send({ t: 'text', c: 'x' });
  let flushes = 0;
  const flush = h.sender.flush;
  h.sender.flush = function () { flushes++; flush.call(this); };
  for (let i = 0; i < 1000; i++) h.sender.send({ t: 'text', c: 'x' });
  assert.equal(flushes, 0);
  h.fast.bufferedAmount = 0;
  h.advance(25);
  assert(h.fast.sent.length > 0);
});

test('malformed acknowledgements change nothing', () => {
  const h = setup();
  h.sender.send({ t: 'kd', c: 'KeyA' });
  for (let ms = 0; ms < 11000; ms += 100) {
    for (const [p, ack, g] of [[1], [1, 'x'], [1, -1], [1, 1.5], [1, 0, 2 ** 53], [1, 0, -1], [1, 0, 'x'], [null, 1], [1e6, 0, 1], [0, 1], [0, 0, 1], [1, 999, 1]]) h.ack(p, ack, g);
    for (const data of ['', '{', 'null', '1', '[]', '"x"']) h.fast.dispatchEvent(new MessageEvent('message', { data }));
    h.advance(100);
  }
  assert.deepEqual([h.failed, h.restarted, h.sender.generation], [1, 0, 0]);
});

test('keys the host let go of have to be pressed again', () => {
  const lost = new LostKeys();
  assert.equal(lost.down('KeyA', true), false);
  lost.add(['ControlLeft', 'KeyS']);
  assert.equal(lost.down('KeyS', true), true); // auto-repeat
  assert.equal(lost.down('KeyT', false), true); // Ctrl+T
  lost.up('ControlLeft');
  assert.equal(lost.down('KeyT', true), true);
  assert.equal(lost.down('KeyU', false), false);
  assert.equal(lost.down('KeyT', false), false);
  lost.add(['ControlLeft']);
  assert.equal(lost.down('ControlLeft', false), false);
  assert.equal(lost.down('KeyS', false), false);
});

test('a paste begun before an interruption is not sent after it', async t => {
  const h = setup();
  const messages = [], buttons = { copy: {}, paste: {} };
  let read;
  const globals = {
    document: { getElementById: id => buttons[id], hasFocus: () => true }, window: {},
    navigator: { platform: 'Linux', clipboard: { readText: () => new Promise(r => { read = r; }) } },
  };
  for (const [name, value] of Object.entries(globals)) {
    const old = Object.getOwnPropertyDescriptor(globalThis, name);
    Object.defineProperty(globalThis, name, { configurable: true, value });
    t.after(() => old ? Object.defineProperty(globalThis, name, old) : delete globalThis[name]);
  }
  setupClipboard(() => h.reliable, m => messages.push(m), m => h.sender.send(m), () => h.sender.generation);
  const interruptions = [
    [() => {}, () => { h.sender.suspend(); h.sender.resume(); }],
    [() => h.sender.suspend(), () => h.sender.resume()], // begun during it
    [() => {}, () => h.ack(1, 0, 1e6)], // noticed by the host
  ];
  for (const [before, during] of interruptions) {
    before();
    const done = buttons.paste.onclick();
    during();
    read('secret');
    await done;
    assert.match(messages.pop(), /interrupted/);
  }
  assert.deepEqual(h.reliable.sent, []);
});
