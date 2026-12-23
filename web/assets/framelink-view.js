// Page side of ?transport=wt and ?transport=dc: video over our own framing,
// decoded with WebCodecs in a worker and shown in the usual <video>.

const NAMES = { VP9: 'vp09.00.51.08', H264: 'avc1.42e034', AV1: 'av01.0.13M.08', VP8: 'vp8', H265: 'hev1.1.6.L153.B0' };

// Why this browser or page can't use the transport, or '' if it can.
export function unsupported(transport, scope = globalThis) {
  if (!['wt', 'dc'].includes(transport)) return `Unknown transport "${transport}".`;
  if (!scope.isSecureContext) return 'WebCodecs needs HTTPS or localhost.';
  if (!scope.VideoDecoder || !scope.MediaStreamTrackGenerator) return 'This browser lacks WebCodecs video output.';
  if (transport === 'wt' && !scope.WebTransport) return 'This browser lacks WebTransport.';
  return '';
}

export async function decodableCodecs() {
  const checks = await Promise.all(Object.entries(NAMES).map(async ([name, codec]) => {
    try { return (await VideoDecoder.isConfigSupported({ codec, optimizeForLatency: true })).supported && name; } catch { return false; }
  }));
  return checks.filter(Boolean);
}

export class FrameLinkView {
  // onclose(message) runs if the link ends or can't be opened.
  constructor(pc, transport, onclose) {
    this.transport = transport;
    this.worker = new Worker('/assets/framelink-worker.js', { type: 'module' });
    this.generator = new MediaStreamTrackGenerator({ kind: 'video' });
    this.opened = false;
    this.worker.onmessage = ({ data }) => {
      if (data.open) this.opened = true;
      if (data.closed) onclose(data.closed, this.opened);
      if (data.stats) this.resolve?.(data.stats);
    };
    this.worker.onerror = () => onclose('The video worker failed to start.', this.opened);
    if (transport === 'dc') {
      // A channel can only move to a worker right after it's created.
      const channel = pc.createDataChannel('video', { ordered: false, maxRetransmits: 0, priority: 'high' });
      this.worker.postMessage({ channel }, [channel]);
    }
  }

  get stream() { return new MediaStream([this.generator]); }

  // Starts with the host's answer. Its certificate hash came through the
  // page's own origin, which is why it can be trusted.
  start({ codec, port, host, hash, token }) {
    this.codec = codec;
    const { writable } = this.generator;
    if (location.hostname !== 'localhost' || !host) host = location.hostname;
    else if (host.includes(':')) host = `[${host}]`;
    const url = this.transport === 'wt' ? `https://${host}:${port}/wt?token=${encodeURIComponent(token)}` : undefined;
    this.worker.postMessage({ codec, url, hash, writable }, [writable]);
  }

  // Shaped like an inbound-rtp report, for the statistics panel.
  async stats() {
    const s = await Promise.race([
      new Promise((resolve) => { this.resolve = resolve; this.worker.postMessage({ stats: true }); }),
      new Promise((resolve) => setTimeout(resolve, 500)),
    ]);
    if (!s) return;
    return {
      type: 'inbound-rtp', kind: 'video', timestamp: s.now, codec: `${this.codec}/${this.transport}`,
      framesDecoded: s.decoded, framesReceived: s.frames, framesDropped: s.dropped ?? 0, keyFramesDecoded: s.keyframes,
      frameWidth: s.width, frameHeight: s.height, bytesReceived: s.bytes, packetsLost: s.lost,
      nackCount: s.requests, pliCount: s.errors, fecPacketsReceived: s.recovered, retransmittedPacketsReceived: 0,
      jitterBufferDelay: s.waitMs / 1000, jitterBufferEmittedCount: s.frames, totalDecodeTime: s.decodeMs / 1000,
      totalProcessingDelay: (s.waitMs + s.decodeMs) / 1000, skippedFrames: s.skipped, keyBytes: s.keyBytes,
    };
  }

  close() {
    this.worker.terminate();
    this.generator.stop();
  }
}
