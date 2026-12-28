// Receiving side of the frame link (docs/webcodecs.md): rebuilds frames from
// datagrams, decides what may be decoded, and tells the host what arrived.

const HEADER = 28, MAX_SHARDS = 16384, MAX_PAYLOAD = 1200, HISTORY = 128;
// Feedback fits one packet: what's missing first, then arrival times.
const FEEDBACK_HEADER = 32, MAX_FEEDBACK = 1100, MAX_MISSING = 400;
// Frames waiting to be decoded may take this much memory, parity included,
// before starting over.
const MAX_HELD = 64 << 20;
export const FRAME = 1, FEEDBACK = 2;

// GF(256) with the polynomial and Cauchy matrix of klauspost/reedsolomon.
const EXP = new Uint8Array(512), LOG = new Uint8Array(256);
for (let i = 0, x = 1; i < 255; i++) {
  EXP[i] = EXP[i + 255] = x;
  LOG[x] = i;
  x = (x << 1) ^ (x & 128 ? 0x11d : 0);
}
const mul = (a, b) => (a && b ? EXP[LOG[a] + LOG[b]] : 0);
const inv = (a) => EXP[255 - LOG[a]];

function addScaled(dst, src, c) {
  if (!c) return;
  const row = new Uint8Array(256);
  for (let i = 1; i < 256; i++) row[i] = EXP[LOG[i] + LOG[c]];
  for (let i = 0; i < src.length; i++) dst[i] ^= row[src[i]];
}

// Fills in the missing entries of data (arrays of `size` bytes or undefined)
// from parity rows. Returns false without enough of them.
export function recover(data, parity, size) {
  const lost = [];
  data.forEach((d, i) => { if (!d) lost.push(i); });
  const rows = [];
  parity.forEach((p, i) => { if (p && rows.length < lost.length) rows.push(i); });
  if (rows.length < lost.length) return false;
  const n = data.length, e = lost.length;
  // Move the known data to the right-hand side, then solve for the rest.
  const m = rows.map((r) => lost.map((c) => inv((n + r) ^ c)));
  const rhs = rows.map((r) => {
    const v = parity[r].slice();
    data.forEach((d, c) => { if (d) addScaled(v, d, inv((n + r) ^ c)); });
    return v;
  });
  for (let i = 0; i < e; i++) {
    const p = m.findIndex((row, r) => r >= i && row[i]);
    [m[i], m[p]] = [m[p], m[i]];
    [rhs[i], rhs[p]] = [rhs[p], rhs[i]];
    const k = inv(m[i][i]);
    m[i] = m[i].map((v) => mul(v, k));
    const scaled = new Uint8Array(size);
    addScaled(scaled, rhs[i], k);
    rhs[i] = scaled;
    for (let r = 0; r < e; r++) {
      const f = m[r][i];
      if (r === i || !f) continue;
      m[r] = m[r].map((v, c) => v ^ mul(f, m[i][c]));
      addScaled(rhs[r], rhs[i], f);
    }
  }
  lost.forEach((c, i) => { data[c] = rhs[i]; });
  return true;
}

export class FrameReceiver {
  constructor() {
    this.frames = new Map();
    this.newest = 0; // latest frame handed to the decoder
    this.decoded = 0; // latest frame the decoder returned
    this.shown = new Set(); // recent frames it returned
    this.recovery = 0; // frames before this one were given up on
    this.highest = 0; // latest frame seen
    this.fed = new Set(); // frames handed to the decoder
    this.needKey = false;
    this.gap = false;
    this.arrivals = new Map(); // transport sequence number → 100µs clock
    this.top = -1; // highest sequence number, unwrapped
    this.reported = [0, 0]; // where the last two feedbacks started covering
    this.stats = { packets: 0, bytes: 0, lost: 0, recovered: 0, frames: 0, skipped: 0, keyframes: 0, keyBytes: 0, requests: 0 };
  }

