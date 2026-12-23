// Only accept a host reply for a request made by the focused viewer.
// epoch changes when the click that chose where to paste may have been lost.
export function setupClipboard(channel, notify, send = m => channel().send(JSON.stringify(m)), epoch = () => 0) {
  const apple = /Mac|iPhone|iPad/.test(navigator.platform);
  let sequence = 0, pending, meta;
  function transfer(t, c = '') {
    const ch = channel();
    return new Promise((resolve, reject) => {
      if (ch?.readyState !== 'open') throw Error('Not connected');
      if (pending) throw Error('Clipboard is busy');
      const id = ++sequence;
      const msg = { t, id, c };
      const bytes = new TextEncoder();
      if (bytes.encode(c).length > 32768 || bytes.encode(JSON.stringify(msg)).length > 64000) {
        throw Error('Clipboard text too large (32 KiB maximum)');
      }
      send(msg);
      const timer = setTimeout(() => cancel('Clipboard timed out'), 5000);
      pending = { id, ch, resolve, reject, timer };
    });
  }
  function cancel(reason = 'Clipboard transfer cancelled') {
    meta = null;
    if (!pending) return;
    clearTimeout(pending.timer);
    pending.reject(Error(reason));
    pending = null;
  }
  function receive(ch, m) {
    if (!pending || pending.ch !== ch || pending.id !== m.id) return;
    if (m.t === 'clipboard-error') return cancel(m.c);
    clearTimeout(pending.timer);
    pending.resolve(m.c);
    pending = null;
  }
  async function copy() {
    try {
      if (!navigator.clipboard?.writeText) throw Error('Copy requires HTTPS');
      // Start the write inside the gesture, including on Safari. Resolve
      // the plain text only after the host app updates its clipboard.
      if (window.ClipboardItem && navigator.clipboard.write) {
        const text = transfer('copy').then(s => new Blob([s], { type: 'text/plain' }));
        await navigator.clipboard.write([new ClipboardItem({ 'text/plain': text })]);
      } else {
        await navigator.clipboard.writeText(await transfer('copy'));
      }
      notify('Copied');
    } catch (err) { notify(err.message); }
  }
  async function paste() {
    try {
      if (!navigator.clipboard?.readText) throw Error('Paste requires HTTPS');
      const ch = channel(), started = epoch();
      const text = await navigator.clipboard.readText();
      if (!text) throw Error('No text to paste');
      if (!document.hasFocus() || ch !== channel()) return;
      if (started !== epoch()) throw Error('Connection interrupted. Paste again.');
      await transfer('paste', text);
    } catch (err) { notify(err.message); }
  }
  document.getElementById('copy').onclick = copy;
  document.getElementById('paste').onclick = paste;
  // Delay Command until its chord is known, so Cmd+C/V never opens the
  // Windows Start menu. Other shortcuts still send their physical codes.
  function flushMeta() {
    if (meta) {
      const code = meta;
      meta = null;
      return code;
    }
  }
  function shortcut(e) {
    if (apple && e.code.startsWith('Meta')) {
      if (!e.repeat) meta = e.code;
      return true;
    }
    if (!navigator.clipboard || e.shiftKey || e.altKey || !(apple ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey)) return false;
    if (e.code !== 'KeyC' && e.code !== 'KeyV') return false;
    meta = null;
    if (!e.repeat) (e.code === 'KeyC' ? copy : paste)();
    return true;
  }
  return { receive, cancel, shortcut, flushMeta };
}
