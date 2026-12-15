// Keep the pointer in stream coordinates across lifts, rotation and keyboard resize.
export class Trackpad {
  point = { x: 0.5, y: 0.5 };
  fingers = new Set();

  down(e) {
    this.fingers.add(e.pointerId);
    this.start = this.fingers.size === 1 ? e : null;
    this.last = null;
  }

  move(e, rect) {
    if (this.start?.pointerId !== e.pointerId || !rect.width || !rect.height) return;
    const prev = this.last || this.start;
    const dx = e.clientX - prev.clientX, dy = e.clientY - prev.clientY;
    if (!this.last && Math.hypot(dx, dy) < 5) return;
    this.last = e;
    const clamp = v => Math.max(0, Math.min(1, v));
    return this.point = {
      x: clamp(this.point.x + dx / rect.width),
      y: clamp(this.point.y + dy / rect.height),
    };
  }

  up(e) {
    this.fingers.delete(e.pointerId);
    if (this.start?.pointerId !== e.pointerId) return false;
    const tap = !this.last && e.timeStamp - this.start.timeStamp < 500 &&
      Math.hypot(e.clientX - this.start.clientX, e.clientY - this.start.clientY) < 5;
    this.start = null;
    return tap;
  }

  cancel() {
    this.fingers.clear();
    this.last = this.start = null;
  }
}

export function setupMobile({ video, hud, overlay, rect, norm, move, send, keyboard }) {
  if (!navigator.maxTouchPoints) return;
  const byID = id => document.getElementById(id);
  const pointer = byID('pointer'), typing = byID('typing');
  const pad = new Trackpad();
  let active = false, visible = false, windows = false, focusTimer, tapID = 0;
  document.documentElement.classList.add('touch');
  function option(id, changed) {
    const button = byID(id);
    button.hidden = false;
    const key = 'urdp.' + id;
    function set(on) {
      button.classList.toggle('on', on);
      button.setAttribute('aria-pressed', on);
      changed?.(on);
    }
    const enabled = () => button.classList.contains('on');
    let initial = true;
    try { initial = localStorage.getItem(key) !== 'false'; } catch {}
    set(initial);
    button.onclick = () => {
      set(!enabled());
      try { localStorage.setItem(key, enabled()); } catch {}
    };
    return enabled;
  }

  function draw() {
    pointer.toggleAttribute('hidden', !active || !visible);
    if (!active || !visible) return;
    const r = rect();
    const x = r.left + pad.point.x * r.width, y = r.top + pad.point.y * r.height;
    pointer.style.transform = `translate(${x - 2}px, ${y - 2}px)`;
  }
  const relative = option('trackpad', on => {
    pad.cancel();
    video.classList.toggle('relative', on);
    visible = on;
    draw();
    byID('gesture-tip').hidden = false;
    byID('gesture-tip').textContent = on ? 'Drag to move. Tap anywhere to click.' : 'Tap directly on the target.';
  });
  const auto = option('auto-keyboard');
  const button = byID('device-keyboard');
  button.hidden = false;
  byID('keyboard-toggle').textContent = 'Keys';
  function openKeyboard() {
    keyboard.close();
    overlay(false);
    if (document.activeElement === typing) typing.blur();
    typing.focus({ preventScroll: true });
    typing.setSelectionRange(1, 1);
  }
  button.onclick = openKeyboard;
  // Leave one character before the caret so mobile keyboards emit deletion.
  function clear() {
    typing.value = '\u200b';
    typing.setSelectionRange(1, 1);
  }
  clear();
  const key = c => {
    send({ t: 'kd', c });
    send({ t: 'ku', c });
  };
  function commit() {
    const text = typing.value.replace(/^\u200b/, '');
    if (!typing.value) key('Backspace');
    clear();
    for (const ch of text) {
      if (ch === '\n') key('Enter');
      else if (ch === '\t') key('Tab');
      else if (windows) send({ t: 'text', c: ch });
      else keyboard.type(ch);
    }
  }
  typing.oninput = e => { if (!e.isComposing) commit(); };
  typing.oncompositionend = () => queueMicrotask(commit);
  typing.onblur = clear;
  function resize() {
    const viewport = window.visualViewport;
    const inset = viewport && document.activeElement === typing ? Math.max(0, innerHeight - viewport.height) : 0;
    document.documentElement.style.setProperty('--device-inset', inset + 'px');
  }
  window.visualViewport?.addEventListener('resize', resize);
  typing.addEventListener('blur', resize);
  typing.addEventListener('focus', resize);

  video.addEventListener('pointerdown', e => {
    if (e.pointerType !== 'touch') return;
    e.preventDefault(); // suppress compatibility mouse events
    clearTimeout(focusTimer);
    tapID++;
    pad.down(e);
    visible = relative();
    draw();
  });
  video.addEventListener('pointermove', e => {
    if (e.pointerType !== 'touch' || !relative()) return;
    const p = pad.move(e, rect());
    if (!p) return;
    move(p);
    if (document.documentElement.classList.contains('native')) {
      const r = rect();
      const x = r.left + p.x * r.width, y = r.top + p.y * r.height;
      window.scrollBy(Math.min(0, x - 20) + Math.max(0, x - innerWidth + 20),
        Math.min(0, y - 20) + Math.max(0, y - innerHeight + 20));
    }
    draw();
  });
  video.addEventListener('pointerup', e => {
    if (e.pointerType !== 'touch' || !pad.up(e)) return;
    if (!relative()) pad.point = norm(e);
    send({ t: 'd', b: 0, ...pad.point });
    send({ t: 'u', b: 0, ...pad.point });
    // Use the gesture synchronously when the host already signaled an I-beam.
    // Direct taps change the pointer location, so the old cursor is unreliable.
    if (document.activeElement === typing) return;
    if (auto() && relative() && video.style.cursor === 'text') openKeyboard();
    else if (auto() && windows) focusTimer = setTimeout(() => send({ t: 'caret', c: String(tapID) }), 110);
  });
  function reset() {
    pad.cancel();
    clearTimeout(focusTimer);
    tapID++;
    typing.blur();
  }
  return {
    draw, reset,
    host(os) { windows = os === 'windows'; },
    caret(id) {
      if (id === String(tapID) && active && auto() && hud.hidden && document.hasFocus()) openKeyboard();
    },
    mouse(point) {
      pad.point = point;
      if (visible) { visible = false; draw(); }
    },
    stream(on) {
      active = on;
      draw();
    },
  };
}