  // Takes a datagram and the time in ms. Returns the frames that can now be
  // decoded, in order. Never returns one whose references weren't.
  receive(buf, now) {
    const v = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
    if (buf.length <= HEADER || buf[0] !== FRAME) return [];
    const clock = Math.round(now * 10);
    const seq16 = v.getUint16(2, true);
    const seq = this.top < 0 ? seq16 : this.top + (((seq16 - this.top) << 16) >> 16);
    if (this.top < 0) this.reported = [seq, seq], this.settled = seq;
    this.top = Math.max(this.top, seq);
    if (seq >= this.settled && !this.arrivals.has(seq)) this.arrivals.set(seq, clock);
    this.stats.packets++;
    this.stats.bytes += buf.length;

    const id = v.getUint32(4, true);
    // A later frame has begun: if an earlier one is incomplete, say so now.
    this.gap = id > this.highest && this.newest < this.highest;
    this.highest = Math.max(this.highest, id);
    this.recovery = Math.max(this.recovery, id - v.getUint16(26, true));
    this.evict();
    if (id < this.oldest()) return [];
    let f = this.frames.get(id);
    if (!f) {
      const n = v.getUint16(14, true), length = v.getUint32(16, true), k = buf[24], blocks = buf[25];
      if (!n || !blocks || blocks > n || n + k * blocks > MAX_SHARDS || !length || length > n * MAX_PAYLOAD) return [];
      f = {
        id, key: !!(buf[1] & 1), ts: v.getUint32(8, true), n, k, blocks, length, count: 0,
        size: 0, held: (n + k * blocks) * (HEADER + MAX_PAYLOAD), shards: new Array(n + k * blocks), refs: [20, 22].map((o) => v.getUint16(o, true)).filter(Boolean).map((d) => id - d),
      };
      let held = f.held;
      for (const other of this.frames.values()) held += other.held;
      if (held > MAX_HELD) {
        this.frames.clear();
        this.decoderReset();
        return [];
      }
      this.frames.set(id, f);
    }
    const i = v.getUint16(12, true);
    if (buf.length > HEADER + MAX_PAYLOAD || i >= f.shards.length || f.shards[i] || f.data) return [];
    f.shards[i] = buf.subarray(HEADER);
    // Every packet but the last data one is full size.
    if (i !== f.n - 1 || f.n === 1) f.size = f.shards[i].length;
    f.last = Math.max(f.last ?? 0, i);
    f.count++;
    if (f.count >= f.n) this.assemble(f);
    return f.data ? this.decodable() : [];
  }

  // The oldest frame still of use.
  oldest() { return Math.max(this.newest + 1, this.recovery, this.highest - HISTORY); }

  evict() {
    const oldest = this.oldest();
    for (const id of this.frames.keys()) if (id < oldest) this.frames.delete(id);
  }

  assemble(f) {
    const { n, k, blocks, size, shards, length } = f;
    if (!size || length > n * size || length <= (n - 1) * size) return;
    const last = shards[n - 1];
    if (last && last.length < size) {
      shards[n - 1] = new Uint8Array(size);
      shards[n - 1].set(last);
    }
    for (let b = 0; b < blocks; b++) {
      const at = [], par = [];
      for (let i = b; i < n; i += blocks) at.push(i);
      if (at.every((i) => shards[i])) continue;
      for (let j = 0; j < k; j++) par.push(shards[n + j * blocks + b]);
      const data = at.map((i) => shards[i]);
      const lost = data.filter((d) => !d).length;
      if (!recover(data, par, size)) return;
      this.stats.recovered += lost;
      at.forEach((i, j) => { shards[i] = data[j]; });
    }
    f.data = new Uint8Array(length);
    for (let i = 0; i < n; i++) f.data.set(shards[i].subarray(0, Math.min(size, length - i * size)), i * size);
    f.shards.length = 0;
    f.held = length;
  }

