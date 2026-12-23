// Receives, decodes and outputs video away from the page's main thread.
import { FrameReceiver } from './framelink.js';

const CODECS = { VP8: 'vp8', VP9: 'vp09.00.51.08', H264: 'avc1.42e034', AV1: 'av01.0.13M.08', H265: 'hev1.1.6.L153.B0' };
const rx = new FrameReceiver();
let decoder, codec, output, send, lastFeedback = 0, timer, closed = false;
const pending = new Map(); // chunk timestamp → when it was complete
const stats = { decoded: 0, decodeMs: 0, waitMs: 0, errors: 0, dropped: 0, width: 0, height: 0 };

function fail(message) {
  if (closed) return;
  closed = true;
  postMessage({ closed: message });
}

// Show the newest picture; never let the page's sink build a queue.
let writing, waiting;
async function show(frame) {
  if (writing) {
    if (waiting) { waiting.close(); stats.dropped++; }
    waiting = frame;
    return;
  }
  writing = true;
  for (let f = frame; f; f = waiting, waiting = undefined) {
    try { await output.write(f); } catch { f.close(); }
  }
  writing = false;
}

function configure() {
  decoder = new VideoDecoder({
    output(frame) {
      const started = pending.get(frame.timestamp);
      if (started !== undefined) {
        stats.decodeMs += performance.now() - started;
        pending.delete(frame.timestamp);
      }
      stats.decoded++;
      stats.width = frame.displayWidth;
      stats.height = frame.displayHeight;
      show(frame);
    },
    error() {
      stats.errors++;
      if (stats.errors > 20) return fail('The video decoder keeps failing.');
      pending.clear();
      rx.decoderReset();
      configure();
      feedback();
    },
  });
  // No description: H.264 and H.265 arrive as Annex B with parameter sets.
  decoder.configure({ codec: CODECS[codec], optimizeForLatency: true });
}

function feedback() {
  clearTimeout(timer);
  timer = undefined;
  const b = rx.feedback(performance.now());
  lastFeedback = performance.now();
  if (b) send(b);
}

function receive(data) {
  const now = performance.now();
  const frames = rx.receive(new Uint8Array(data.buffer ?? data, data.byteOffset ?? 0, data.byteLength), now);
  for (const f of frames) {
    stats.waitMs += now - f.first;
    // Frame ids are unique and increasing; capture times might not be.
    const timestamp = f.id * 1000;
    pending.set(timestamp, now);
    decoder.decode(new EncodedVideoChunk({ type: f.key ? 'key' : 'delta', timestamp, data: f.data }));
  }
  // Report at once when a frame is ready or something is missing, but bound
  // the rate. Otherwise batch. Keep the work per packet small: time spent
  // here delays the arrival times of the packets behind it.
  if (now - lastFeedback > 4 && (frames.length || rx.gap)) feedback();
  else timer ??= setTimeout(feedback, 5);
}

// While a frame is incomplete keep saying so; the host rate-limits repairs.
setInterval(() => {
  if (!closed && send && performance.now() - lastFeedback > 10 && (rx.needKey || rx.missing().length)) feedback();
}, 10);

async function openWebTransport({ url, hash }) {
  const wt = new WebTransport(url, {
    serverCertificateHashes: [{ algorithm: 'sha-256', value: Uint8Array.from(atob(hash), (c) => c.charCodeAt(0)) }],
    congestionControl: 'low-latency',
  });
  await wt.ready;
  const writer = (wt.datagrams.createWritable?.() ?? wt.datagrams.writable).getWriter();
  send = (b) => writer.write(b).catch(() => {});
  wt.closed.then(() => fail('Connection closed.'), () => fail('Connection lost.'));
  const reader = wt.datagrams.readable.getReader();
  postMessage({ open: true });
  (async () => {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return;
      receive(value);
    }
  })().catch(() => {});
}

function openChannel(dc) {
  dc.binaryType = 'arraybuffer';
  send = (b) => { if (dc.readyState === 'open') dc.send(b); };
  dc.onmessage = (e) => receive(e.data);
  dc.onclose = () => fail('Connection closed.');
  dc.onopen = () => postMessage({ open: true });
  if (dc.readyState === 'open') dc.onopen();
}

onmessage = async ({ data }) => {
  if (data.stats) {
    return postMessage({ stats: { ...stats, ...rx.stats, queue: decoder?.decodeQueueSize ?? 0, now: performance.now() } });
  }
  if (data.channel) return openChannel(data.channel);
  codec = data.codec;
  output = data.writable.getWriter();
  configure();
  if (data.url) openWebTransport(data).catch((e) => fail(`Could not connect: ${e.message}`));
};
