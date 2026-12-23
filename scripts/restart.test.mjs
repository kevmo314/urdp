import { test } from 'node:test';
import assert from 'node:assert/strict';
import { restartICE, watchSilence } from '../web/assets/restart.js';

class Peer extends EventTarget {
  connectionState = 'disconnected';
  iceGatheringState = 'complete'; // still, from the first connection
  offers = 0;
  async createOffer({ iceRestart }) {
    assert.ok(iceRestart);
    return { type: 'offer', sdp: `offer ${++this.offers}` };
  }
  async setLocalDescription(offer) {
    this.localDescription = { ...offer };
    setTimeout(() => {
      this.localDescription.sdp += ' candidate';
      this.iceGatheringState = 'complete';
      this.dispatchEvent(new Event('icegatheringstatechange'));
    });
  }
  async setRemoteDescription(answer) {
    this.answer = answer;
    this.received++;
  }
  received = 5;
  async getStats() {
    return new Map([['pair', { type: 'candidate-pair', id: 'pair', bytesReceived: this.received }]]);
  }
}
const options = { offerSDP: sdp => sdp, current: () => true };

test('retries with fresh candidates until the host is reachable', async (t) => {
  const pc = new Peer(), bodies = [];
  t.mock.method(globalThis, 'fetch', async (url, { body }) => {
    assert.equal(url, '/api/restart');
    bodies.push(JSON.parse(body));
    if (bodies.length < 3) throw new TypeError('network down');
    return { ok: true, json: async () => ({ type: 'answer', sdp: 'answer' }) };
  });
  assert.equal(await restartICE(pc, 'secret', options), true);
  assert.deepEqual(bodies.at(-1), { type: 'offer', sdp: 'offer 3 candidate', restart: 'secret' });
  assert.equal(pc.answer.sdp, 'answer');
});

test('gives up at once when the host has dropped the session', async (t) => {
  const pc = new Peer();
  const fetch = t.mock.method(globalThis, 'fetch', async () => ({ ok: false, status: 404 }));
  assert.equal(await restartICE(pc, 'secret', options), false);
  assert.equal(fetch.mock.callCount(), 1);
});

test('stops when the viewer has moved on', async (t) => {
  const fetch = t.mock.method(globalThis, 'fetch', async () => assert.fail('must not ask'));
  assert.equal(await restartICE(new Peer(), 'secret', { ...options, current: () => false }), false);
  assert.equal(fetch.mock.callCount(), 0);
});

test('notices a silent host before the browser does, once', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let now = 0, lost = 0, current = true;
  t.mock.method(performance, 'now', () => now);
  const pc = new Peer();
  const watching = watchSilence(pc, { current: () => current, lost: async () => { lost++; } });
  const advance = async (ms, traffic) => {
    for (let end = now + ms; now < end;) {
      if (traffic) pc.received++;
      now += 500;
      for (let i = 0; i < 10; i++) await Promise.resolve();
      t.mock.timers.tick(500);
      for (let i = 0; i < 10; i++) await Promise.resolve();
    }
  };
  await advance(10000, true);
  assert.equal(lost, 0);
  await advance(2500, false);
  assert.equal(lost, 0);
  await advance(1500, false);
  assert.equal(lost, 1);
  current = false;
  await advance(500, false);
  await watching;
});