  decodable() {
    const out = [];
    for (;;) {
      const f = [...this.frames.values()].filter((f) => f.data && f.id > this.newest &&
        (f.key || (!this.needKey && f.refs.length && f.refs.every((r) => this.fed.has(r))))).sort((a, b) => a.id - b.id)[0];
      if (!f) break;
      if (f.key) {
        this.needKey = false;
        this.fed.clear(); // it replaces every reference
        this.shown.clear();
        this.stats.keyframes++;
        this.stats.keyBytes += f.length;
      }
      if (this.newest) this.stats.skipped += f.id - this.newest - 1;
      this.stats.frames++;
      this.newest = f.id;
      this.fed.add(f.id);
      out.push(f);
    }
    this.evict();
    // Keep references a quiet slot may still hold; ids are tiny.
    if (this.fed.size > 4096) for (const id of this.fed) { this.fed.delete(id); if (this.fed.size <= 2048) break; }
    return out;
  }

  // The decoder returned a frame: only now may the host rely on it.
  confirm(id) {
    if (!this.fed.has(id)) return; // from before a keyframe or reset
    this.decoded = Math.max(this.decoded, id);
    this.shown.add(id);
    if (this.shown.size > 256) for (const old of this.shown) { this.shown.delete(old); if (this.shown.size <= 128) break; }
  }

  // The decoder failed: nothing is usable until a keyframe.
  decoderReset() {
    this.needKey = true;
    this.decoded = 0;
    this.fed.clear();
    this.shown.clear();
  }

  // Frames that won't complete by themselves: something sent later has
  // arrived. An empty list asks for the whole frame.
  missing() {
    const out = [];
    let room = MAX_MISSING;
    // Too far behind to repair, and whatever was sent since may depend on it.
    // The host has dropped it too, so this asks for a frame that doesn't.
    const next = Math.max(this.newest + 1, this.recovery);
    if (next < this.highest - HISTORY) { out.push({ id: next, indexes: [] }); room -= 5; }
    for (let id = this.oldest(); id <= this.highest && out.length < 8 && room >= 7; id++) {
      const f = this.frames.get(id);
      if (f?.data) continue;
      if (!f) { out.push({ id, indexes: [] }); room -= 5; continue; }
      if (id === this.highest && f.last < f.shards.length - 1) continue;
      const indexes = [];
      for (let b = 0; b < f.blocks; b++) {
        const lost = [];
        for (let i = b; i < f.n; i += f.blocks) if (!f.shards[i]) lost.push(i);
        let parity = 0;
        for (let j = 0; j < f.k; j++) if (f.shards[f.n + j * f.blocks + b]) parity++;
        indexes.push(...lost.slice(parity)); // the parity covers the others
      }
      if (!indexes.length) continue;
      out.push({ id, indexes: indexes.slice(0, Math.min(64, (room - 5) >> 1)) });
      room -= 5 + 2 * out.at(-1).indexes.length;
    }
    return out;
  }

  // Builds one feedback datagram, or null if nothing has arrived yet; queue
  // is how many frames await decoding. It repeats what the previous one covered, in case that was lost.
  feedback(now, queue = 0) {
    if (this.top < 0) return null;
    const clock = Math.round(now * 10);
    const missing = this.missing();
    const size = missing.reduce((s, m) => s + 5 + 2 * m.indexes.length, FEEDBACK_HEADER);
    const start = Math.max(this.reported[0], this.top + 1 - ((MAX_FEEDBACK - size) >> 1)), n = this.top - start + 1;
    this.reported = [this.reported[1], this.top + 1];
    if (missing.length) this.stats.requests++;
    const buf = new Uint8Array(size + 2 * n);
    const v = new DataView(buf.buffer);
    buf[0] = FEEDBACK;
    buf[1] = this.needKey ? 1 : 0;
    v.setUint16(2, start & 0xffff, true);
    v.setUint32(4, this.newest, true);
    v.setUint32(8, this.decoded, true);
    for (let i = 0; i < 64; i++) if (this.shown.has(this.decoded - 1 - i)) buf[12 + (i >> 3)] |= 1 << (i & 7);
    const latest = this.arrivals.get(this.top);
    v.setUint32(20, clock, true);
    v.setUint16(24, Math.min(0xffff, Math.max(0, clock - (latest ?? clock))), true);
    v.setUint16(26, n, true);
    buf[28] = missing.length;
    buf[29] = Math.min(255, queue);
    let at = FEEDBACK_HEADER;
    for (let s = start; s <= this.top; s++, at += 2) {
      const t = this.arrivals.get(s);
      v.setUint16(at, t === undefined ? 0xffff : Math.min(0xfffe, Math.max(0, clock - t)), true);
    }
    for (const m of missing) {
      v.setUint32(at, m.id, true);
      buf[at + 4] = m.indexes.length;
      at += 5;
      for (const i of m.indexes) { v.setUint16(at, i, true); at += 2; }
    }
    for (; this.settled < this.reported[0]; this.settled++) {
      if (!this.arrivals.delete(this.settled)) this.stats.lost++;
    }
    return buf;
  }
}

