import { test } from 'node:test';
import assert from 'node:assert/strict';
import { GamepadForwarder } from '../web/assets/gamepads.js';

function setup() {
  const pads = new GamepadForwarder();
  const sent = [], reliable = [];
  const buttons = { readyState: "open", send: msg => reliable.push(JSON.parse(msg)) };
  const channel = { bufferedAmount: 0, readyState: 'open', send: msg => sent.push(JSON.parse(msg)) };
  const devices = [];
  const browser = { getGamepads: () => devices };
  const poll = (now = 0) => pads.poll(channel, buttons, browser, now);
  return { pads, sent, channel, buttons, reliable, devices, poll };
}
const pad = (index, mapping = 'standard') => ({
  index, mapping, connected: true, buttons: [{ value: 1 }], axes: [0.12345],
});

test('unmapped and sparse devices get stable slots, capped at four', () => {
  const { devices, poll, sent } = setup();
  devices.push(null, pad(8, ''), pad(9), pad(10), pad(11), pad(12));
  assert.match(poll(), /device order/);
  assert.deepEqual(sent.map(m => m.i), [0, 1, 2, 3]);
  assert.deepEqual(sent[0], { i: 0, seq: 1, edge: 1, b: [1], a: [0.123] });
  devices[1] = null;
  poll();
  assert.deepEqual(sent.slice(4), [{ i: 0, gone: true, seq: 5, edge: 2 }, { i: 0, seq: 6, edge: 3, b: [1], a: [0.123] }]);
});

test('refresh on change, timeout and reconnect', () => {
  const { devices, poll, sent, channel, buttons, pads } = setup();
  devices.push(pad(0));
  poll();
  poll(5);
  assert.equal(sent.length, 1);
  devices[0].buttons[0].value = 0;
  poll(101);
  poll(352);
  pads.poll({ ...channel }, buttons, { getGamepads: () => devices }, 353);
  assert.deepEqual(sent.map(m => m.b[0]), [1, 0, 0, 0]);
});

test('distinguish missing gesture, blocked access and missing API', () => {
  const { poll, channel, buttons, pads } = setup();
  assert.match(poll(), /press A/);
  assert.match(pads.poll(channel, buttons, {}, 0), /unavailable/);
  assert.match(pads.poll(channel, buttons, { getGamepads() { throw Error('denied'); } }, 0), /blocked/);
});

test('buttons bypass queued motion, held state refreshes and stale positions are coalesced', () => {
  const { devices, poll, channel, sent, reliable } = setup();
  devices.push(pad(0));
  poll();
  poll(50);
  assert.equal(sent.length, 2);
  assert.equal(reliable.length, 1);
  channel.bufferedAmount = 1000;
  devices[0].axes[0] = 0.5;
  poll(60);
  devices[0].buttons[0].value = 0;
  poll(70);
  devices[0].axes[0] = 1;
  poll(80);
  assert.equal(sent.length, 2);
  assert.deepEqual(reliable.map(m => m.b[0]), [1, 0]);
  channel.bufferedAmount = 0;
  poll(90);
  assert.equal(sent.at(-1).a[0], 1);
  assert.equal(sent.at(-1).edge, 2);
  devices.length = 0;
  poll(100);
  assert.equal(reliable.at(-1).gone, true);
  assert.deepEqual(reliable.at(-1), sent.at(-1));
});

test('analog trigger motion does not flood the reliable channel', () => {
  const { devices, poll, sent, reliable } = setup();
  const trigger = { value: 0 };
  devices.push({ ...pad(0), buttons: [...Array(6).fill({ value: 0 }), trigger] });
  for (const [index, value] of [0, 0.1, 0.2, 0.6, 0.9, 1, 0].entries()) {
    trigger.value = value;
    poll(index * 16);
  }
  assert.deepEqual(reliable.map(m => m.b[6]), [0, 0.1, 0.6, 0]);
  assert.equal(sent.length, 7);
});

test('keeps the restart number of a connection first polled after its restart', () => {
  const { devices, channel, buttons, pads, poll, sent } = setup();
  pads.bind(channel, buttons);
  pads.restart = 1;
  devices.push(pad(0));
  poll();
  assert.equal(sent[0].restart, 1);
});

test('rumble plays on the pad in the slot, not at its browser index', () => {
  const { pads, devices, poll } = setup();
  const browser = { getGamepads: () => devices };
  const played = [];
  const vibrationActuator = {
    playEffect: async (...effect) => played.push(effect),
    reset: async () => played.push('reset'),
  };
  devices.push(null, pad(1), { ...pad(3), vibrationActuator });
  pads.rumble({ i: 0, strong: 1, weak: 1 }, browser); // no slots yet
  poll();
  pads.rumble({ i: 0, strong: 1, weak: 1 }, browser); // no motors
  pads.rumble({ i: 1, strong: 65535, weak: 0 }, browser);
  pads.rumble({ i: 1, strong: 0, weak: 0 }, browser);
  assert.deepEqual(played, [
    ['dual-rumble', { duration: 800, strongMagnitude: 1, weakMagnitude: 0 }],
    'reset',
  ]);
});

test('a transition repeats on every poll at first', () => {
  const { devices, sent, reliable, poll } = setup();
  devices.push({ ...pad(0), buttons: [{ value: 0 }] });
  poll();
  devices[0].buttons[0].value = 1;
  sent.length = reliable.length = 0;
  for (let t = 1000; t < 1100; t += 20) poll(t);
  assert.equal(sent.length, 5);
  assert.ok(sent.every(m => m.edge === 2 && m.b[0] === 1));
  assert.equal(reliable.length, 1);
  poll(1120);
  assert.equal(sent.length, 5);
});
