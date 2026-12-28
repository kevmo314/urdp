import assert from 'node:assert/strict';
import test from 'node:test';
import { FrameReceiver, FRAME, PlayoutBuffer } from '../web/assets/framelink.js';
import { unsupported, decodableCodecs } from '../web/assets/framelink-view.js';

// The Go tests drive this receiver with the real sender. These cover what
// needs no sender.

test('explains why a page cannot leave WebRTC', () => {
  const full = { isSecureContext: true, VideoDecoder: class {}, MediaStreamTrackGenerator: class {} };
  assert.equal(unsupported('dc', full), '');
  assert.match(unsupported('dc', { ...full, isSecureContext: false }), /HTTPS or localhost/);
  assert.match(unsupported('dc', { ...full, MediaStreamTrackGenerator: undefined }), /WebCodecs/);
  assert.match(unsupported('tcp', full), /Unknown/);
});

function packet({ seq, id, key = false, refs = [], index = 0, n = 1, k = 0, payload = [id], blocks = 1, length = n * payload.length, recovery = id }) {
  const b = new Uint8Array(28 + payload.length), v = new DataView(b.buffer);
  b[0] = FRAME;
  b[1] = key ? 1 : 0;
  v.setUint16(2, seq, true);
  v.setUint32(4, id, true);
  v.setUint16(12, index, true);
  v.setUint16(14, n, true);
  v.setUint32(16, length, true);
  v.setUint16(26, id - recovery, true);
  refs.forEach((r, i) => v.setUint16(20 + 2 * i, id - r, true));
  b[24] = k;
  b[25] = blocks;
  b.set(payload, 28);
  return b;
}
const ids = (frames) => frames.map((f) => f.id);

test('holds frames until their references are decoded, and skips on recovery', () => {
  const rx = new FrameReceiver();
  assert.deepEqual(ids(rx.receive(packet({ seq: 0, id: 1, key: true }), 0)), [1]);
  assert.deepEqual(ids(rx.receive(packet({ seq: 2, id: 3, refs: [2], recovery: 1 }), 1)), []);
  assert.deepEqual(rx.missing(), [{ id: 2, indexes: [] }]);
  // Predicted from frame 1: usable at once, and nothing is missing any more.
  assert.deepEqual(ids(rx.receive(packet({ seq: 3, id: 4, refs: [1] }), 2)), [4]);
  assert.deepEqual(rx.missing(), []);
  // Frame 2 turning up late must not go back in time.
  assert.deepEqual(ids(rx.receive(packet({ seq: 4, id: 2, refs: [1] }), 3)), []);
  assert.equal(rx.stats.skipped, 2);
});

test('releases held frames in order once a retransmission arrives', () => {
  const rx = new FrameReceiver();
  rx.receive(packet({ seq: 0, id: 1, key: true }), 0);
  rx.receive(packet({ seq: 2, id: 3, refs: [2], recovery: 1 }), 0);
  rx.receive(packet({ seq: 3, id: 4, refs: [3], recovery: 1 }), 0);
  assert.deepEqual(ids(rx.receive(packet({ seq: 4, id: 2, refs: [1], recovery: 1 }), 0)), [2, 3, 4]);
});

test('reports packets across sequence number wraparound', () => {
  const rx = new FrameReceiver();
  rx.receive(packet({ seq: 65534, id: 1, key: true }), 10);
  rx.receive(packet({ seq: 1, id: 2, refs: [1] }), 12);
  const v = new DataView(rx.feedback(13).buffer);
  assert.equal(v.getUint16(2, true), 65534);
  assert.equal(v.getUint16(26, true), 4);
  assert.deepEqual([0, 1, 2, 3].map((i) => v.getUint16(32 + 2 * i, true)), [30, 0xffff, 0xffff, 10]);
  assert.equal(v.getUint32(4, true), 2);
});

test('ignores malformed datagrams', () => {
  const rx = new FrameReceiver();
  for (const b of [new Uint8Array(0), new Uint8Array(28), packet({ seq: 0, id: 1, n: 0 }), packet({ seq: 0, id: 1, index: 9 })]) {
    assert.deepEqual(rx.receive(b, 0), []);
  }
});

