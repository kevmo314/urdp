import assert from 'node:assert/strict';
import test from 'node:test';
import { refreshPeriod, vsyncReport } from '../web/assets/vsync.js';

test('phase spread wraps around the refresh', () => {
  const r = vsyncReport([11.2, 27.6, 11.1, 27.7, 11.3], 16.7, 250);
  assert.equal(r.frames, 5);
  assert.ok(r.spread < 0.6, `spread ${r.spread}`);
  assert.ok(vsyncReport([11, 15, 19, 23, 27], 16.7, 250).spread > 4);
});

test('refresh period ignores dropped ticks but not a variable rate', () => {
  const ticks = Array.from({ length: 120 }, (_, i) => i * 16.7).filter((_, i) => i !== 40);
  assert.ok(Math.abs(refreshPeriod(ticks) - 16.7) < 0.01);
  let t = 0;
  assert.equal(refreshPeriod(Array.from({ length: 120 }, (_, i) => t += 7 + (i * 7) % 11)), undefined);
});