// Probe and configure the same decoder profile, including bit depth.
export const CODECS = {
  VP9: 'vp09.00.51.08', 'VP9-10': 'vp09.02.51.10',
  H264: 'avc1.42e034', VP8: 'vp8',
  'AV1-444': 'av01.1.13M.08.0.000.01.01.01.0', 'AV1-444-10': 'av01.1.13M.10.0.000.01.01.01.0',
  AV1: 'av01.0.13M.08', 'AV1-10': 'av01.0.13M.10',
  H265: 'hev1.1.6.L153.B0', 'H265-10': 'hev1.2.4.L153.B0',
};

// Only decoded pictures wait. The capture clock sets the spacing, and each
// display refresh takes the newest picture due, even after a stalled tab.
export class PlayoutBuffer {
  frames = [];
  bytes = 0;

  constructor(delay, draw, stats) {
    this.delay = delay;
    this.draw = draw;
    this.stats = stats;
  }

  reset() {
    cancelAnimationFrame(this.raf);
    this.raf = this.last = undefined;
    while (this.frames.length) this.take(false);
  }

  take(show) {
    const { image, now, bytes } = this.frames.shift();
    this.bytes -= bytes;
    if (show) this.draw(image, performance.now() - now);
    else { image.close(); this.stats.dropped++; }
  }

  setDelay(delay) {
    this.delay = delay;
    if (!delay) {
      cancelAnimationFrame(this.raf);
      this.render(Infinity);
      this.last = undefined;
    }
  }

  push(image, now) {
    if (!this.delay) return this.draw(image, 0);
    // Signed subtraction handles a wrapping 32-bit capture clock.
    const ts = Math.floor(image.timestamp / 1000);
    const next = this.at + Math.max(0, (ts - this.last) | 0);
    this.at = this.last === undefined || Math.abs(next - now) > this.delay + 100 ? now : next;
    this.last = ts;
    const bytes = image.displayWidth * image.displayHeight * 4;
    this.bytes += bytes;
    this.frames.push({ image, now, bytes, at: this.at });
    // Bound retained decoder surfaces even if refresh callbacks are suspended.
    while (this.frames.length > 1 && (this.bytes > (256 << 20) || this.frames.length > 240)) {
      this.take(false);
      this.delay = Math.min(this.delay, Math.max(1, now - this.frames[0].at));
    }
    this.raf ??= requestAnimationFrame(this.render);
  }

  render = time => {
    this.raf = undefined;
    const until = time - this.delay;
    // A capture just across the refresh boundary can cause a skip followed
    // by an empty refresh. Only catch up once the next frame is clearly due.
    if (this.frames[1]?.at <= until - 5) {
      while (this.frames[1]?.at <= until) this.take(false);
    }
    if (this.frames[0]?.at <= until) this.take(true);
    if (this.frames.length) this.raf = requestAnimationFrame(this.render);
  };
}
