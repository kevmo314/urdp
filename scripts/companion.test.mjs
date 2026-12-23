import { test } from 'node:test';
import assert from 'node:assert/strict';
import { setupCompanion } from '../web/assets/companion.js';

test('input only targets a live stream, coalesces movement and releases on blur or stream loss', () => {
  const sent = [];
  const dc = { readyState: 'open', bufferedAmount: 0, send: data => sent.push(JSON.parse(data)) };
  const pad = {
    classList: { toggle() {} }, focus() {}, setPointerCapture() {},
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 400, height: 200 }),
  };
  const target = {
    disabled: true, options: [],
    replaceChildren() { this.options = []; },
    add(o) { if (!this.options.length) this.value = o.value; this.options.push(o); },
  };
  const elements = { trackpad: pad, target };
  globalThis.document = Object.assign(new EventTarget(), { getElementById: id => elements[id] || {} });
  globalThis.window = new EventTarget();
  globalThis.Option = class { constructor(text, value) { this.text = text; this.value = value; } };
  const key = { code: 'ControlLeft', repeat: false, preventDefault() {} };
  const mouse = { clientX: 300, clientY: 50, button: 2, preventDefault() {} };
  try {
    const connect = setupCompanion();
    connect(dc, { send: e => dc.send(JSON.stringify(e)), ready() {} });
    const targets = ids => dc.onmessage({data: JSON.stringify({ t: 'targets', ids })});
    assert.ok(pad.disabled);
    targets(['', 'display2']);
    pad.onkeydown(key);
    assert.deepEqual(sent, []);
    pad.onmousedown(mouse);
    pad.onkeydown(key);
    dc.bufferedAmount = 512;
    pad.onmousemove(mouse);
    pad.onmousemove({ ...mouse, clientX: 200 });
    assert.deepEqual(sent, [{ t: 'target', c: '' }, { t: 'kd', c: 'ControlLeft', r: false }]);
    dc.bufferedAmount = 0;
    dc.onbufferedamountlow();
    assert.deepEqual(sent.at(-1), { t: 'm', x: .5, y: .25 });
    pad.onmousedown(mouse);
    assert.deepEqual(sent.at(-1), { t: 'd', b: 2, x: .5, y: .25 });
    window.dispatchEvent(new Event('blur'));
    assert.deepEqual(sent.at(-1), { t: 'reset' });
    target.value = 'display2';
    target.onchange();
    pad.onmousedown(mouse);
    assert.deepEqual(sent.at(-1), { t: 'target', c: 'display2' });
    targets(['']);
    assert.deepEqual(sent.at(-1), { t: 'reset' });
    connect(null);
    targets(['display2']);
    assert.ok(pad.disabled);
  } finally {
    delete globalThis.document;
    delete globalThis.window;
    delete globalThis.Option;
  }
});
