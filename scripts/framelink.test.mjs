import assert from 'node:assert/strict';
import test from 'node:test';
import { FrameReceiver, FRAME, PlayoutBuffer } from '../web/assets/framelink.js';
import { unsupported, decodableCodecs } from '../web/assets/framelink-view.js';

// The Go tests drive this receiver with the real sender. These cover what
// needs no sender.

test('explains why a page cannot leave WebRTC', () => {
  const full = { isSecureContext: true, VideoDecoder: class {}, HTMLCanvasElement: class { transferControlToOffscreen() {} } };
  assert.equal(unsupported('dc', full), '');
  assert.match(unsupported('dc', { ...full, isSecureContext: false }), /HTTPS or localhost/);
  assert.match(unsupported('dc', { ...full, HTMLCanvasElement: undefined }), /WebCodecs/);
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

function playback(t, delay) {
  let refresh;
  globalThis.requestAnimationFrame = cb => { assert.equal(refresh, undefined); refresh = cb; return 0; };
  globalThis.cancelAnimationFrame = () => { refresh = undefined; };
  t.after(() => { delete globalThis.requestAnimationFrame; delete globalThis.cancelAnimationFrame; });
  const shown = [], closed = [], stats = { dropped: 0 };
  const q = new PlayoutBuffer(delay, image => shown.push(image.id), stats);
  return {
    q, shown, closed, stats,
    push(id, ts, now, width = 1280) {
      q.push({ id, timestamp: ts * 1000, displayWidth: width, displayHeight: width, close: () => closed.push(id) }, now);
    },
    tick(time) { const cb = refresh; refresh = undefined; cb?.(time); },
  };
}

test('live draws immediately, a 55 ms burst plays on capture time across wrap', t => {
  const { q, push, tick, shown } = playback(t, 0);
  push(1, 0, 0);
  assert.deepEqual(shown, [1]);
  q.setDelay(80);
  push(2, 0xfffffff0, 10);
  push(3, 0, 65);
  push(4, 17, 65);
  tick(89);
  assert.deepEqual(shown, [1]);
  for (const time of [90, 106, 123]) tick(time);
  assert.deepEqual(shown, [1, 2, 3, 4]);
});

test('a missed refresh and switching to Live each draw only the newest eligible frame', t => {
  const { q, push, tick, shown, closed, stats } = playback(t, 250);
  for (let i = 0; i < 5; i++) push(i, i * 16, 0);
  q.setDelay(100);
  tick(132);
  assert.deepEqual(shown, [2]);
  q.setDelay(0);
  push(5, 80, 133);
  tick(500);
  assert.deepEqual(shown, [2, 4, 5]);
  assert.deepEqual(closed, [0, 1, 3]);
  assert.equal(stats.dropped, 3);
});

test('memory pressure shortens playout and reset releases remaining pictures', t => {
  const { q, push, tick, shown, closed } = playback(t, 250);
  for (let i = 0; i < 3; i++) push(i, i * 16, i * 16, 5000);
  tick(33);
  assert.deepEqual(shown, [1]);
  q.reset();
  tick(500);
  assert.deepEqual(closed, [0, 2]);
  assert.equal(q.bytes, 0);
});

test('refresh jitter near a frame boundary does not alternate skips and repeats', t => {
  const { push, tick, shown } = playback(t, 100);
  for (let i = 0; i < 4; i++) push(i, i * 17, 0);
  for (const time of [116, 135, 150, 168]) tick(time);
  assert.deepEqual(shown, [0, 1, 2, 3]);
});