test('accepts a short last packet before the full ones', () => {
  const rx = new FrameReceiver(), size = 1100, n = 10;
  for (let i = n - 1; i >= 0; i--) {
    const frames = rx.receive(packet({ seq: n - i, id: 1, key: true, index: i, n, length: 9 * size + 1, payload: new Uint8Array(i === n - 1 ? 1 : size) }), 0);
    assert.deepEqual(ids(frames), i ? [] : [1]);
  }
});

test('acknowledges frames once decoded, not before', () => {
  const rx = new FrameReceiver();
  const report = () => { const v = new DataView(rx.feedback(1).buffer); return [v.getUint32(4, true), v.getUint32(8, true), v.getUint8(12)]; };
  rx.receive(packet({ seq: 0, id: 1, key: true }), 0);
  rx.receive(packet({ seq: 1, id: 2, refs: [1] }), 0);
  assert.deepEqual(report(), [2, 0, 0]);
  rx.confirm(1);
  assert.deepEqual(report(), [2, 1, 0]);
  rx.confirm(2);
  assert.deepEqual(report(), [2, 2, 1]);
  rx.decoderReset();
  rx.confirm(2); // a late output
  assert.deepEqual(report(), [2, 0, 0]);
});

test('asks for the recovery frame, not the frames it replaces', () => {
  const rx = new FrameReceiver();
  let seq = 0;
  rx.receive(packet({ seq: seq++, id: 1, key: true }), 0);
  for (let id = 2; id < 12; id++) rx.receive(packet({ seq: seq++, id, n: 9, refs: [id - 1], recovery: 1 }), 0);
  rx.receive(packet({ seq: seq++, id: 12, n: 9, index: 8, refs: [1] }), 0);
  assert.deepEqual(rx.missing().map((m) => m.id), [12]);
});

test('feedback fits one packet however much is missing', () => {
  const rx = new FrameReceiver();
  let seq = 0;
  rx.receive(packet({ seq: seq++, id: 1, key: true }), 0);
  for (let id = 2; id < 12; id++) rx.receive(packet({ seq: seq += 90, id, n: 200, index: 199, refs: [id - 1], recovery: 1 }), 0);
  const b = rx.feedback(1);
  assert.ok(b.length <= 1100, `${b.length} bytes`);
  const v = new DataView(b.buffer);
  assert.equal((v.getUint16(2, true) + v.getUint16(26, true)) & 0xffff, seq + 1); // the latest arrivals
});

test('drops frames that can no longer matter, complete or not', () => {
  const rx = new FrameReceiver();
  let seq = 0;
  rx.receive(packet({ seq: seq++, id: 1, key: true }), 0);
  for (let id = 2; id < 1000; id++) rx.receive(packet({ seq: seq++, id, n: 9, refs: [id - 1], recovery: 1 }), 0);
  assert.ok(rx.frames.size <= 130, `${rx.frames.size} frames held`);
  rx.receive(packet({ seq: seq++, id: 1000, n: 9, refs: [1] }), 0);
  assert.deepEqual([...rx.frames.keys()], [1000]);
  rx.receive(packet({ seq: seq++, id: 999, n: 9, index: 1, refs: [998], recovery: 1 }), 0);
  assert.deepEqual([...rx.frames.keys()], [1000]);
});

test('holds a bounded amount of data, then asks for a keyframe', () => {
  const rx = new FrameReceiver(), size = 1100, n = 8000;
  let seq = 0;
  rx.receive(packet({ seq: seq++, id: 1, key: true }), 0);
  for (let id = 2; id < 40; id++) rx.receive(packet({ seq: seq++, id, n, refs: [id - 1], recovery: 1, payload: new Uint8Array(size) }), 0);
  assert.ok([...rx.frames.values()].reduce((s, f) => s + f.length, 0) <= 64 << 20);
  assert.equal(rx.needKey, true);
});

