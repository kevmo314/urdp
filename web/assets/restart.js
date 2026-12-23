import { gatheringComplete } from './peer.js';

// The host drops a session 9s after the last packet it gets from us.
const SESSION_MS = 9000;
// Even with a still screen and no audio, the host checks the path every 2s.
const SILENCE_MS = 3000;
// Ask again this often. The browser may have reused an HTTP connection that
// died with the old network, or the host may still be waiting for STUN.
const REPEAT_MS = 1500;

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// listener returns a function that reports whether anything has arrived from
// the host on the path in use since it was last called. Checks on other
// candidate pairs don't count. Given a ufrag, neither does an older path.
export function listener(pc, ufrag) {
  const seen = new Map();
  return async () => {
    const stats = await pc.getStats();
    let selected;
    stats.forEach((s) => { if (s.type === 'transport') selected ||= s.selectedCandidatePairId; });
    let heard = false;
    stats.forEach((s) => {
      if (s.type !== 'candidate-pair') return;
      const n = (s.bytesReceived || 0) + (s.requestsReceived || 0) + (s.responsesReceived || 0);
      const more = n > (seen.get(s.id) ?? 0);
      seen.set(s.id, n);
      // Firefox marks the pair instead of naming it in the transport.
      if (selected ? s.id !== selected : !s.selected) return;
      const local = stats.get(s.localCandidateId)?.usernameFragment;
      if (ufrag && (s.state !== 'succeeded' || (local && local !== ufrag))) return;
      if (more) heard = true;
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

// post repeats a request until the host answers one, and throws once all of
// them have failed. The host applies a repeated offer only once.
async function post(body, end) {
  const abort = new AbortController();
  const ask = async () => {
    const res = await fetch('/api/restart', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body,
      signal: abort.signal,
    });
    if (res.status === 429) throw Error('too soon');
    return { answer: res.ok && await res.json() };
  };
  const asks = [];
  try {
    while (performance.now() < end) {
      asks.push(ask());
      const res = await Promise.race([Promise.any(asks), sleep(Math.min(REPEAT_MS, end - performance.now()))]);
      if (res) return res.answer;
    }
    throw Error('no reply');
  } finally {
    abort.abort();
    Promise.allSettled(asks);
  }
}

// restartICE looks for a new network path for pc's session, retrying while
// the network is down. It resolves to false once the session can't be saved.
// nextResume numbers each offer; see the host's session.restart.
export async function restartICE(pc, token, { offerSDP, current, nextResume }) {
  const end = performance.now() + SESSION_MS;
  while (current() && performance.now() < end) {
    const offer = await pc.createOffer({ iceRestart: true });
    const gathered = gatheringComplete(pc, true);
    await pc.setLocalDescription({ type: 'offer', sdp: offerSDP(offer.sdp) });
    await gathered;
    if (!current()) return false;
    const { type, sdp } = pc.localDescription;
    let answer;
    try {
      answer = await post(JSON.stringify({ type, sdp, restart: token, resume: nextResume() }), end);
    } catch {
      await sleep(250); // no route to the host yet
      continue;
    }
    if (!answer) return false;
    await pc.setRemoteDescription(answer);
    // The connection state can still describe the old path, so listen.
    const heard = listener(pc, /^a=ice-ufrag:(\S+)/m.exec(sdp)?.[1]);
    await heard();
    for (let i = 0; i < 30 && current(); i++) {
      await sleep(100);
      if (await heard()) return true;
    }
  }
  return false;
}
