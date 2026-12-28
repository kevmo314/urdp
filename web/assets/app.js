// urdp web client: receives the stream and forwards input.

import { clientSize, popupSize } from './sizing.js';
import { setupClipboard } from './clipboard.js';
import { setupRecorder } from './recorder.js';
import { setupHUD } from './hud.js';
import { setupMobile } from './mobile.js';
import { gatheringComplete, gamepadChannels } from './peer.js';
import { restartICE, watchSilence } from './restart.js';
import { GamepadForwarder } from './gamepads.js';
import { FrameLinkView, decodableCodecs, unsupported } from './framelink-view.js';
import { inputChannels, LostKeys } from './input.js';

const video = document.getElementById('video');
const display = document.getElementById('display');
const gate = document.getElementById('gate');
const hud = document.getElementById('hud');
const statsEl = document.getElementById('stats');
const sourcesEl = document.getElementById('sources');
const statusEl = document.getElementById('status');

// "/" streams the desktop, "/display<N>" one monitor, "/<window-id>" one window.
let source = decodeURIComponent(location.pathname.replace(/^\/+|\/+$/g, ''));

const audioEl = new Audio();
const enableAudio = document.getElementById('enable-audio');
function playAudio() {
  audioEl.play().then(() => { enableAudio.hidden = true; }).catch(e => {
    if (e.name === 'NotAllowedError') enableAudio.hidden = false;
  });
}
enableAudio.onclick = playAudio;
let pc, input, inputSender, move, pads, padButtons, micSender, camSender;
// ?transport=dc receives video outside WebRTC (experimental). Any
// failure to open it falls back to WebRTC for the rest of the visit.
let transport = new URLSearchParams(location.search).get('transport') ?? '';
if (transport === 'webrtc') transport = '';
let link, fallback;
function fallBack(reason) {
  fallback = `${reason} Using WebRTC.`;
  console.warn(`transport=${transport}: ${reason}`);
  notify(fallback);
  transport = '';
}

function toast(msg) {
  statusEl.textContent = msg;
  statusEl.hidden = !msg;
}

async function connect() {
  link?.close();
  link = undefined;
  const reason = transport && unsupported(transport);
  if (reason) fallBack(reason);
  const conn = pc = new RTCPeerConnection({ bundlePolicy: 'max-bundle' });
  // A newer attempt may start while this one waits. It then owns link and
  // transport, so this one may only clean up after itself.
  const run = { transport, current: () => conn === pc };
  try {
    await negotiate(conn, run);
  } catch (e) {
    // First, or closing the connection looks like the link failing.
    run.view?.close();
    if (link === run.view) link = undefined;
    conn.close();
    if (!run.current()) return;
    if (run.transport && !transport) return reconnect(); // fell back
    throw e;
  }
}

// Smooth mode leaves out the zero playout-delay extension so the
// browser's jitter buffer can even out frames that arrive in clumps.
function offerSDP(sdp) {
  return smooth ? sdp.replace(/^a=extmap:\d+ http:\/\/www\.webrtc\.org\/experiments\/rtp-hdrext\/playout-delay\r?\n/gm, '') : sdp;
}

