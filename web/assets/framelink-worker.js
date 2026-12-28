// Receives, decodes and outputs video away from the page's main thread.
import { FrameReceiver, CODECS, PlayoutBuffer } from './framelink.js';

const rx = new FrameReceiver();
let decoder, playout, codec, output, send, lastFeedback = 0, timer, closed = false;
let early = []; // packets that arrived before the codec was known
let failures = []; // when the decoder failed in the last minute
const pending = new Map(); // capture timestamp → reference id and decode start
const stats = { decoded: 0, rendered: 0, decodeMs: 0, waitMs: 0, errors: 0, dropped: 0, width: 0, height: 0 };

// broken: trying again won't help, so use WebRTC even if this worked before.
function fail(message, broken = false) {
  if (closed) return;
  closed = true;
  playout?.reset();
  postMessage({ closed: message, broken });
}

function draw(image, wait) {
  const { displayWidth: w, displayHeight: h } = image;
  if (w !== stats.width || h !== stats.height) {
    output.canvas.width = stats.width = w;
    output.canvas.height = stats.height = h;
    postMessage({ width: w, height: h });
  }
  try { output.drawImage(image, 0, 0); }
  finally { image.close(); }
  stats.waitMs += wait;
  stats.rendered++;
}

function configure() {
  decoder = new VideoDecoder({
    output(frame) {
      const now = performance.now();
      const { id, started } = pending.get(frame.timestamp);
      pending.delete(frame.timestamp);
      stats.decodeMs += now - started;
      stats.decoded++;
      rx.confirm(id);
      report(false);
      playout.push(frame, now);
    },
    error() {
      stats.errors++;
      const now = performance.now();
      failures = failures.filter((t) => now - t < 60000);
      if (failures.push(now) > 20) return fail('The video decoder keeps failing.', true);
      pending.clear();
      playout.reset();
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
  for (const { id, ts, key, data } of frames) {
    // WebCodecs takes microseconds. Distinguish captures in the same millisecond.
    let timestamp = ts * 1000;
    while (pending.has(timestamp)) timestamp++;
    pending.set(timestamp, { id, started: performance.now() });
    decoder.decode(new EncodedVideoChunk({ type: key ? 'key' : 'delta', timestamp, data }));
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
  if (!data.canvas) return playout?.setDelay(data.delay);
  playout = new PlayoutBuffer(data.delay, draw, stats);
  codec = data.codec;
  output = data.canvas.getContext('2d', { alpha: false });
  if (!output) return fail('Could not create the video canvas.', true);
  configure();
  for (const [packet, at] of early) receive(packet, at);
  early = undefined;
  setTimeout(() => { if (!stats.decoded) fail('No video arrived.'); }, 10000);
};
