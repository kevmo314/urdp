// Receives, decodes and outputs video away from the page's main thread.
import { FrameReceiver } from './framelink.js';

const CODECS = { VP8: 'vp8', VP9: 'vp09.00.51.08', H264: 'avc1.42e034', AV1: 'av01.0.13M.08', H265: 'hev1.1.6.L153.B0' };
const rx = new FrameReceiver();
let decoder, codec, output, send, lastFeedback = 0, timer, closed = false;
let early = []; // packets that arrived before the codec was known
let failures = []; // when the decoder failed in the last minute
const pending = new Map(); // chunk timestamp → when it was complete
const stats = { decoded: 0, decodeMs: 0, waitMs: 0, errors: 0, dropped: 0, width: 0, height: 0 };

// broken: trying again won't help, so use WebRTC even if this worked before.
function fail(message, broken = false) {
  if (closed) return;
  closed = true;
  postMessage({ closed: message, broken });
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
    try {
      await output.write(f);
    } catch {
      f.close();
      fail('The video output failed.', true);
    }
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
      if (!stats.decoded++) postMessage({ open: true });
      rx.confirm(frame.timestamp / 1000);
      stats.width = frame.displayWidth;
      stats.height = frame.displayHeight;
      show(frame);
      report(false);
    },
    error() {
      stats.errors++;
      const now = performance.now();
      failures = failures.filter((t) => now - t < 60000);
      if (failures.push(now) > 20) return fail('The video decoder keeps failing.', true);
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
  if (closed) return;
  const b = rx.feedback(performance.now(), decoder.decodeQueueSize);
  lastFeedback = performance.now();
  if (b) send(b);
}

// Report at once when it's urgent or the last one was a while ago, but bound
// the rate. Otherwise batch.
function report(urgent) {
  if (closed) return;
  const since = performance.now() - lastFeedback;
  if (since > (urgent ? 4 : 8)) feedback();
  else timer ??= setTimeout(feedback, 5);
}

function receive(data, now = performance.now()) {
  if (closed) return;
  if (!decoder) return early.push([data, now]);
  const frames = rx.receive(new Uint8Array(data.buffer ?? data, data.byteOffset ?? 0, data.byteLength), now);
  for (const f of frames) {
    stats.waitMs += now - f.first;
    // Frame ids are unique and increasing; capture times might not be.
    const timestamp = f.id * 1000;
    pending.set(timestamp, now);
    decoder.decode(new EncodedVideoChunk({ type: f.key ? 'key' : 'delta', timestamp, data: f.data }));
  }
  // A finished frame is reported once it's decoded. Keep the work per packet
  // small: time spent here delays the arrival times of the packets behind it.
  if (rx.gap) report(true);
  else timer ??= setTimeout(feedback, 5);
}

// While a frame is incomplete or the decoder is behind keep saying so; the
// host rate-limits repairs.
setInterval(() => {
  if (!closed && decoder && performance.now() - lastFeedback > 10 && (rx.needKey || decoder.decodeQueueSize || rx.missing().length)) feedback();
}, 10);

function openChannel(dc) {
  dc.binaryType = 'arraybuffer';
  send = (b) => { if (dc.readyState === 'open') dc.send(b); };
  dc.onmessage = (e) => receive(e.data);
  dc.onclose = () => fail('Connection closed.');
}

onmessage = ({ data }) => {
  if (data.stats) {
    return postMessage({ stats: { ...stats, ...rx.stats, queue: decoder?.decodeQueueSize ?? 0, now: performance.now() } });
  }
  if (data.channel) return openChannel(data.channel);
  codec = data.codec;
  output = data.writable.getWriter();
  configure();
  for (const [packet, at] of early) receive(packet, at);
  early = undefined;
  setTimeout(() => { if (!stats.decoded) fail('No video arrived.'); }, 10000);
};