async function negotiate(pc, run) {
  const { transport } = run;
  const check = () => { if (!run.current()) throw new Error('superseded'); };
  const receivers = (transport ? ['audio'] : ['video', 'audio']).map(kind => pc.addTransceiver(kind, { direction: 'recvonly' }).receiver);
  recorder.attach(pc, receivers, reconnect);
  // The viewer's mic and camera, sent to the host's virtual devices. They
  // start empty; toggling swaps tracks in without renegotiating.
  micSender = pc.addTransceiver('audio', { direction: 'sendonly' }).sender;
  const camTx = pc.addTransceiver('video', { direction: 'sendonly' });
  const vp8 = RTCRtpSender.getCapabilities?.('video')?.codecs.filter((c) => /vp8|rtx/i.test(c.mimeType));
  if (vp8?.length) camTx.setCodecPreferences(vp8); // the host decodes VP8
  camSender = camTx.sender;
  for (const [sender, track] of [[micSender, micTrack], [camSender, camTrack]]) {
    if (track) sender.replaceTrack(track);
  }
  if (transport) {
    let view;
    try {
      view = link = run.view = new FrameLinkView(pc, transport, (message, retry) => {
        if (link !== view) return;
        run.failed = message;
        if (!retry) fallBack(message);
        if (pc === window.urdpPC) reconnect();
      });
    } catch (e) {
      fallBack('Could not start the video worker.');
      throw e;
    }
    video.srcObject = null;
    display.append(view.canvas);
    view.onresize = applyScale;
  }
  padError = undefined;
  ({ buttons: padButtons, motion: pads } = gamepadChannels(pc));
  gamepads.bind(pads, padButtons);
  statsChannel = pc.createDataChannel('stats', { ordered: false, maxRetransmits: 0, priority: 'very-low' });
  const channels = inputChannels(pc, () => {
    // Closing the connection closes the channels too. Only recover from losing
    // them on the live one.
    setTimeout(() => { if (pc === window.urdpPC && pc.connectionState !== 'closed') reconnect(); }, 500);
  }, () => { if (input === channels.input) interrupted(); });
  ({ input, sender: inputSender } = channels);
  input.onopen = interrupted; // keys pressed while connecting weren't sent
  move = pc.createDataChannel('move', { ordered: false, maxRetransmits: 0, priority: 'medium' });
  move.bufferedAmountLowThreshold = 0;
  move.onbufferedamountlow = flushMove;
  const cursors = new Map();
  let cursorUpdate = 0;
  setRelativeMouse(false);
  video.style.cursor = 'default';
  input.onmessage = async (e) => {
    const m = JSON.parse(e.data);
    if (m.t === 'input-ready') return channels.sender.ready();
    if (m.t === 'clipboard' || m.t === 'clipboard-error') return clipboard.receive(e.target, m);
    if (m.t === 'rumble') return gamepads.rumble(m, navigator);
    if (m.t === 'caret' && e.target === input) mobile?.caret(m.c);
    if (m.t === 'ended') sourceGone(m.reason === 'host');
    if (m.t === 'notice') {
      if (m.dev === 'resize') setScale('fit');
      if (m.dev === 'gamepad') padError = m.msg;
      deviceNotice(m);
    }
    if (m.t === 'pointer' && e.target === input) {
      companionPoint = { x: m.x, y: m.y };
      mobile?.mouse(companionPoint);
      drawCompanion();
    }
    if (m.t === 'cursor' && e.target === input) {
      setRelativeMouse(!!m.relative);
      const update = ++cursorUpdate;
      if (m.hidden) { video.style.cursor = 'none'; drawCompanion(); return; }
      if (m.css) cursors.set(m.id, m.css);
      if (m.png) cursors.set(m.id, imageCursor(m));
      const cursor = await cursors.get(m.id);
      if (update === cursorUpdate) { video.style.cursor = cursor || 'default'; drawCompanion(); }
    }
  };

  pc.ontrack = (e) => {
    // Render frames as soon as they decode instead of buffering for
    // smoothness; this is the single biggest client-side latency knob.
    // With a playback buffer, buffer both tracks by the same amount, which
    // also keeps audio roughly in step with video.
    const target = smooth ? smoothMs : 0;
    if ('jitterBufferTarget' in e.receiver) e.receiver.jitterBufferTarget = target;
    if ('playoutDelayHint' in e.receiver) e.receiver.playoutDelayHint = target / 1000;
    // Audio plays from its own element so the video element never waits on
    // (or gets re-initialized by) the audio track.
    if (e.track.kind === 'video') {
      video.srcObject = new MediaStream([e.track]);
    } else {
      audioEl.srcObject = new MediaStream([e.track]);
      playAudio();
    }
  };
  let restartToken, wasConnected = false, restarting = false, attempt = 0;
  // Keep the session, and everything on it, when only the network path
  // changed. Fall back to a new one if the host already dropped it.
  const current = () => gate.hidden && pc === window.urdpPC && pc.connectionState !== 'closed';
  const recover = async () => {
    if (restarting || !current()) return;
    restarting = true;
    channels.sender.suspend();
    let ok = false;
    try {
      interrupted();
      ok = await restartICE(pc, restartToken, { offerSDP, current, nextAttempt: () => ++attempt });
    } catch (e) { console.warn('ICE restart:', e); }
    if (!ok) {
      if (current()) await reconnect(); // replaces pc
      return;
    }
    restarting = false;
    if (current()) gamepads.restart = attempt;
    channels.sender.resume();
  };
  pc.onconnectionstatechange = () => {
    const s = pc.connectionState;
    if (!gate.hidden) return; // left this stream for the listing
    if (s === 'connected' && !wasConnected) {
      wasConnected = true;
      if (restartToken) watchSilence(pc, { current, lost: recover });
    }
    if (s === 'connected' && statusEl.textContent !== fallback) toast('');
    else if (s === 'failed' || s === 'disconnected') toast(`Connection ${s} — reconnecting…`);
    if ((s === 'failed' || s === 'disconnected') && wasConnected && restartToken) return recover();
    // Older host. "disconnected" often heals by itself; give it a moment.
    if (s === 'failed' || s === 'disconnected') {
      setTimeout(() => {
        if (pc === window.urdpPC && ['failed', 'disconnected'].includes(pc.connectionState)) reconnect();
      }, s === 'failed' ? 500 : 4000);
    }
  };
  window.urdpPC = pc;

  const offer = await pc.createOffer();
  offer.sdp = offerSDP(offer.sdp);
  await pc.setLocalDescription(offer);
  await gatheringComplete(pc);
  const codec = new URLSearchParams(location.search).get('codec') ?? '';
  const screen = pc.localDescription.sdp.split(/^m=/m).find(section => section.startsWith('video ')) ?? '';
  const offered = [...screen.matchAll(/^a=rtpmap:\d+ ([^/]+)\//gm)].map(m => m[1].toUpperCase());
  const requested = codec.toUpperCase();
  codecWarning = !transport && ['AV1', 'H264', 'H265', 'VP8', 'VP9'].includes(requested) && !offered.includes(requested)
    ? `Browser did not offer ${requested}. Using auto.` : '';
  document.getElementById('codec-warning').textContent = codecWarning;
  const linkQuery = transport ? `&transport=${transport}&decodes=${await decodableCodecs(new URLSearchParams(location.search).get('chroma') === '444')}` : '';
  const res = await fetch(`/api/offer?source=${encodeURIComponent(source)}&codec=${encodeURIComponent(codec)}&cc=${encodeURIComponent(ccEl.value)}${linkQuery}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(pc.localDescription),
  });
  check();
  if (res.status === 404) return sourceGone();
  if (!res.ok) {
    const message = await res.text();
    check();
    if (transport) fallBack(message.trim() + '.');
    throw new Error(message);
  }
  const answer = await res.json();
  check();
  if (transport && !answer.link) { // a host from before this existed
    fallBack('The host only sends video over WebRTC.');
    throw new Error('transport not supported');
  }
  restartToken = answer.restart;
  await pc.setRemoteDescription(answer);
  check();
  if (run.failed) throw new Error(run.failed);
  try {
    if (answer.link) run.view?.start(answer.link, smoothMs);
  } catch (e) {
    fallBack('Could not start the video output.');
    throw e;
  }
  if (codecWarning) notify(codecWarning);
}

// Keep host-pixel sizing unless it exceeds browsers' cursor image limit.
function imageCursor(m) {
  return new Promise((resolve) => {
    const image = new Image();
    image.onerror = () => resolve('default');
    image.onload = () => {
      const scale = Math.min(1, 128 / Math.max(image.width, image.height));
      let url = image.src;
      if (scale < 1) {
        const canvas = document.createElement('canvas');
        canvas.width = Math.max(1, Math.round(image.width * scale));
        canvas.height = Math.max(1, Math.round(image.height * scale));
        canvas.getContext('2d').drawImage(image, 0, 0, canvas.width, canvas.height);
        url = canvas.toDataURL('image/png');
      }
      resolve(`url("${url}") ${Math.round((m.x || 0) * scale)} ${Math.round((m.y || 0) * scale)}, auto`);
    };
    image.src = `data:image/png;base64,${m.png}`;
  });
}

// The streamed window has closed. Stop retrying this source.
async function sourceGone(endedByHost = false) {
  await recorder.close();
  const gone = source;
  setRelativeMouse(false);
  reset();
  keyboard.close();
  link?.close();
  link = undefined;
  pc?.close();
  pc = undefined;
  video.srcObject = null;
  clearCompanion();
  // Only windows created by our picker should close automatically. Direct
  // links and installed app windows keep their normal navigation.
  if (window.name === 'urdp-popup') return window.close();
  history.replaceState(null, '', '/' + location.search);
  source = '';
  document.title = 'urdp';
  if (scaleMode === 'resize') setScale('fit');
  gate.hidden = false;
  controls.stream(false);
  mobile?.stream(false);
  document.getElementById('start').textContent = 'Connect to desktop';
  enableAudio.hidden = true;
  showTree();
  toast(endedByHost ? 'The host ended this stream.' : `/${gone} was closed`);
  setTimeout(() => toast(''), 4000);
}

async function reconnect() {
  if (!gate.hidden) return; // back at the listing; nothing to reconnect
  const previous = pc;
  interrupted();
  await recorder.close();
  if (previous !== pc) return;
  pc?.close();
  prev = undefined;
  try { await connect(); } catch (e) { toast(`Error: ${e.message}`); setTimeout(reconnect, 2000); }
}

// ---- input ----

// Input picks its own channel; see input.js.
function send(ch, msg) {
  if (ch && ch === input) return inputSender.send(msg);
  if (ch && ch === move && inputSender.suspended) return;
  if (ch?.readyState === 'open') ch.send(JSON.stringify(msg));
}

// The video's layout box, cached: raw pointer events can arrive at 1kHz
// and reading layout for each is wasted work.
const pointer = document.getElementById('pointer');
let companionPoint;
function drawCompanion() {
  if (!companionPoint) return;
  const r = contentRect();
  const { x, y } = companionPoint;
  pointer.style.transform = `translate(${r.left + x * r.width - 2}px, ${r.top + y * r.height - 2}px)`;
  pointer.toggleAttribute('hidden', video.style.cursor === 'none');
}
function clearCompanion() {
  if (!companionPoint) return;
  companionPoint = null;
  pointer.setAttribute('hidden', '');
}
video.addEventListener('pointerdown', clearCompanion);
let videoRect = video.getBoundingClientRect();
function updateRect() {
  videoRect = video.getBoundingClientRect();
  mobile?.draw();
  drawCompanion();
}
new ResizeObserver(updateRect).observe(video);

// Normalized [0,1] position within the letterboxed video content.
function contentRect() {
  const r = videoRect;
  const vw = (link?.width ?? video.videoWidth) || r.width, vh = (link?.height ?? video.videoHeight) || r.height;
  const scale = Math.min(r.width / vw, r.height / vh);
  const w = vw * scale, h = vh * scale;
  return { left: r.left + (r.width - w) / 2, top: r.top + (r.height - h) / 2, width: w, height: h };
}
function norm(e) {
  const r = contentRect();
  const x = (e.clientX - r.left) / r.width;
  const y = (e.clientY - r.top) / r.height;
  return { x: Math.min(Math.max(x, 0), 1), y: Math.min(Math.max(y, 0), 1) };
}

// Only the latest position matters for an absolute pointer, so while the
// channel is backed up, keep just the newest one and send it once it drains.
let pendingMove;
let relativeMouse = false;
const locked = () => document.pointerLockElement === video;
function setRelativeMouse(on) {
  if (relativeMouse === on) return;
  relativeMouse = on;
  pendingMove = undefined;
  if (!on && locked()) document.exitPointerLock();
  if (on && video.requestPointerLock) notify('Click video to capture mouse · Esc to release');
}
async function lockMouse() {
  try {
    await video.requestPointerLock({ unadjustedMovement: true });
  } catch (err) {
    if (err.name !== 'NotSupportedError') return notify('Click video again to capture mouse');
    try { await video.requestPointerLock(); }
    catch { notify('Click video again to capture mouse'); }
  }
}
document.addEventListener('pointerlockchange', () => {
  pendingMove = undefined;
  if (!locked()) return reset();
  if (!relativeMouse) return document.exitPointerLock();
  controls.show(false);
  toast('');
});
// Locked client coordinates are constant. Send actual motion once, without
// scaling by video resolution or treating the center as displacement.
video.addEventListener('mousemove', e => {
  if (!relativeMouse || (video.requestPointerLock && !locked())) return;
  const dx = e.movementX, dy = e.movementY;
  if (!dx && !dy) return;
  if (pendingMove?.rel) {
    pendingMove.dx += dx;
    pendingMove.dy += dy;
  } else pendingMove = { t: 'm', rel: true, dx, dy };
  flushMove();
});
function flushMove() {
  // A little slack: a single queued message usually means it's in flight,
  // not that the link is congested.
  if (pendingMove && move?.bufferedAmount < 256) {
    send(move, pendingMove);
    pendingMove = undefined;
  }
}
// pointerrawupdate fires as soon as the OS reports motion; pointermove is
// held back until the next animation frame (up to 16ms later). It's only
// exposed in secure contexts (https, localhost).
const moveEvent = 'onpointerrawupdate' in window ? 'pointerrawupdate' : 'pointermove';
video.addEventListener(moveEvent, (e) => {
  if (relativeMouse || locked() || (mobile && e.pointerType === 'touch')) return;
  clearCompanion();
  const point = norm(e);
  mobile?.mouse(point);
  queueMove(point);
});
function queueMove(point) {
  pendingMove = { t: 'm', ...point };
  flushMove();
}
// Capture keeps moves (and the final release) flowing while dragging
// outside the video.
video.addEventListener('pointerdown', e => {
  if (!relativeMouse && !locked()) video.setPointerCapture(e.pointerId);
});
// mousedown/up rather than pointerdown/up: pointer events only fire for
// the first press and last release, losing chorded buttons.
// Buttons pressed on the video, so releases elsewhere (e.g. after dragging
// out) are forwarded but clicks on the HUD are not.
const held = new Set();
video.addEventListener('mousedown', (e) => {
  if (mobile && e.sourceCapabilities?.firesTouchEvents) return;
  flushMeta();
  video.focus();
  if (relativeMouse && !locked() && video.requestPointerLock) {
    e.preventDefault();
    lockMouse();
    return;
  }
  held.add(e.button);
  send(input, { t: 'd', b: e.button, ...(relativeMouse ? { rel: true } : norm(e)) });
  e.preventDefault();
});
window.addEventListener('mouseup', (e) => {
  if (!held.delete(e.button)) return;
  send(input, { t: 'u', b: e.button, ...(relativeMouse ? { rel: true } : norm(e)) });
  e.preventDefault();
});
import { setupKeyboard } from './keyboard.js';
const physicalKeys = new Set();
function notify(msg) {
  toast(msg);
  setTimeout(() => { if (statusEl.textContent === msg) toast(''); }, 4000);
}
const lostKeys = new LostKeys();
const clipboard = setupClipboard(() => input, notify, m => inputSender.send(m), () => inputSender?.generation);
const recorder = setupRecorder(video, notify);
function flushMeta() {
  const c = clipboard.flushMeta();
  if (!c) return;
  physicalKeys.add(c);
  send(input, { t: 'kd', c });
}
const keyboard = setupKeyboard(() => input?.readyState === 'open', (t, c) => {
  if (!physicalKeys.has(c)) send(input, { t, c });
});
const controls = setupHUD(hud, video);
const mobile = setupMobile({
  overlay: controls.show,
  video, hud, rect: contentRect, norm, move: queueMove, keyboard,
  send: msg => send(input, msg),
});
function reset() {
  pendingMove = undefined;
  clipboard.cancel();
  mobile?.reset();
  held.clear();
  physicalKeys.clear();
  keyboard.clear();
  send(input, { t: 'reset' });
}
// The host has let go of everything held, and may have missed a resize.
function interrupted() {
  lostKeys.add(physicalKeys);
  const meta = clipboard.flushMeta();
  if (meta) lostKeys.add([meta]);
  reset();
  scheduleResize(true);
}
video.addEventListener('pointercancel', reset);
video.addEventListener('contextmenu', (e) => e.preventDefault());
video.addEventListener('wheel', (e) => {
  const k = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 800 : 1;
  send(input, { t: 'w', dx: e.deltaX * k, dy: e.deltaY * k });
  e.preventDefault();
}, { passive: false });

window.addEventListener('keydown', (e) => {
  if (!gate.hidden || e.code === 'F11' || e.target.id === 'typing' || hud.contains(e.target) || e.target.id === 'record-stop') return;
  if (lostKeys.down(e.code, e.repeat) || clipboard.shortcut(e)) return e.preventDefault();
  flushMeta();
  physicalKeys.add(e.code);
  if (keyboard.held(e.code)) return e.preventDefault();
  send(input, e.repeat ? { t: 'kd', c: e.code, r: true } : { t: 'kd', c: e.code });
  e.preventDefault();
});
window.addEventListener('keyup', (e) => {
  lostKeys.up(e.code);
  if (!gate.hidden || e.code === 'F11' || e.target.id === 'typing' || hud.contains(e.target) || e.target.id === 'record-stop') return;
  flushMeta();
  if (!physicalKeys.delete(e.code)) return;
  if (!keyboard.held(e.code)) send(input, { t: 'ku', c: e.code });
  e.preventDefault();
});
// Don't leave modifiers stuck on the host when focus leaves the page.
window.addEventListener('blur', () => { reset(); lostKeys.clear(); }); // keyups go elsewhere now

document.getElementById('fullscreen').onclick = async () => {
  if (document.fullscreenElement) return document.exitFullscreen();
  await document.documentElement.requestFullscreen();
  // Lets Escape, Alt+Tab-adjacent and OS shortcuts reach the host.
  await navigator.keyboard?.lock?.().catch(() => {});
};

// ---- sources ----

// Only app windows get their own viewer. Keep desktop and monitor navigation
// in place and preserve the user's codec and playback query parameters.
function openWindow(win) {
  const scale = scaleMode === 'native' ? 1 / devicePixelRatio :
    scaleMode === 'zoom' ? Number(uiScale.value) / 100 : 1;
  const { width, height } = popupSize(win, screen, scale);
  const popup = window.open(win.path + location.search, '_blank',
    `popup=yes,resizable=yes,width=${width},height=${height}`);
  if (popup) {
    popup.name = 'urdp-popup';
    popup.opener = null;
  } else {
    toast('Allow pop-ups for this site to open a window.');
    setTimeout(() => toast(''), 5000);
  }
}

let windowSources = [];
async function loadSources() {
  try {
    const [displays, wins] = await Promise.all(['/api/displays', '/api/windows'].map((u) => fetch(u).then((r) => r.json()).catch(() => [])));
    windowSources = wins;
    const current = wins.find(w => w.path.slice(1) === source);
    if (current) document.title = (current.title || current.app || source) + ' · urdp';
    const opts = [
      ['/', 'Entire desktop'],
      ...displays.map((d) => [d.path, `Display ${d.index} — ${d.width}×${d.height}`]),
      ...wins.map((w) => [w.path, `${w.app ? `${w.app}: ` : ''}${w.title || '(untitled)'} — ${w.width}×${w.height}`]),
    ];
    sourcesEl.replaceChildren(...opts.map(([path, label]) => {
      const o = new Option(label, path);
      o.selected = path.replace(/^\//, '') === source;
      return o;
    }));
  } catch { /* window listing is optional */ }
}
sourcesEl.onfocus = loadSources;
sourcesEl.onchange = () => {
  const win = windowSources.find(w => w.path === sourcesEl.value);
  if (!win) {
    const url = sourcesEl.value + location.search;
    recorder.close().then(() => { location.href = url; });
    return;
  }
  sourcesEl.value = '/' + source;
  sourcesEl.blur();
  openWindow(win);
};

// ---- stats ----

let prev, prevAudio, prevPlayout, statsChannel, outputCtx;
// Per-interval average of a cumulative delay counter, in ms.
const avgMs = (cur, old, delay, count) => {
  const n = cur && old ? cur[count] - old[count] : 0;
  return n > 0 ? ((cur[delay] - old[delay]) / n) * 1000 : NaN;
};
async function updateStats() {
  if (!pc) return;
  const linkStats = link && await link.stats();
  const r = await pc.getStats();
  let v = linkStats, a, pair, playout;
  r.forEach((s) => {
    if (s.type === 'inbound-rtp' && s.kind === 'video' && !link) v = s;
    if (s.type === 'inbound-rtp' && s.kind === 'audio') a = s;
    if (s.type === 'media-playout') playout = s;
    if (s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded') pair = s;
  });
  if (!v) return;
  const lines = [];
  // Audio: jitter buffer, plus how long the output device takes to play a
  // sample (media-playout where supported, else the AudioContext estimate).
  outputCtx ??= new AudioContext();
  const audio = {
    jitbuf: avgMs(a, prevAudio, 'jitterBufferDelay', 'jitterBufferEmittedCount'),
    target: avgMs(a, prevAudio, 'jitterBufferTargetDelay', 'jitterBufferEmittedCount'),
    playout: avgMs(playout, prevPlayout, 'totalPlayoutDelay', 'totalSamplesCount'),
    output: ((outputCtx.outputLatency || 0) + (outputCtx.baseLatency || 0)) * 1000,
    stretched: a ? (a.insertedSamplesForDeceleration ?? 0) + (a.removedSamplesForAcceleration ?? 0) : 0,
    concealed: a?.concealedSamples ?? 0,
    codec: a ? r.get(a.codecId)?.mimeType : undefined,
  };
  const dt = prev ? (v.timestamp - prev.timestamp) / 1000 : NaN;
  const video = {
    fps: prev ? (v.framesDecoded - prev.framesDecoded) / dt : NaN,
    received: prev ? (v.framesReceived - prev.framesReceived) / dt : NaN,
    dropped: v.framesDropped,
    mbps: prev ? ((v.bytesReceived - prev.bytesReceived) * 8) / dt / 1e6 : NaN,
    fecPacketsReceived: v.fecPacketsReceived, retransmittedPacketsReceived: v.retransmittedPacketsReceived,
    nacks: v.nackCount, plis: v.pliCount, lost: v.packetsLost,
    jitbuf: avgMs(v, prev, 'jitterBufferDelay', 'jitterBufferEmittedCount'),
    // Spread of the time between rendered frames (smoothness), and RTP
    // interarrival jitter (network).
    ...(() => {
      const n = prev ? v.framesDecoded - prev.framesDecoded : 0;
      if (n < 2 || v.totalInterFrameDelay == null) return {};
      const sum = v.totalInterFrameDelay - prev.totalInterFrameDelay;
      const sq = v.totalSquaredInterFrameDelay - prev.totalSquaredInterFrameDelay;
      const mean = sum / n;
      return { frameIntervalMs: mean * 1000, frameIntervalStdMs: Math.sqrt(Math.max(0, sq / n - mean * mean)) * 1000 };
    })(),
    rtpJitterMs: (v.jitter ?? NaN) * 1000,
    decode: avgMs(v, prev, 'totalDecodeTime', 'framesDecoded'),
    processing: avgMs(v, prev, 'totalProcessingDelay', 'framesDecoded'),
  };
  // estimatedPlayoutTimestamp maps what each track is playing now to the
  // sender's clock; the difference is how far audio trails video.
  const avOffset = a?.estimatedPlayoutTimestamp && v.estimatedPlayoutTimestamp
    ? v.estimatedPlayoutTimestamp - a.estimatedPlayoutTimestamp : NaN;
  if (statsChannel?.readyState === 'open') {
    statsChannel.send(JSON.stringify({ video, audio, gamepad: padStatus, avOffset, rtt: pair?.currentRoundTripTime * 1000, ua: navigator.userAgent }));
  }
  prevAudio = a;
  prevPlayout = playout;
  if (prev) {
    const dt = (v.timestamp - prev.timestamp) / 1000;
    const fps = (v.framesDecoded - prev.framesDecoded) / dt;
    const mbps = ((v.bytesReceived - prev.bytesReceived) * 8) / dt / 1e6;
    const dFrames = v.jitterBufferEmittedCount - prev.jitterBufferEmittedCount;
    const jb = dFrames > 0 ? ((v.jitterBufferDelay - prev.jitterBufferDelay) / dFrames) * 1000 : 0;
    const dDec = v.framesDecoded - prev.framesDecoded;
    const dec = dDec > 0 ? ((v.totalDecodeTime - prev.totalDecodeTime) / dDec) * 1000 : 0;
    const rtt = pair?.currentRoundTripTime != null ? pair.currentRoundTripTime * 1000 : NaN;
    const codec = r.get(v.codecId)?.mimeType?.replace('video/', '') ?? v.codec ?? '';
    lines.push(`${codec} ${v.frameWidth}×${v.frameHeight} ${fps.toFixed(0)}fps ${mbps.toFixed(1)}Mbps`);
    lines.push(`rtt ${rtt.toFixed(0)}ms  jitbuf ${jb.toFixed(0)}ms  dec ${dec.toFixed(1)}ms  lost ${v.packetsLost}`);
    if (a) lines.push(`audio jitbuf ${audio.jitbuf.toFixed(0)}ms  out ${(Number.isNaN(audio.playout) ? audio.output : audio.playout).toFixed(0)}ms  a/v ${avOffset.toFixed(0)}ms`);
  }
  prev = v;

  if (probe) lines.push(probeStats());
  statsEl.textContent = lines.join('\n').replaceAll('NaNms', '—');
}

// ---- viewer devices ----

let micTrack, camTrack;

async function toggleDevice(kind) {
  const btn = document.getElementById(kind);
  const sender = kind === 'mic' ? micSender : camSender;
  let track = kind === 'mic' ? micTrack : camTrack;
  if (track) {
    track.stop();
    track = undefined;
  } else {
    try {
      const stream = await navigator.mediaDevices.getUserMedia(kind === 'mic'
        // Keep echo cancellation: the host's audio plays through this
        // page and would otherwise loop back into the host's mic.
        ? { audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true } }
        : { video: { width: { ideal: 1280 }, height: { ideal: 720 }, frameRate: { ideal: 30 } } });
      track = stream.getTracks()[0];
      if (kind === 'cam') track.contentHint = 'motion';
    } catch (e) {
      toast(`${kind === 'mic' ? 'Microphone' : 'Camera'}: ${e.message}`);
      setTimeout(() => toast(''), 3000);
      return;
    }
  }
  if (kind === 'mic') micTrack = track; else camTrack = track;
  await sender?.replaceTrack(track ?? null);
  btn.classList.toggle('on', !!track);
}
// The host couldn't use a shared device (e.g. no virtual camera driver):
// say why and switch it back off.
function deviceNotice({ dev, msg }) {
  toast(msg);
  setTimeout(() => toast(''), 10000);
  const track = dev === 'mic' ? micTrack : dev === 'cam' ? camTrack : undefined;
  if (track) toggleDevice(dev);
}
document.getElementById('mic').onclick = () => toggleDevice('mic');
document.getElementById('cam').onclick = () => toggleDevice('cam');

const gamepads = new GamepadForwarder();
const padButton = document.getElementById('gamepad');
let padStatus, padError;
padButton.onclick = () => deviceNotice({ dev: 'gamepad', msg: padStatus });
function pollGamepads() {
  requestAnimationFrame(pollGamepads);
  const forwarding = gamepads.poll(pads, padButtons, navigator, performance.now());
  const status = padError || forwarding;
  if (status === padStatus) return;
  padStatus = padButton.title = status;
  padButton.classList.toggle('on', !padError && gamepads.slots.some(Boolean));
}
requestAnimationFrame(pollGamepads);

// ---- source tree ----
// The landing page lists every source as a `tree`-style listing: the
// desktop and its displays, then windows grouped by application.

const treeEl = document.getElementById('tree');

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

function row(prefix, { path, name, meta, icon, glyph, dir, win }) {
  const a = el(path ? 'a' : 'div');
  if (path) {
    a.href = path + location.search;
    if (path.replace(/^\//, '') === source) a.classList.add('current');
    if (win) a.title = 'Open in a new window';
    a.onclick = (e) => {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      if (win) return openWindow(win);
      history.pushState(null, '', a.href);
      source = path.replace(/^\//, '');
      start();
    };
  }
  a.append(el('span', 'branch', prefix));
  if (icon) {
    const img = el('img', 'icon');
    img.src = icon;
    img.alt = '';
    img.onerror = () => img.replaceWith(el('span', 'glyph', glyph ?? '▫'));
    a.append(img);
  } else {
    a.append(el('span', 'glyph', glyph ?? '▫'));
  }
  a.append(el('span', dir ? 'name dir' : 'name', name));
  if (meta) a.append(el('span', 'meta', meta));
  return a;
}

async function loadTree() {
  const get = (u) => fetch(u).then((r) => (r.ok ? r.json() : [])).catch(() => []);
  let [info, displays, windows] = await Promise.all([get('/api/info'), get('/api/displays'), get('/api/windows')]);
  if (info.hostname) document.getElementById('host').textContent = info.hostname;
  applyInfo(info);

  const groups = new Map();
  // Tray stubs and helper windows are rarely worth streaming.
  windows = windows.filter((w) => w.width >= 64 && w.height >= 48);
  for (const w of windows) {
    const app = w.app || '(other)';
    if (!groups.has(app)) groups.set(app, []);
    groups.get(app).push(w);
  }
  const apps = [...groups.keys()].sort((a, b) => a.localeCompare(b, undefined, { sensitivity: 'base' }));
  const size = (o) => `${o.width}×${o.height}`;
  const iconURL = (w) => `/api/windows/${w.path.slice(1)}/icon?size=${Math.ceil(16 * devicePixelRatio)}`;

  const rows = [];
  const top = 1 + apps.length;
  let i = 0;
  const branch = (last) => (last ? '└── ' : '├── ');
  const indent = (last) => (last ? '    ' : '│   ');

  const desktopLast = ++i === top;
  const bounds = displays.reduce((b, d) => ({
    x0: Math.min(b.x0, d.x), y0: Math.min(b.y0, d.y), x1: Math.max(b.x1, d.x + d.width), y1: Math.max(b.y1, d.y + d.height),
  }), { x0: Infinity, y0: Infinity, x1: -Infinity, y1: -Infinity });
  rows.push(row(branch(desktopLast), {
    path: '/', name: 'desktop/', dir: true, glyph: '🖥',
    meta: displays.length ? `${bounds.x1 - bounds.x0}×${bounds.y1 - bounds.y0}` : '',
  }));
  displays.forEach((d, j) => {
    const last = j === displays.length - 1;
    rows.push(row(indent(desktopLast) + branch(last), {
      path: d.path, name: `display${d.index}${d.name ? ` (${d.name})` : ''}${d.primary ? ' *' : ''}`, glyph: '▭', meta: size(d),
    }));
  });

  for (const app of apps) {
    const appLast = ++i === top;
    const wins = groups.get(app);
    rows.push(row(branch(appLast), { name: `${app}/`, dir: true, icon: iconURL(wins[0]), glyph: '▸' }));
    wins.forEach((w, j) => {
      rows.push(row(indent(appLast) + branch(j === wins.length - 1), {
        win: w, path: w.path, name: w.title || '(untitled)', icon: iconURL(w), meta: size(w),
      }));
    });
  }
  const n = (k, word) => `${k} ${word}${k === 1 ? '' : 's'}`;
  rows.push(el('div', 'summary', `\n${n(apps.length, 'application')}, ${n(windows.length, 'window')}, ${n(displays.length, 'display')}`));
  treeEl.replaceChildren(...rows);
}

// ---- USB passthrough (experimental; the server needs -usb) ----

import { setupUSB } from './usb.js';
setupUSB(hud.querySelector('.device-actions'), () => pc, toast);

// ---- start ----

let started = false;
// Direct links may need a later user gesture for audio playback.
async function start() {
  gate.hidden = true;
  scaleSelect.querySelector('[value="resize"]').hidden = !isWindow();
  controls.stream(true);
  mobile?.stream(true);
  audioEl.play().catch(() => {}); // unlocks audio within the click
  video.focus();
  loadSources();
  if (started) return reconnect();
  started = true;
  setInterval(updateStats, 1000);
  try { await connect(); } catch (e) { toast(`Error: ${e.message}`); setTimeout(reconnect, 2000); }
}
document.getElementById('start').onclick = start;
window.addEventListener('popstate', () => location.reload());

// Refresh the listing while it's on screen.
let treeTimer;
function showTree() {
  gate.hidden = false;
  loadTree();
  clearInterval(treeTimer);
  treeTimer = setInterval(() => (gate.hidden ? clearInterval(treeTimer) : loadTree()), 2000);
}

// ---- latency probe ----
// With ?probe, while viewing this machine's own desktop, the page paints a
// 12-bit millisecond timestamp as black/white blocks, finds those blocks in
// the received video and reports how old the decoded picture is: the
// capture → encode → network → decode latency, excluding display scan-out.

// ?probe=native instead reads blocks some other program draws at the
// screen's top-left using the wall clock (e.g. scripts/xstamp.c), which
// leaves the page's own rendering out of the measurement.
const probeMode = new URLSearchParams(location.search).get('probe');
const probe = probeMode !== null;
const nativeProbe = probeMode === 'native';
const probeNow = () => Math.round(nativeProbe ? Date.now() : performance.now()) & 0xfff;
const BITS = 12, CELL = 12; // CSS px per block
let probeLatency = [];

if (probe && !nativeProbe) {
  const c = document.createElement('canvas');
  c.width = BITS * CELL;
  c.height = CELL;
  c.style.cssText = `position:fixed;left:0;top:0;width:${c.width}px;height:${c.height}px;z-index:9;image-rendering:pixelated`;
  document.body.append(c);
  // Not desynchronized: without a GPU that canvas bypasses what screen
  // capture sees, and the probe would read stale timestamps.
  const ctx = c.getContext('2d', { alpha: false });
  const paint = () => {
    const t = Math.round(performance.now()) & 0xfff;
    for (let i = 0; i < BITS; i++) {
      ctx.fillStyle = (t >> (BITS - 1 - i)) & 1 ? '#fff' : '#000';
      ctx.fillRect(i * CELL, 0, CELL, CELL);
    }
    requestAnimationFrame(paint);
  };
  paint();
}

if (probe) {
  const sample = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
  sample.canvas.width = BITS;
  sample.canvas.height = 1;
  const read = () => {
    if (transport) requestAnimationFrame(read);
    else video.requestVideoFrameCallback(read);
    const source = link?.canvas ?? video;
    if (link ? !source.width : !video.videoWidth) return;
    // Where the probe sits on the physical screen, in video pixels.
    const dpr = nativeProbe ? 1 : devicePixelRatio;
    const x0 = nativeProbe ? 0 : (screenX + (outerWidth - innerWidth) / 2) * dpr;
    const y0 = nativeProbe ? 0 : (screenY + outerHeight - innerHeight) * dpr;
    const cell = CELL * dpr;
    // One readback for the entire strip, sampling each block at its center.
    sample.drawImage(source, x0, y0, BITS * cell, cell, 0, 0, BITS, 1);
    const px = sample.getImageData(0, 0, BITS, 1).data;
    let t = 0;
    for (let i = 0; i < BITS; i++) t = (t << 1) | (px[i * 4 + 1] > 128 ? 1 : 0);
    const lat = (probeNow() - t + 0x1000) & 0xfff;
    if (lat < 1000) probeLatency.push(lat);
  };
  read();
}

function probeStats() {
  if (!probeLatency.length) return '';
  const s = probeLatency.sort((a, b) => a - b);
  const p = (q) => s[Math.min(s.length - 1, Math.floor(q * s.length))];
  probeLatency = [];
  return `e2e p50 ${p(0.5)}ms  p90 ${p(0.9)}ms`;
}

// ---- playback buffer ----
// 0 ("Live"): frames render the moment they decode, for the lowest latency.
// Otherwise the browser buffers that many ms of video and audio so they
// play evenly over a jittery network (and stay roughly in step), at that
// much extra latency. ?smooth=<ms> in the URL sets it (?smooth alone: 150).

const BUFFER_CHOICES = [0, 50, 80, 100, 150, 250, 400, 750];
const smoothSel = document.getElementById('smooth');
let smoothMs = 0;
try { smoothMs = Number(localStorage.getItem('urdp.bufferMs')) || 0; } catch { /* storage unavailable */ }
{
  const q = new URLSearchParams(location.search);
  if (q.has('smooth')) smoothMs = Number(q.get('smooth')) || 150;
}
smoothMs = Math.max(0, Math.min(4000, smoothMs));
let smooth = smoothMs > 0;
for (const ms of new Set([...BUFFER_CHOICES, smoothMs].sort((a, b) => a - b))) {
  smoothSel.add(new Option(ms ? `${ms}ms buffer` : 'Live', ms));
}
smoothSel.value = smoothMs;
smoothSel.onchange = () => {
  smoothMs = Number(smoothSel.value);
  try { localStorage.setItem('urdp.bufferMs', smoothMs); } catch { /* storage unavailable */ }
  const renegotiate = smooth !== (smoothMs > 0);
  smooth = smoothMs > 0;
  if (link) link.setDelay(smoothMs);
  else if (started && renegotiate) {
    reconnect();
    return;
  }
  // Between buffer sizes, the receivers adjust in place.
  pc?.getReceivers().forEach((r) => {
    if ('jitterBufferTarget' in r) r.jitterBufferTarget = smoothMs;
    if ('playoutDelayHint' in r) r.playoutDelayHint = smoothMs / 1000;
  });
};

// ---- scaling ----
// "fit" scales the stream to the window; "native" shows host pixels 1:1
// (per device pixel, so it stays sharp on HiDPI screens) and scrolls.

const scaleSelect = document.getElementById('scale');
const uiScale = document.getElementById('ui-scale');
const isWindow = () => /^(?:0[xX][\da-fA-F]+|\d+)$/.test(source);
let scaleMode = 'fit', resizeTimer, lastSize;
try {
  const saved = localStorage.getItem('urdp.scale');
  if (saved === 'native' || saved === 'zoom') scaleMode = saved;
  const zoom = localStorage.getItem('urdp.uiScale');
  if ([...uiScale.options].some(o => o.value === zoom && zoom !== 'device')) uiScale.value = zoom;
} catch {}

// Resize changes the host app, so opt in per viewer. Fit the returned picture
// while the window manager responds or if the app constrains its dimensions.
function scheduleResize(force = false) {
  clearTimeout(resizeTimer);
  if (force) lastSize = undefined;
  if (scaleMode !== 'resize' || !isWindow()) return;
  resizeTimer = setTimeout(() => {
    if (input?.readyState !== 'open' || !gate.hidden) return;
    const r = video.getBoundingClientRect();
    const { width, height } = clientSize(r.width, r.height, uiScale.value, devicePixelRatio);
    if (!width || !height || (width === lastSize?.width && height === lastSize.height)) return;
    lastSize = { width, height };
    send(input, { t: 'resize', width, height });
  }, 180);
}

function applyScale() {
  const zoom = scaleMode === 'zoom';
  const scroll = zoom || scaleMode === 'native';
  uiScale.hidden = !zoom && scaleMode !== 'resize';
  uiScale.querySelector('[value="device"]').hidden = zoom;
  if (zoom && uiScale.value === 'device') uiScale.value = '100';
  const factor = zoom ? Number(uiScale.value) / 100 : 1 / devicePixelRatio;
  document.documentElement.classList.toggle('native', scroll);
  const width = link?.width ?? video.videoWidth, height = link?.height ?? video.videoHeight;
  display.style.width = scroll && width ? `${width * factor}px` : '';
  display.style.height = scroll && height ? `${height * factor}px` : '';
  scaleSelect.value = scaleMode;
  updateRect();
}
function setScale(mode) {
  scaleMode = mode;
  if (mode !== 'resize') {
    try { localStorage.setItem('urdp.scale', mode); } catch { /* storage unavailable */ }
  }
  applyScale();
  scheduleResize(true);
}
uiScale.onchange = () => {
  if (uiScale.value !== 'device') {
    try { localStorage.setItem('urdp.uiScale', uiScale.value); } catch {}
  }
  applyScale();
  scheduleResize();
  uiScale.blur();
};
scaleSelect.onchange = () => {
  setScale(scaleSelect.value);
  scaleSelect.blur();
};
video.addEventListener('resize', applyScale);
new ResizeObserver(() => scheduleResize()).observe(video);
function watchPixelRatio() {
  matchMedia(`(resolution: ${devicePixelRatio}dppx)`).addEventListener?.('change', () => {
    applyScale();
    scheduleResize();
    watchPixelRatio();
  }, { once: true });
}
watchPixelRatio();
// Scrolling moves the video without resizing it.
window.addEventListener('scroll', updateRect, { passive: true });
applyScale();

// ---- codec ----
// The server picks the best codec both sides support; ?codec= asks for a
// specific one.

let codecWarning = '';
const codecEl = document.getElementById('codec');
function applyInfo({ os, codecs = [] }) {
  mobile?.host(os);
  if (os) keyboard.setOS(os);
  if (codecEl.options.length === codecs.length + 1) return;
  const want = new URLSearchParams(location.search).get('codec')?.toUpperCase() ?? '';
  codecEl.replaceChildren(new Option('auto', ''), ...codecs.map((c) => new Option(c, c)));
  codecEl.value = codecs.includes(want) ? want : '';
}
const ccEl = document.getElementById('cc');
ccEl.value = new URLSearchParams(location.search).get('cc') === 'loss-v2' ? 'loss-v2' : '';
codecEl.onchange = ccEl.onchange = ({ target }) => {
  const q = new URLSearchParams(location.search);
  if (target.value) q.set(target.id, target.value); else q.delete(target.id);
  history.replaceState(null, '', location.pathname + (q.size ? '?' + q : ''));
  reconnect();
};
// Start only after the codec, playback and input controls are initialized.
if (isWindow() || /^display[1-9]\d*$/.test(source)) {
  fetch('/api/info').then((r) => r.json()).then(applyInfo).catch(() => {});
  start();
} else {
  source = '';
  showTree();
}