test('asks for a way on when a lost frame is too old to repair', () => {
  const rx = new FrameReceiver();
  let seq = 0;
  rx.receive(packet({ seq: seq++, id: 1, key: true }), 0);
  for (let id = 3; id < 200; id++) assert.equal(rx.receive(packet({ seq: seq++, id, refs: [id - 1], recovery: 1 }), 0).length, 0);
  assert.equal(rx.missing()[0]?.id, 2);
  assert.deepEqual(ids(rx.receive(packet({ seq: seq++, id: 200, refs: [1] }), 0)), [200]);
  assert.deepEqual(rx.missing(), []);
});

test('counts parity toward the memory limit', () => {
  const rx = new FrameReceiver();
  let seq = 0;
  rx.receive(packet({ seq: seq++, id: 1, key: true }), 0);
  for (let id = 2; id < 40; id++) {
    rx.receive(packet({ seq: seq++, id, n: 4000, k: 8, blocks: 250, refs: [id - 1], recovery: 1, payload: new Uint8Array(1100) }), 0);
    assert.ok([...rx.frames.values()].reduce((s, f) => s + (f.n + f.k * f.blocks) * 1128, 0) <= 64 << 20);
  }
});

test('probes 10-bit decoders independently of 8-bit support', async () => {
  const previous = globalThis.VideoDecoder;
  try {
    globalThis.VideoDecoder = {
      async isConfigSupported({ codec }) {
        return { supported: ['av01.1.13M.10.0.000.01.01.01.0', 'av01.0.13M.08', 'vp09.02.51.10', 'hev1.2.4.L153.B0'].includes(codec) };
      },
    };
    assert.deepEqual((await decodableCodecs(true)).sort(), ['AV1', 'AV1-444-10', 'H265-10', 'VP9-10']);
    assert.deepEqual((await decodableCodecs()).sort(), ['AV1', 'H265-10', 'VP9-10']);
  } finally {
    if (previous) globalThis.VideoDecoder = previous;
    else delete globalThis.VideoDecoder;
  }
});

test('live playout never waits', () => {
  const sent = [];
  new PlayoutBuffer(0, f => sent.push(f.id)).push({ id: 1 }, 0);
  assert.deepEqual(sent, [1]);
});

test('buffered playout follows capture time across bursts, wrap and reset', t => {
  let now = 0;
  t.mock.method(performance, 'now', () => now);
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const advance = ms => { now += ms; t.mock.timers.tick(ms); };
  const sent = [];
  const q = new PlayoutBuffer(100, f => sent.push(f.id));
  const push = (id, ts) => q.push({ id, ts, data: new Uint8Array(1) }, now);
  push(1, 0xfffffff0);
  advance(60);
  push(2, 0);
  push(3, 21);
  advance(40);
  assert.deepEqual(sent, [1]);
  advance(16);
  assert.deepEqual(sent, [1, 2]);
  advance(21);
  assert.deepEqual(sent, [1, 2, 3]);
  push(4, 500000);
  q.reset();
  push(5, 0);
  advance(99);
  assert.equal(sent.length, 3);
  advance(1);
  assert.deepEqual(sent, [1, 2, 3, 5]);
});

test('playout releases the oldest reference first under memory pressure', t => {
  t.mock.method(performance, 'now', () => 0);
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sent = [];
  const q = new PlayoutBuffer(250, f => sent.push(f.id));
  for (const id of [1, 2, 3]) q.push({ id, ts: id, data: { byteLength: 32 << 20 } }, 0);
  assert.deepEqual(sent, [1]);
  q.reset();
});

test('live jitter hint absorbs a 55 ms burst and can be removed without losing references', t => {
  let now = 0;
  t.mock.method(performance, 'now', () => now);
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const advance = ms => { now += ms; t.mock.timers.tick(ms); };
  const sent = [];
  const q = new PlayoutBuffer(0, f => sent.push(f.ts));
  const push = ts => q.push({ ts, data: new Uint8Array(1) }, now);
  push(0);
  q.setDelay(80);
  push(16);
  advance(55);
  for (const ts of [32, 48, 64]) push(ts);
  advance(25);
  assert.deepEqual(sent, [0, 16]);
  advance(16);
  assert.deepEqual(sent, [0, 16, 32]);
  q.setDelay(0);
  push(80);
  advance(100);
  assert.deepEqual(sent, [0, 16, 32, 48, 64, 80]);
});
