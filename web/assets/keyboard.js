// Send the same physical codes as a browser keyboard. The host applies its layout.
export function setupKeyboard(connected, sendKey) {
  const panel = document.getElementById('keyboard');
  const toggle = document.getElementById('keyboard-toggle');
  const keys = document.getElementById('keys');
  const held = new Set();
  const modifiers = new Set(['ControlLeft', 'ShiftLeft', 'AltLeft', 'AltRight', 'MetaLeft']);
  const letters = (s) => [...s].map((c) => ['Key' + c, c]);
  const characters = new Map();
  let os;

  function setOS(host) {
    if (os === host) return;
    os = host;
    const mac = os === 'darwin';
    const meta = ['MetaLeft', mac ? '⌘ Cmd' : os === 'windows' ? 'Win' : os === 'linux' ? 'Super' : 'Meta', 1.6];
    const alt = ['AltLeft', mac ? '⌥ Opt' : 'Alt', 1.4];
    const rows = [
      [['Escape', 'Esc'], ...Array.from({ length: 12 }, (_, i) => ['F' + (i + 1)]), ['Delete', mac ? '⌦' : 'Del']],
      [['Backquote', '`', 1, '~'], ...[...'1234567890'].map((d, i) => ['Digit' + d, d, 1, '!@#$%^&*()'[i]]),
        ['Minus', '-', 1, '_'], ['Equal', '=', 1, '+'], ['Backspace', '⌫', 2]],
      [['Tab', 'Tab', 1.5], ...letters('QWERTYUIOP'), ['BracketLeft', '[', 1, '{'], ['BracketRight', ']', 1, '}'], ['Backslash', '\\', 1.5, '|']],
      [['CapsLock', 'Caps', 1.8], ...letters('ASDFGHJKL'), ['Semicolon', ';', 1, ':'], ['Quote', "'", 1, '"'], ['Enter', mac ? 'Return' : 'Enter', 2.2]],
      [['ShiftLeft', 'Shift', 2.2], ...letters('ZXCVBNM'), ['Comma', ',', 1, '<'], ['Period', '.', 1, '>'], ['Slash', '/', 1, '?'], ['ArrowUp', '↑'], ['End', 'End', 1.5]],
      [['ControlLeft', 'Ctrl', 1.5], ...(mac ? [alt, meta] : [meta, alt]), ['Space', 'Space', 4],
        ['AltRight', mac ? 'Opt' : 'AltGr', 1.5], ['Home', 'Home', 1.6], ['ArrowLeft', '←'], ['ArrowDown', '↓'], ['ArrowRight', '→']],
    ];
    characters.clear();
    characters.set(' ', ['Space', false]);
    keys.replaceChildren();
    for (const row of rows) {
      const line = document.createElement('div');
      for (const [code, label = code, width = 1, shifted] of row) {
        const button = document.createElement('button');
        if (/^Key[A-Z]$/.test(code)) {
          characters.set(label.toLowerCase(), [code, false]);
          characters.set(label, [code, true]);
        } else if (shifted) {
          characters.set(label, [code, false]);
          characters.set(shifted, [code, true]);
        }
        button.dataset.code = code;
        button.style.flexGrow = width;
        button.textContent = label;
        if (shifted) {
          button.dataset.plain = label;
          button.dataset.shifted = shifted;
        }
        button.onclick = () => press(code);
        line.append(button);
      }
      keys.append(line);
    }
    update();
  }

  function update() {
    for (const button of keys.querySelectorAll('button')) {
      const { code, plain, shifted } = button.dataset;
      if (modifiers.has(code)) button.setAttribute('aria-pressed', held.has(code));
      if (shifted) button.textContent = held.has('ShiftLeft') ? shifted : plain;
    }
  }

  function press(code) {
    if (!connected()) return;
    if (modifiers.has(code)) {
      if (held.delete(code)) sendKey('ku', code);
      else {
        held.add(code);
        sendKey('kd', code);
      }
      update();
    } else {
      sendKey('kd', code);
      sendKey('ku', code);
      clear();
    }
  }

  function clear() {
    if (!held.size) return;
    for (const code of [...held].reverse()) sendKey('ku', code);
    held.clear();
    update();
  }

  function show(open) {
    if (!open) clear();
    panel.hidden = !open;
    toggle.classList.toggle('on', open);
    toggle.setAttribute('aria-expanded', open);
  }
  toggle.onclick = () => show(panel.hidden);
  const close = () => show(false);
  document.getElementById('keyboard-close').onclick = close;
  new ResizeObserver(() => {
    document.documentElement.style.setProperty('--keyboard-height', panel.offsetHeight + 'px');
  }).observe(panel);
  setOS('');
  function type(ch) {
    const entry = characters.get(ch);
    if (!entry || !connected()) return;
    const [code, shift] = entry;
    if (shift) sendKey('kd', 'ShiftLeft');
    press(code);
    if (shift) sendKey('ku', 'ShiftLeft');
  }
  return { setOS, clear, close, type, held: (code) => held.has(code) };
}
