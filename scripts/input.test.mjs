import { test } from 'node:test';
import assert from 'node:assert/strict';
import { InputSender } from '../web/assets/input.js';

// A fake clock and two channels. Packets sit in fast.sent until taken.
function setup() {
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
  const sender = new InputSender(reliable, fast, clock);
  const ack = (p, ack) => fast.dispatchEvent(new MessageEvent('message', { data: JSON.stringify({ p, ack }) }));
  return { sender, reliable, fast, ack, advance, timers: () => timers.length };
}

test('an old host gets every event on the reliable channel', () => {
  const { sender, reliable, fast } = setup();
  sender.send({ t: 'kd', c: 'KeyA' });
  sender.send({ t: 'resize', width: 640, height: 480 });
  assert.deepEqual(reliable.sent, [{ t: 'kd', c: 'KeyA', n: 1 }, { t: 'resize', width: 640, height: 480 }]);
  assert.deepEqual(fast.sent, []);
});

test('events repeat until acknowledged', () => {
  const { sender, fast, ack, advance, timers } = setup();
  sender.ready();
  sender.send({ t: 'kd', c: 'KeyA' });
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

test('resends slow down when nothing is acknowledged or the channel is backed up', () => {
  const { sender, fast, advance } = setup();
  sender.ready();
  sender.send({ t: 'kd', c: 'KeyA' });
  advance(1000);
  const n = fast.sent.length;
  advance(1000);
  assert.equal(fast.sent.length, n + 10);
  fast.bufferedAmount = 1e5;
  advance(1000);
  assert.equal(fast.sent.length, n + 10);
  fast.bufferedAmount = 0;
  advance(100);
  assert.equal(fast.sent.length, n + 11);
});

test('order is kept across channels', () => {
  const { sender, reliable, fast, ack } = setup();
  sender.send({ t: 'kd', c: 'KeyA' });
  sender.ready();
  sender.send({ t: 'ku', c: 'KeyA' }); // follows reliable message 1
  assert.deepEqual(fast.sent.at(-1).e, [{ t: 'ku', c: 'KeyA', n: 1 }]);
  assert.deepEqual(sender.stamp({ t: 'paste', id: 1 }), { t: 'paste', id: 1, n: 2, f: 1 });
  sender.send({ t: 'd', b: 0 });
  sender.send({ t: 'u', b: 0 });
  assert.deepEqual(fast.sent.at(-1).e.slice(1), [{ t: 'd', b: 0, n: 2 }, { t: 'u', b: 0 }]);
  sender.send({ t: 'caret', c: '1' });
  assert.deepEqual(reliable.sent.at(-1), { t: 'caret', c: '1', f: 3 });
  ack(3, 3);
  assert.deepEqual(sender.stamp({ t: 'copy', id: 2 }), { t: 'copy', id: 2, n: 3 });
});

test('wheel events share packets without losing distance', () => {
  const { sender, fast, advance, ack } = setup();
  sender.ready();
  for (let i = 0; i < 100; i++) { sender.send({ t: 'w', dx: 1, dy: 2 }); advance(1); }
  advance(50);
  const { p, s, e } = fast.sent.at(-1);
  assert.equal(s, 1);
  assert(e.length < 15, `${e.length} events`);
  assert.equal(e.reduce((sum, w) => sum + w.dy, 0), 200);
  ack(p, e.length);
  // A click after unsent motion goes out at once, with the motion first.
  sender.send({ t: 'w', dx: 0, dy: 1 });
  sender.send({ t: 'w', dx: 0, dy: 1 });
  sender.send({ t: 'd', b: 0 });
  assert.deepEqual(fast.sent.at(-1).e.map(x => x.t).at(-1), 'd');
});

test('packets are bounded and later events follow once acknowledged', () => {
  const { sender, fast, ack, advance } = setup();
  sender.ready();
  for (let i = 0; i < 100; i++) sender.send({ t: 'kd', c: 'KeyA' });
  assert(fast.sent.every(p => JSON.stringify(p).length < 1200));
  let applied = 0;
  while (applied < 100) {
    const { p, s, e } = fast.sent.at(-1);
    assert.equal(s, applied + 1);
    applied = s + e.length - 1;
    ack(p, applied);
    advance(8);
  }
});

test('overflow leaves a gap in the sequence instead of an endless backlog', () => {
  const { sender, fast, advance } = setup();
  sender.ready();
  sender.stamp({ t: 'copy' });
  for (let i = 0; i < 257; i++) sender.send({ t: 'kd', c: 'KeyA' });
  assert.deepEqual(fast.sent.at(-1), { p: 257, s: 257, e: [{ t: 'kd', c: 'KeyA', n: 1 }] });
  advance(100);
  assert.equal(fast.sent.at(-1).s, 257);
});

test('losing the channel falls back to the reliable one', () => {
  const { sender, reliable, fast, advance } = setup();
  sender.ready();
  sender.send({ t: 'kd', c: 'KeyA' });
  fast.readyState = 'closed';
  fast.dispatchEvent(new Event('close'));
  sender.send({ t: 'kd', c: 'KeyB' });
  assert.deepEqual(reliable.sent, [{ t: 'kd', c: 'KeyB', n: 1 }]);
  advance(1000);
  assert.equal(fast.sent.length, 1);
});
