import { gatheringComplete } from './peer.js';

// The host drops a session 9s after the last packet it gets from us.
const SESSION_MS = 9000;
// Even with a still screen and no audio, the host checks the path every 2s.
const SILENCE_MS = 3000;

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// listener returns a function that reports whether anything has arrived from
// the host since it was last called.
function listener(pc) {
  const seen = new Map();
  return async () => {
    let heard = false;
    (await pc.getStats()).forEach((s) => {
      if (s.type !== 'candidate-pair') return;
      const n = (s.bytesReceived || 0) + (s.requestsReceived || 0) + (s.responsesReceived || 0);
      if (n > (seen.get(s.id) || 0)) heard = true;
      seen.set(s.id, n);
    });
    return heard;
  };
}

// watchSilence calls lost when the host goes quiet. Browsers take 5s or more
// to report that as "disconnected".
export async function watchSilence(pc, { current, lost }) {
  const heard = listener(pc);
  let last = performance.now();
  while (current()) {
    if (await heard()) last = performance.now();
    else if (performance.now() - last > SILENCE_MS) {
      await lost();
      last = performance.now();
    }
    await sleep(500);
  }
}

// restartICE looks for a new network path for pc's session, retrying while
// the network is down. It resolves to false once the session can't be saved.
export async function restartICE(pc, token, { offerSDP, current }) {
  const end = performance.now() + SESSION_MS;
  const heard = listener(pc);
  await heard();
  while (current() && performance.now() < end) {
    const offer = await pc.createOffer({ iceRestart: true });
    const gathered = gatheringComplete(pc, true);
    await pc.setLocalDescription({ type: 'offer', sdp: offerSDP(offer.sdp) });
    await gathered;
    if (!current()) return false;
    const { type, sdp } = pc.localDescription;
    let answer;
    try {
      const res = await fetch('/api/restart', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ type, sdp, restart: token }),
        signal: AbortSignal.timeout(1500),
      });
      if (!res.ok) return false;
      answer = await res.json();
    } catch {
      await sleep(250); // no route to the host yet
      continue;
    }
    await pc.setRemoteDescription(answer);
    // The connection state can still describe the old path, so listen.
    for (let i = 0; i < 30 && current(); i++) {
      if (await heard()) return true;
      await sleep(100);
    }
  }
  return false;
}
