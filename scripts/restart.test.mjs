import { test } from 'node:test';
import assert from 'node:assert/strict';
import { pathFinder, restartICE, watchSilence } from '../web/assets/restart.js';

class Peer extends EventTarget {
  connectionState = 'disconnected';
  iceGatheringState = 'complete'; // still, from the first connection
  offers = 0;
  listeners = 0;
  addEventListener(...args) { this.listeners++; super.addEventListener(...args); }
  removeEventListener(...args) { this.listeners--; super.removeEventListener(...args); }
  async createOffer({ iceRestart }) {
    assert.ok(iceRestart);
    return { type: 'offer', sdp: `offer ${++this.offers}\na=ice-ufrag:u${this.offers}` };
  }
  async setLocalDescription(offer) {
    this.localDescription = { ...offer };
    // An earlier gathering can end just now.
    this.dispatchEvent(new Event('icegatheringstatechange'));
    this.iceGatheringState = 'gathering';
    this.dispatchEvent(new Event('icegatheringstatechange'));
    setTimeout(() => {
      this.localDescription.sdp += ' candidate';
      this.iceGatheringState = 'complete';
      this.dispatchEvent(new Event('icegatheringstatechange'));
    });
  }
  async setRemoteDescription(answer) {
    this.answer = answer;
    this.path = `u${this.offers}`;
  }
  path = 'u0';
  received = 5;
  async getStats() {
    if (this.live) this.received++;
    return stats(['pair', { state: 'succeeded', localCandidateId: 'l', bytesReceived: this.received }], 'pair', this.path);
  }
  live = true;
}

// stats builds a report with one candidate pair of the given local ufrag.
const stats = ([id, pair], selected, ufrag) => new Map([
  [id, { type: 'candidate-pair', id, ...pair }],
  ['l', { type: 'local-candidate', id: 'l', usernameFragment: ufrag }],
  ['t', { type: 'transport', id: 't', selectedCandidatePairId: selected }],
]);
let attempt = 0;
const options = { offerSDP: sdp => sdp, current: () => true, nextAttempt: () => ++attempt };

test('retries with fresh candidates until the host is reachable', async (t) => {
  const pc = new Peer(), bodies = [];
  t.mock.method(globalThis, 'fetch', async (url, { body }) => {
    assert.equal(url, '/api/restart');
    bodies.push(JSON.parse(body));
    if (bodies.length < 3) throw new TypeError('network down');
    return { ok: true, json: async () => ({ type: 'answer', sdp: 'answer' }) };
  });
  assert.equal(await restartICE(pc, 'secret', options), true);
  assert.deepEqual(bodies.at(-1), { type: 'offer', sdp: 'offer 3\na=ice-ufrag:u3 candidate', restart: 'secret', attempt: 3 });
  assert.equal(pc.listeners, 0);
  assert.equal(pc.answer.sdp, 'answer');
});

test('waits for a slow host, repeating the same offer', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let now = 0, done;
  t.mock.method(performance, 'now', () => now);
  const pc = new Peer(), bodies = [], signals = [];
  t.mock.method(globalThis, 'fetch', async (url, { body, signal }) => {
    bodies.push(body);
    signals.push(signal);
    // The host waits up to 5s for STUN.
    await new Promise(resolve => setTimeout(resolve, 5000 - now));
    signal.throwIfAborted();
    return { ok: true, json: async () => ({ type: 'answer', sdp: 'answer' }) };
  });
  const restart = restartICE(pc, 'secret', options).then(ok => { done = ok; });
  while (now < 8000 && done === undefined) {
    for (let i = 0; i < 20; i++) await Promise.resolve();
    now += 50;
    t.mock.timers.tick(50);
  }
  await restart;
  assert.equal(done, true);
  assert.equal(new Set(bodies).size, 1);
  assert.ok(bodies.length > 1 && bodies.length <= 4);
  assert.ok(signals.every(s => s.aborted));
});

test('only data on a working path of the new restart counts', async () => {
  const pair = (more) => ['p', { state: 'succeeded', localCandidateId: 'l', requestsReceived: 1, ...more }];
  const found = (report, old = []) => pathFinder({ getStats: async () => report }, 'new', new Set(old))();
  assert.equal(await found(stats(pair(), 'p', 'new')), true);
  assert.equal(await found(stats(pair(), 'other', 'new')), false, 'not selected');
  assert.equal(await found(stats(pair(), 'p', 'old')), false, 'previous path');
  assert.equal(await found(stats(pair({ state: 'in-progress' }), 'p', 'new')), false, 'unproven');
  assert.equal(await found(stats(pair({ requestsReceived: 0 }), 'p', 'new')), false, 'nothing arrived');
  // Browsers that report less.
  assert.equal(await found(stats(pair({ nominated: true }), undefined, undefined)), true);
  assert.equal(await found(stats(pair({ nominated: true }), undefined, undefined), ['p']), false, 'pair from before');
});

test('traffic on any pair is a sign of life, and a replaced connection is left alone', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let now = 0, n = 0, live = true, lost = 0, open = true;
  t.mock.method(performance, 'now', () => now);
  const pc = { getStats: async () => {
    if (live) n++;
    else if (now > 12000) open = false; // replaced meanwhile
    return stats(['p', { nominated: true, bytesReceived: n }]);
  } };
  watchSilence(pc, { current: () => open, lost: async () => { lost++; } });
  const run = async (until) => {
    while (now < until) {
      for (let i = 0; i < 10; i++) await Promise.resolve();
      now += 100;
      t.mock.timers.tick(100);
    }
  };
  await run(10000);
  live = false;
  await run(12000);
  for (let i = 0; i < 10; i++) await Promise.resolve();
  now = 20000;
  await run(22000);
  assert.equal(lost, 0);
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
  pc.live = false;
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
