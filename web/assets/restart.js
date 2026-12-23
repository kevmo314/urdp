import { gatheringComplete, iceUfrag } from './peer.js';

// The host drops a session 9s after the last packet it gets from us.
const SESSION_MS = 9000;
// Even with a still screen and no audio, the host checks the path every 2s.
const SILENCE_MS = 3000;
// Ask again this often. The browser may have reused an HTTP connection that
// died with the old network, or the host may still be waiting for STUN.
const REPEAT_MS = 1500;

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

const received = (s) => (s.bytesReceived || 0) + (s.requestsReceived || 0) + (s.responsesReceived || 0);

// watchSilence calls lost when nothing arrives from the host on any path.
// Browsers take 5s or more to report that as "disconnected".
export async function watchSilence(pc, { current, lost }) {
  let last, seen = new Map();
  while (current()) {
    // Compare each pair by itself: the browser drops pairs, and their counts.
    const counts = new Map();
    let arrived = false;
    (await pc.getStats()).forEach((s) => {
      if (s.type !== 'candidate-pair') return;
      counts.set(s.id, received(s));
      if (received(s) > (seen.get(s.id) ?? 0)) arrived = true;
    });
    if (!current()) return;
    seen = counts;
    if (arrived || last === undefined) {
      last = performance.now();
    } else if (performance.now() - last > SILENCE_MS) {
      await lost();
      last = undefined;
    }
    await sleep(500);
  }
}

// pathFinder returns a function that reports whether data has arrived on a
// working path of the restart with the given ufrag. The connection state, and
// the pairs in old, can still describe the previous path.
export function pathFinder(pc, ufrag, old) {
  return async () => {
    const stats = await pc.getStats();
    let selected, found = false;
    stats.forEach((s) => { if (s.type === 'transport') selected ||= s.selectedCandidatePairId; });
    stats.forEach((s) => {
      if (s.type !== 'candidate-pair' || s.state !== 'succeeded' || !received(s)) return;
      // Not every browser names the selected pair in the transport.
      if (selected ? s.id !== selected : !(s.selected ?? s.nominated)) return;
      const local = stats.get(s.localCandidateId)?.usernameFragment;
      if (local && ufrag ? local === ufrag : !old.has(s.id)) found = true;
    });
    return found;
  };
}

// post repeats a request until the host answers one, and throws once all of
// them have failed. The host applies a repeated offer only once.
async function post(body, end, current) {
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
    while (current() && performance.now() < end) {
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
export async function restartICE(pc, token, { offerSDP, current, nextAttempt }) {
  const end = performance.now() + SESSION_MS;
  while (current() && performance.now() < end) {
    const old = new Set();
    (await pc.getStats()).forEach((s) => { if (s.type === 'candidate-pair') old.add(s.id); });
    const offer = await pc.createOffer({ iceRestart: true });
    const ufrag = iceUfrag(offer.sdp);
    const gathered = gatheringComplete(pc, ufrag);
    await pc.setLocalDescription({ type: 'offer', sdp: offerSDP(offer.sdp) });
    await gathered;
    if (!current()) return false;
    const { type, sdp } = pc.localDescription;
    let answer;
    try {
      answer = await post(JSON.stringify({ type, sdp, restart: token, attempt: nextAttempt() }), end, current);
    } catch {
      await sleep(250); // no route to the host yet
      continue;
    }
    if (!answer || !current()) return false;
    await pc.setRemoteDescription(answer);
    const connected = pathFinder(pc, ufrag, old);
    for (let i = 0; i < 30 && current(); i++) {
      await sleep(100);
      if (await connected()) return true;
    }
  }
  return false;
}
