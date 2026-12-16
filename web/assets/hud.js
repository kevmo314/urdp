// Desktop hover leaves the video unobstructed during normal use. Manual
// mode keeps the panel closed even when working along the top edge.
export function setupHUD(hud, video) {
  const menu = document.getElementById('hud-toggle');
  const collapse = document.getElementById('collapse');
  const options = document.getElementById('stream-options');
  const panel = document.getElementById('stream-panel');
  function configure(open) {
    panel.hidden = !open;
    options.setAttribute('aria-expanded', open);
    hud.scrollTop = 0;
  }
  options.onclick = () => configure(panel.hidden);
  hud.addEventListener('keydown', e => {
    if (e.key === 'Escape') show(false);
  });
  hud.addEventListener('change', e => e.target.blur());
  const touch = navigator.maxTouchPoints > 0;
  let manual = touch, corner = 'top-right', active = false;
  try {
    manual ||= localStorage.getItem('urdp.hud.manual') === 'true';
    corner = localStorage.getItem('urdp.hud.corner') || corner;
  } catch { /* storage unavailable */ }

  function show(open) {
    if (!open) {
      configure(false);
      if (hud.contains(document.activeElement)) document.activeElement.blur();
    }
    hud.hidden = !open;
    menu.setAttribute('aria-expanded', open);
    menu.textContent = open ? '×' : '☰';
  }
  function layout() {
    document.documentElement.classList.toggle('hud-left', manual && corner.endsWith('left'));
    document.documentElement.classList.toggle('hud-bottom', manual && corner.startsWith('bottom'));
    hud.classList.toggle('manual', manual);
    menu.hidden = !active || !manual;
    collapse.hidden = touch;
    collapse.textContent = manual ? 'Restore hover' : 'Collapse';
  }
  collapse.onclick = () => {
    manual = !manual;
    try { localStorage.setItem('urdp.hud.manual', manual); } catch {}
    layout();
    show(!manual);
  };
  window.addEventListener('pointermove', e => {
    if (document.pointerLockElement === video || e.target.id === 'record-stop' || !active || manual || !panel.hidden || e.pointerType === 'touch') return;
    const open = e.clientY <= 48 || hud.matches(':hover');
    if (hud.hidden === open) show(open);
  });
  video.addEventListener('pointerdown', () => {
    if (!hud.hidden) show(false);
  });

  // Drag freely, then snap to a corner so rotation and resizing cannot
  // strand the button outside the viewport.
  let start, dragged;
  menu.onpointerdown = e => {
    if (!e.isPrimary || e.button !== 0) return;
    start = e;
    dragged = false;
    menu.setPointerCapture(e.pointerId);
  };
  menu.onpointermove = e => {
    if (start?.pointerId !== e.pointerId) return;
    const x = e.clientX - start.clientX, y = e.clientY - start.clientY;
    if (!dragged && Math.hypot(x, y) < 6) return;
    dragged = true;
    menu.style.transform = `translate(${x}px, ${y}px)`;
  };
  menu.onpointerup = menu.onpointercancel = e => {
    if (start?.pointerId !== e.pointerId) return;
    start = null;
    menu.style.transform = '';
    if (e.type === 'pointercancel') return;
    // Touch browsers may suppress the first compatibility click after a drag.
    if (!dragged) return show(hud.hidden);
    corner = (e.clientY < innerHeight / 2 ? 'top-' : 'bottom-') +
      (e.clientX < innerWidth / 2 ? 'left' : 'right');
    try { localStorage.setItem('urdp.hud.corner', corner); } catch {}
    layout();
  };
  menu.onclick = e => {
    if (!e.detail) show(hud.hidden); // keyboard or assistive technology
  };
  return {
    show,
    stream(on) {
      active = on;
      layout();
      show(on && !manual);
    },
  };
}
