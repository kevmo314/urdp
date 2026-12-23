import { Trackpad } from './mobile.js';

// Mouse and keyboard are opt-in. A gamepad alone never takes keyboard focus.
export function setupCompanion() {
  const pad = document.getElementById('trackpad');
  const target = document.getElementById('target');
  const label = document.getElementById('pad-label');
  const tip = document.getElementById('pad-tip');
  const status = document.getElementById('input-status');
  const touch = new Trackpad();
  const buttons = new Set(), keys = new Set();
  let channel, sender, active = false, pending = false, capturing = false;
  const locked = () => document.pointerLockElement === pad;
  function send(event) {
    sender?.send(event);
  }
  function draw() {
    pad.classList.toggle('active', active);
    label.textContent = active ? 'Sending mouse and keyboard' : 'Click or tap to start';
    tip.textContent = pad.disabled ? 'Open a stream on your TV first.' :
      active ? 'Drag to move. Tap to click. Press Esc to release.' : 'Use a physical keyboard, mouse or this touchpad.';
  }
  function stop() {
    if (active) send({ t: 'reset' });
    active = pending = capturing = false;
    buttons.clear();
    keys.clear();
    touch.cancel();
    if (locked()) document.exitPointerLock();
    draw();
  }
  function targets(ids) {
    const current = target.value;
    const keep = !target.disabled && ids.includes(current);
    if (!keep) {
      stop();
      touch.point = { x: .5, y: .5 };
    }
    target.replaceChildren();
    target.disabled = pad.disabled = !ids.length;
    if (!ids.length) target.add(new Option('Waiting for a stream…'));
    for (const id of ids) {
      const name = /^display\d+$/.test(id) ? 'Display ' + id.slice(7) :
        !id || id === 'desktop' ? 'Entire desktop' : id;
      target.add(new Option(name, id));
    }
    if (keep) target.value = current;
    if (ids.some(id => id.startsWith('0x'))) {
      fetch('/api/windows').then(r => r.json()).then(windows => {
        for (const option of target.options) {
          const win = windows.find(w => w.path === '/' + option.value);
          if (win?.title) option.text = win.title;
        }
      }).catch(() => {}); // Window IDs still work without titles.
    }
    draw();
  }
  function start(mouse) {
    if (active || pad.disabled) return;
    pad.focus({ preventScroll: true });
    active = true;
    status.textContent = '';
    send({ t: 'target', c: target.value });
    draw();
    if (mouse) {
      if (pad.requestPointerLock) pad.requestPointerLock()?.catch(fallback);
      else fallback();
    }
  }
  function fallback() {
    if (active) status.textContent = 'Mouse capture unavailable. Move within the pad to point.';
  }
  document.addEventListener('pointerlockerror', fallback);
  document.addEventListener('pointerlockchange', () => {
    if (locked() && active) capturing = true;
    else if (locked()) document.exitPointerLock();
    else if (capturing) stop();
  });
  target.onchange = () => { stop(); touch.point = { x: .5, y: .5 }; };
  window.addEventListener('blur', stop);
  pad.onblur = stop;
  pad.oncontextmenu = e => e.preventDefault();
  pad.onkeydown = e => {
    if (!active) return;
    if (e.code === 'Escape') { stop(); return; }
    if (!e.code || e.isComposing) return;
    e.preventDefault();
    keys.add(e.code);
    send({ t: 'kd', c: e.code, r: e.repeat });
  };
  pad.onkeyup = e => {
    if (!keys.delete(e.code)) return;
    e.preventDefault();
    send({ t: 'ku', c: e.code });
  };
  // Coalesce motion while the reliable channel is backed up. Buttons carry their position
  // so a delayed move cannot overtake a click or a release.
  function flush() {
    if (!pending || channel?.bufferedAmount >= 256) return;
    pending = false;
    send({ t: 'm', ...touch.point });
  }
  function button(t, b) {
    pending = false;
    send({ t, b, ...touch.point });
  }
  pad.onmousemove = e => {
    if (!active || e.sourceCapabilities?.firesTouchEvents) return;
    const clamp = v => Math.min(1, Math.max(0, v));
    // Ignore cursor warps during lock and unlock transitions.
    if (locked() !== capturing) return;
    if (capturing) {
      if (!e.movementX && !e.movementY) return;
      touch.point.x = clamp(touch.point.x + e.movementX / 1280);
      touch.point.y = clamp(touch.point.y + e.movementY / 720);
    } else {
      const r = pad.getBoundingClientRect();
      touch.point = { x: clamp((e.clientX - r.left) / r.width), y: clamp((e.clientY - r.top) / r.height) };
    }
    pending = true;
    flush();
  };
  pad.onmousedown = e => {
    e.preventDefault();
    if (!active) return start(true);
    buttons.add(e.button);
    button('d', e.button);
  };
  window.addEventListener('mouseup', e => {
    if (buttons.delete(e.button)) button('u', e.button);
  });
  pad.onwheel = e => {
    if (!active) return;
    e.preventDefault();
    const k = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 800 : 1;
    send({ t: 'w', dx: e.deltaX * k, dy: e.deltaY * k });
  };
  pad.onpointerdown = e => {
    if (e.pointerType !== 'touch') return;
    e.preventDefault();
    pad.setPointerCapture(e.pointerId);
    if (!active) return start(false);
    touch.down(e);
  };
  pad.onpointermove = e => {
    if (active && e.pointerType === 'touch' && touch.move(e, pad.getBoundingClientRect())) {
      pending = true;
      flush();
    }
  };
  pad.onpointerup = e => {
    if (active && e.pointerType === 'touch' && touch.up(e)) {
      button('d', 0);
      button('u', 0);
    }
  };
  pad.onpointercancel = stop;
  pad.onclick = e => { if (!active && e.detail === 0) start(false); };
  return (dc, input) => {
    stop();
    targets([]);
    status.textContent = '';
    channel = dc;
    sender = input;
    if (!dc) return;
    dc.onbufferedamountlow = flush;
    dc.onmessage = e => {
      if (channel !== dc) return;
      const msg = JSON.parse(e.data);
      if (msg.t === 'input-ready') sender.ready();
      if (msg.t === 'targets') targets(msg.ids);
      if (msg.t === 'notice') { stop(); status.textContent = msg.msg; }
    };
  };
}
