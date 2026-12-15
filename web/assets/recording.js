// RFC 2198 headers describe the redundant blocks before the primary Opus
// packet. The browser may instead supply plain Opus after RED recovery.
export function primaryOpus(bytes) {
  let offset = 0, skip = 0;
  while (bytes[offset] & 128) {
    skip += ((bytes[offset + 2] & 3) << 8) | bytes[offset + 3];
    offset += 4;
  }
  if (offset + 1 + skip >= bytes.length) throw new Error('Invalid RED audio packet');
  return bytes.subarray(offset + 1 + skip);
}

// Each SSRC starts at an independent random RTP timestamp. Anchor the first
// packet to the recording clock, then use media time, including across wraps.
export function mediaClock(hz) {
  let last, ticks = 0, origin;
  return (timestamp, elapsed) => {
    if (last === undefined) origin = elapsed;
    else {
      const delta = (timestamp - last) | 0;
      if (delta <= 0) return null;
      ticks += delta;
    }
    last = timestamp;
    return origin + ticks / hz;
  };
}

const codecs = {
  h264: ['avc', 'avc1.42001f'], h265: ['hevc', 'hev1.1.6.L93.B0'],
  av1: ['av1', 'av01.0.08M.08'], vp8: ['vp8', 'vp8'], vp9: ['vp9', 'vp09.00.10.08'],
};

export async function createRecording(first, audio) {
  const { Output, StreamTarget, Mp4OutputFormat,
    EncodedVideoPacketSource, EncodedAudioPacketSource, EncodedPacket } = await import('./vendor/muxer.js');
  const [codec, name] = codecs[first.codec] || [];
  if (!codec) throw new Error('Unsupported recording codec');
  // The muxer reads AVC/HEVC configuration from the Annex B keyframe.
  const format = new Mp4OutputFormat({ fastStart: false });
  // Blob slices allow the muxer to patch headers and indexes without
  // retaining a JS array of frames or allocating the whole file at stop.
  let file = new Blob();
  const target = new StreamTarget(new WritableStream({
    write({ position, data }) {
      const gap = Math.max(0, position - file.size);
      file = new Blob([file.slice(0, position), new Uint8Array(gap), data,
        file.slice(position + data.byteLength)], { type: format.mimeType });
    },
  }), { chunked: true, chunkSize: 2 ** 20 });
  const output = new Output({ format, target });
  const videoSource = new EncodedVideoPacketSource(codec);
  const audioSource = audio && new EncodedAudioPacketSource('opus');
  output.addVideoTrack(videoSource);
  if (audioSource) output.addAudioTrack(audioSource);
  await output.start();

  const videoTime = mediaClock(90000), audioTime = mediaClock(48000);
  let videoConfig = { decoderConfig: { codec: name, codedWidth: first.width, codedHeight: first.height } };
  // Specify zero Opus pre-skip because the encoder is already running.
  const description = new Uint8Array([ ...new TextEncoder().encode('OpusHead'),
    1, 2, 0, 0, 0x80, 0xbb, 0, 0, 0, 0, 0 ]);
  let audioConfig = { decoderConfig: { codec: 'opus', sampleRate: 48000, numberOfChannels: 2, description } };
  let pending;
  async function flushVideo(duration) {
    await videoSource.add(new EncodedPacket(pending.bytes, pending.type, pending.time, duration), videoConfig);
    videoConfig = undefined;
  }
  return {
    async add(frame) {
      const elapsed = (frame.arrival - first.arrival) / 1000;
      const time = (frame.video ? videoTime : audioTime)(frame.timestamp, Math.max(0, elapsed));
      if (time === null) return;
      if (frame.video) {
        if (pending) await flushVideo(time - pending.time);
        pending = { ...frame, time };
      } else if (audioSource) {
        const bytes = frame.codec === 'red' ? primaryOpus(frame.bytes) : frame.bytes;
        await audioSource.add(new EncodedPacket(bytes, 'key', time, 0.010), audioConfig);
        audioConfig = undefined;
      }
    },
    async finish(end) {
      if (pending) {
        // A static desktop can go seconds between frames.
        await flushVideo(Math.max(0.001, (end - first.arrival) / 1000 - pending.time));
      }
      await output.finalize();
      return { file, extension: format.fileExtension };
    },
  };
}
