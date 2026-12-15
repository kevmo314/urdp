import { test } from 'node:test';
import assert from 'node:assert/strict';
import { Trackpad } from '../web/assets/mobile.js';

const finger = (clientX, clientY, timeStamp = 0, pointerId = 1) => ({ clientX, clientY, timeStamp, pointerId });
const rect = { width: 400, height: 200 };

test('a drag moves relative to the picture, a later tap preserves the position', () => {
  const pad = new Trackpad();
  pad.down(finger(20, 50));
  assert.deepEqual(pad.move(finger(120, 0), rect), { x: .75, y: .25 });
  assert.equal(pad.up(finger(120, 0)), false);
  pad.down(finger(350, 180));
  assert.equal(pad.move(finger(352, 181), rect), undefined);
  assert.equal(pad.up(finger(352, 181, 80)), true);
  assert.deepEqual(pad.point, { x: .75, y: .25 });
});

test('motion clamps at the edge and can reverse immediately', () => {
  const pad = new Trackpad();
  pad.down(finger(0, 300));
  assert.deepEqual(pad.move(finger(320, 10), rect), { x: 1, y: 0 });
  assert.deepEqual(pad.move(finger(300, 20), rect), { x: .95, y: .05 });
});

test('cancel, multi-touch and long holds never click', () => {
  const pad = new Trackpad();
  const a = finger(40, 20), b = finger(80, 100, 10, 2);
  pad.down(a);
  pad.cancel();
  assert.equal(pad.up(a), false);
  pad.down(a);
  pad.down(b);
  assert.equal(pad.up(b), false);
  assert.equal(pad.up(a), false);
  pad.down(a);
  assert.equal(pad.up(finger(40, 20, 600)), false);
});
