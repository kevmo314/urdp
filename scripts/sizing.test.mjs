import { test } from 'node:test';
import assert from 'node:assert/strict';
import { clientSize, popupSize } from '../web/assets/sizing.js';

test('client sizing uses logical pixels unless device pixels are requested', () => {
  for (const dpr of [1, 1.25, 2, 3]) {
    assert.deepEqual(clientSize(1280, 800, '100', dpr), { width: 1280, height: 800 });
    assert.deepEqual(clientSize(1280, 800, '125', dpr), { width: 1024, height: 640 });
  }
  assert.deepEqual(clientSize(1280, 800, 'device', 2), { width: 2560, height: 1600 });
  assert.deepEqual(clientSize(513, 341, '150', 2), { width: 342, height: 228 });
});

test('popup dimensions preserve logical size within screen bounds', () => {
  const screen = { availWidth: 1440, availHeight: 900 };
  const win = { width: 1000, height: 640 };
  assert.deepEqual(popupSize(win, screen, 1), win);
  assert.deepEqual(popupSize(win, screen, .5), { width: 500, height: 320 });
  assert.deepEqual(popupSize({ width: 2400, height: 1800 }, screen, 1), { width: 1080, height: 810 });
});
