import { createRecording } from './recording.js';

let receiver, session;

function fail(recording, error) {
  if (session !== recording) return;
  session = null;
  self.postMessage({ error: error.message });
}

function capture(frame, video) {
  const current = session;
  if (!current || current.stopping) return;
  if (!current.output && (!video || frame.type !== 'key')) return;
  if (!video && !current.audio) return;
  const meta = frame.getMetadata();
  const packet = {
    video, type: frame.type, timestamp: meta.rtpTimestamp ?? frame.timestamp,
    codec: (meta.mimeType || current[video ? 'video' : 'audio']).split('/').pop().toLowerCase(),
    width: meta.width || current.width, height: meta.height || current.height,
    arrival: performance.now(), bytes: new Uint8Array(frame.data.slice(0)),
  };
  if (!current.output) {
    current.output = createRecording(packet, current.audio);
    self.postMessage({ started: true });
  }
  // Mux in arrival order without ever blocking delivery to the decoder.
  current.writes = current.writes.then(async () => {
    if (session === current) await (await current.output).add(packet);
  }).catch(error => fail(current, error));
}

self.onrtctransform = ({ transformer }) => {
  const video = transformer.options === 'video';
  if (video) receiver = transformer;
  transformer.readable.pipeThrough(new TransformStream({
    transform(frame, controller) {
      if (session) {
        try { capture(frame, video); } catch (error) { fail(session, error); }
      }
      controller.enqueue(frame);
    },
  })).pipeTo(transformer.writable).catch(error => {
    if (session && !session.stopping) fail(session, error);
  });
};

self.onmessage = async ({ data }) => {
  if (data.start) {
    const recording = session = { ...data, writes: Promise.resolve() };
    // The host sends keyframes only on demand, and a request can be lost:
    // repeat until one arrives. Some browsers can't ask from here.
    const ask = () => {
      if (session !== recording || recording.output || recording.stopping) return clearInterval(timer);
      if (receiver?.sendKeyFrameRequest) receiver.sendKeyFrameRequest().catch(() => {});
      else self.postMessage({ needKeyframe: true });
    };
    const timer = setInterval(ask, 1000);
    ask();
    return;
  }
  const current = session;
  if (!current || current.stopping) return;
  current.stopping = true;
  const end = performance.now();
  try {
    await current.writes;
    if (session !== current) return;
    const result = current.output ? await (await current.output).finish(end) : {};
    session = null;
    self.postMessage({ stopped: true, ...result });
  } catch (error) { fail(current, error); }
};
