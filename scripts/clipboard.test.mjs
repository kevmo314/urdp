import { test } from 'node:test';
import assert from 'node:assert/strict';
import { setupClipboard } from '../web/assets/clipboard.js';

test('Command shortcuts transfer only matching clipboard replies on the active connection', async t => {
  const buttons = { copy: {}, paste: {} };
  const writes = [], events = [], messages = [];
  const channel = { readyState: 'open', send: m => events.push(JSON.parse(m)) };
  const nav = {
    platform: 'MacIntel',
    clipboard: {
      writeText: async text => writes.push(text),
      readText: async () => 'paste me',
    },
  };
  const globals = { document: { getElementById: id => buttons[id], hasFocus: () => true }, navigator: nav, window: {} };
  for (const [name, value] of Object.entries(globals)) {
    const old = Object.getOwnPropertyDescriptor(globalThis, name);
    Object.defineProperty(globalThis, name, { configurable: true, value });
    t.after(() => old ? Object.defineProperty(globalThis, name, old) : delete globalThis[name]);
  }
  const clip = setupClipboard(() => channel, m => messages.push(m));
  const key = code => clip.shortcut({ code, metaKey: true });
  assert(key('MetaLeft'));
  assert(key('KeyC'));
  assert.equal(clip.flushMeta(), undefined);
  const [req] = events;
  assert.equal(req.t, 'copy');
  const reply = { t: 'clipboard', id: req.id, c: 'remote' };
  clip.receive({}, reply);
  clip.receive(channel, { ...reply, id: req.id + 1 });
  await Promise.resolve();
  assert.deepEqual(writes, []);
  clip.receive(channel, reply);
  await Promise.resolve();
  assert.deepEqual(writes, ['remote']);
  assert(key('KeyV'));
  await Promise.resolve();
  assert.equal(events[1].t, 'paste');
  assert.equal(events[1].c, 'paste me');
  clip.receive(channel, { t: 'clipboard', id: events[1].id });
  assert(key('MetaLeft'));
  assert.equal(key('KeyZ'), false);
  assert.equal(clip.flushMeta(), 'MetaLeft');
});
