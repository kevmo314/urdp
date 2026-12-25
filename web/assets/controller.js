import { setupCompanion } from './companion.js';
import { GamepadForwarder } from './gamepads.js';
import { inputChannels } from './input.js';
import { gatheringComplete, gamepadChannels } from './peer.js';

const companion = setupCompanion();
const status = document.getElementById('connection');
const detail = document.getElementById('pad-status');
const toggle = document.getElementById('toggle');
const wakeStatus = document.getElementById('wake-status');
let active = true, peer, retry, wake;

async function keepAwake() {
  if (wake) return;
  wakeStatus.textContent = 'Keep the screen unlocked while playing.';
  if (!navigator.wakeLock) return;
  try {
    const lock = await navigator.wakeLock.request('screen');
    if (!active || document.hidden || wake) return lock.release();
    wake = lock;
    wakeStatus.textContent = 'Keeping the screen awake.';
    lock.addEventListener('release', () => {
      if (wake !== lock) return;
      wake = null;
      wakeStatus.textContent = 'Keep the screen unlocked while playing.';
    });
  } catch { /* The screen can still be kept awake manually. */ }
}

function disconnect(message) {
  clearTimeout(retry);
  const old = peer;
  peer = null;
  companion(null);
  old?.close();
  document.body.classList.remove('connected');
  status.textContent = message;
  detail.textContent = '';
}

function update() {
  toggle.textContent = active ? 'Disconnect' : 'Connect';
  if (active && !document.hidden) {
    keepAwake();
    if (!peer) connect();
  } else {
    disconnect(active ? 'Paused' : 'Disconnected');
    wake?.release();
    wake = null;
    wakeStatus.textContent = '';
  }
}

async function connect() {
  clearTimeout(retry);
  status.textContent = 'Connecting…';
  const pc = peer = new RTCPeerConnection({ bundlePolicy: 'max-bundle' });
  const { buttons, motion } = gamepadChannels(pc);
  const { input, sender } = inputChannels(pc, () => reconnect('Input channel closed.'));
  companion(input, sender);
  input.onclose = () => reconnect('Input channel closed.');
  const pads = new GamepadForwarder();
  let error, polling = false;
  function reconnect(msg) {
    if (peer !== pc) return;
    disconnect('Reconnecting…');
    detail.textContent = msg;
    retry = setTimeout(update, 2000);
  }
  pc.onconnectionstatechange = () => {
    if (['failed', 'disconnected', 'closed'].includes(pc.connectionState)) reconnect('Connection lost.');
  };
  buttons.onclose = motion.onclose = () => reconnect('Gamepad channel closed.');
  buttons.onmessage = e => {
    const m = JSON.parse(e.data);
    if (m.t === 'notice') error = m.msg;
    if (m.t === 'rumble') pads.rumble(m, navigator);
  };
  function poll(now) {
    if (peer !== pc) return;
    const message = error || pads.poll(motion, buttons, navigator, now);
    if (detail.textContent !== message) detail.textContent = message;
    requestAnimationFrame(poll);
  }
  buttons.onopen = motion.onopen = () => {
    if (polling || peer !== pc || buttons.readyState !== 'open' || motion.readyState !== 'open') return;
    polling = true;
    clearTimeout(retry);
    status.textContent = 'Connected to ' + location.hostname;
    document.body.classList.add('connected');
    requestAnimationFrame(poll);
  };
  retry = setTimeout(() => reconnect('Connection timed out.'), 15000);
  try {
    await pc.setLocalDescription(await pc.createOffer());
    await gatheringComplete(pc);
    if (peer !== pc) return;
    const res = await fetch('/api/offer?mode=controller', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(pc.localDescription),
    });
    if (!res.ok) throw Error(await res.text());
    if (peer === pc) await pc.setRemoteDescription(await res.json());
  } catch (err) { reconnect(err.message); }
}

toggle.onclick = () => { active = !active; update(); };
document.addEventListener('visibilitychange', update);
window.addEventListener('pagehide', () => disconnect('Paused'));
window.addEventListener('pageshow', e => { if (e.persisted) update(); });
update();
