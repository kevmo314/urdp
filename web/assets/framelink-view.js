// Page side of ?transport=dc: video over our own framing, decoded with WebCodecs in a worker and drawn directly to a canvas.

import { CODECS } from './framelink.js';

// Why this browser or page can't use the transport, or '' if it can.
export function unsupported(transport, scope = globalThis) {
  if (transport !== 'dc') return `Unknown transport "${transport}".`;
  if (!scope.isSecureContext) return 'WebCodecs needs HTTPS or localhost.';
  if (!scope.VideoDecoder || !scope.HTMLCanvasElement?.prototype.transferControlToOffscreen) return 'This browser lacks WebCodecs video output.';
  return '';
}

export async function decodableCodecs(fullChroma = false) {
  const checks = await Promise.all(Object.entries(CODECS).map(async ([name, codec]) => {
    if (!fullChroma && name.startsWith('AV1-444')) return false;
    try { return (await VideoDecoder.isConfigSupported({ codec, optimizeForLatency: true })).supported && name; } catch { return false; }
  }));
  return checks.filter(Boolean);
}

export class FrameLinkView {
  // onclose(message, retry) runs if the link ends or never shows a picture.
  // retry is false if WebRTC should be used instead.
  constructor(pc, transport, onclose) {
    this.transport = transport;
    this.canvas = document.createElement('canvas');
    this.canvas.width = this.canvas.height = 0;
    this.worker = new Worker('/assets/framelink-worker.js', { type: 'module' });
    this.worker.onmessage = ({ data }) => {
      if (data.width) {
        this.width = data.width;
        this.height = data.height;
        this.onresize();
      }
      if (data.closed) onclose(data.closed, !!this.width && !data.broken);
      if (data.stats) this.resolve?.(data.stats);
    };
    this.worker.onerror = () => onclose('The video worker failed.', false);
    try {
      // A channel can only move to a worker right after it's created.
      // One retransmission, not none: with none, the host's SCTP gives every
      // packet up as it's sent and says so after each acknowledgement, which
      // the browser acknowledges at once. That echo can fill a slow link.
      const channel = pc.createDataChannel('video', { ordered: false, maxRetransmits: 1, priority: 'high' });
      this.worker.postMessage({ channel }, [channel]);
    } catch (e) {
      this.close();
      throw e;
    }
  }

  // Starts decoding, with the host's answer.
  start({ codec }, delay = 0) {
    this.codec = codec;
    const canvas = this.canvas.transferControlToOffscreen();
    this.worker.postMessage({ codec, canvas, delay }, [canvas]);
  }

  setDelay(delay) { this.worker.postMessage({ delay }); }

  // Shaped like an inbound-rtp report, for the statistics panel.
  async stats() {
    const s = await Promise.race([
      new Promise((resolve) => { this.resolve = resolve; this.worker.postMessage({ stats: true }); }),
      new Promise((resolve) => setTimeout(resolve, 500)),
    ]);
    if (!s) return;
    return {
      type: 'inbound-rtp', kind: 'video', timestamp: s.now, codec: `${this.codec}/${this.transport}`,
      framesDecoded: s.decoded, framesRendered: s.rendered, framesReceived: s.frames, framesDropped: s.dropped ?? 0, keyFramesDecoded: s.keyframes,
      frameWidth: s.width, frameHeight: s.height, bytesReceived: s.bytes, packetsLost: s.lost,
      nackCount: s.requests, pliCount: s.errors, fecPacketsReceived: s.recovered, retransmittedPacketsReceived: 0,
      jitterBufferDelay: s.waitMs / 1000, jitterBufferEmittedCount: s.rendered, totalDecodeTime: s.decodeMs / 1000,
      totalProcessingDelay: (s.waitMs + s.decodeMs) / 1000, skippedFrames: s.skipped, keyBytes: s.keyBytes,
    };
  }

  close() {
    this.worker.terminate();
    this.canvas.remove();
  }
}
