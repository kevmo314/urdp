// Input goes to the host as one ordered stream on an unordered channel
// without retransmits. Events are repeated until the host acknowledges them,
// instead of waiting for an SCTP timeout. Nothing in the stream is ever
// skipped: if the host stops making progress or either channel closes, the
// viewer reconnects. When the connection was lost and found, both sides drop
// what wasn't applied and start a new generation of the stream. Pasted text
// is too big for a packet and goes on the reliable channel; the paste event
// waits for it on the host. The host half is internal/server/fastinput.go.
const MAX_PACKET = 1100; // bytes of events: one datagram
const WINDOW = 8 * MAX_PACKET; // unacknowledged bytes; bulk typing waits for acknowledgements
const MOTION_MS = 8; // wheel and motion events within this long share a packet; double on long paths
const BATCH_MS = 2; // so do other events sent this close together
const MAX_WHEEL = 2000; // the host applies at most 20 notches per event
const STALL_MS = 10000;
const MAX_QUEUE = 50000; // events, counting those not sent yet
const MAX_PASTES = 8; // the host's limit
const MAX_RTT = 1000; // longer samples come from sleep
// The host may move on by several generations while it can't tell us.
const GENERATION_STEP = 1000;

const utf8 = new TextEncoder();

// From an acknowledgement. The limit leaves room for GENERATION_STEP.
const valid = n => Number.isInteger(n) && n >= 0 && n <= 2 ** 52;

function encode(event) {
  const json = JSON.stringify(event);
  return { event, json, bytes: utf8.encode(json).length + 1 };
}

export class InputSender {
  // 'reliable' until the host announces the fast channel and it's open, then
  // 'fast'. 'failed' is final: nothing is sent anymore.
  state = 'reliable';
  queue = []; // unacknowledged {seq, event, json, bytes, at: when last sent}
  generation = 0; // omitted from messages while it's 0
  seq = 0; // last event queued in this generation
  sentSeq = 0; // last event sent
  packet = 0;
  sentAt = new Map(); // packet id -> time
  rtt = 100;
  lastSend = -Infinity;
  progressAt = 0; // when the host last acknowledged something new
  waited = 0; // time awake since then
  checked = 0; // when that was last added to
  full = false; // nothing new can be sent before an ack or the next resend

  // onfail is called once if input can't continue. Reconnect then. onrestart
  // is called when the host has let go of everything held.
  constructor(reliable, fast, onfail, onrestart = () => {}, clock = {
    now: () => performance.now(), set: (f, ms) => setTimeout(f, ms), clear: id => clearTimeout(id),
  }) {
    Object.assign(this, { reliable, fast, onfail, onrestart, clock });
    fast.addEventListener('message', e => {
      let msg;
      try { msg = JSON.parse(e.data); } catch { return; }
      if (msg && typeof msg === 'object') this.ack(msg);
    });
    fast.addEventListener('open', () => this.start());
    // An old host may refuse the channel. Input stays reliable then.
    fast.addEventListener('close', () => { if (this.state === 'fast') this.fail(); });
    reliable.addEventListener('close', () => this.fail());
  }

  // The host has said that it reads the fast channel. Older hosts never do.
  ready() {
    this.announced = true;
    this.start();
  }

  // Input already sent on the reliable channel comes before the stream.
  start() {
    if (!this.announced || this.state !== 'reliable' ||
      this.fast.readyState !== 'open' || this.reliable.readyState !== 'open') return;
    this.reliable.send(JSON.stringify({ t: 'input-start' }));
    this.state = 'fast';
  }

  send(event) {
    if (this.reliable.readyState !== 'open' || this.state === 'failed' || this.suspended) return;
    if (this.state === 'reliable') return this.reliable.send(JSON.stringify(event));
    if (event.t === 'paste') {
      if (this.queue.filter(item => item.event.t === 'paste').length >= MAX_PASTES) throw Error('Clipboard is busy');
      this.reliable.send(JSON.stringify({ ...event, t: 'paste-text', g: this.generation || undefined }));
      event = { t: 'paste', id: event.id };
    }
    this.push(event);
  }

  push(event) {
    const now = this.clock.now();
    const motion = event.t === 'w' || event.t === 'm';
    if (!this.queue.length) this.progress();
    if (!motion || !this.merge(event)) {
      if (this.queue.length >= MAX_QUEUE) return this.fail();
      this.queue.push({ seq: ++this.seq, ...encode(event) });
    }
    if (this.full) return; // until an acknowledgement or the next resend
    const share = !motion ? BATCH_MS : this.rtt < 60 ? MOTION_MS : 2 * MOTION_MS;
    const wait = this.lastSend + share - now;
    if (wait > 0) this.schedule(wait);
    else this.flush();
  }

  // Fold motion into the last event if that hasn't been sent yet.
  merge(event) {
    const tail = this.queue.at(-1);
    if (!tail || tail.at !== undefined || tail.event.t !== event.t) return false;
    if (event.t === 'w') {
      // The host scrolls by whole notches, so turning back isn't the same as
      // not having scrolled.
      if (tail.event.dx * event.dx < 0 || tail.event.dy * event.dy < 0) return false;
      const dx = tail.event.dx + event.dx, dy = tail.event.dy + event.dy;
      if (Math.max(Math.abs(dx), Math.abs(dy)) > MAX_WHEEL) return false;
      event = { ...event, dx, dy };
    }
    Object.assign(tail, encode(event));
    return true;
  }

  // Send every packet's worth of events in the window that has a new event or
  // is overdue. New events share a packet with older unacknowledged ones when
  // everything fits in one.
  flush() {
    this.clock.clear(this.timer);
    this.due = undefined;
    if (!this.queue.length || this.state !== 'fast') return;
    if (this.fast.readyState !== 'open') return this.fail();
    const now = this.clock.now();
    // This runs many times a second while anything is unacknowledged, even if
    // it can't send. A long gap means that the page was asleep.
    this.waited += Math.min(now - this.checked, 1000);
    this.checked = now;
    if (this.waited >= STALL_MS) return this.fail();
    // These packets are tiny, and waiting a round trip to learn of a loss is
    // what makes it felt, so repeat the first well before that. The rest only
    // exist during bulk input: repeat those once an acknowledgement is late.
    // Back off when the path looks dead.
    const backoff = this.waited > 2 * this.rtt + 100 ? 100 : 0;
    const quick = Math.max(backoff, Math.min(25, Math.max(8, this.rtt / 4)));
    const late = Math.max(quick, this.rtt * 1.25 + 8);
    let next = quick;
    this.full = true;
    // Copies queued behind a congested link only delay newer ones.
    if (this.fast.bufferedAmount < 2 * MAX_PACKET) {
      next = Infinity;
      for (const { items, first } of this.packets()) {
        const fresh = items.some(item => item.at === undefined);
        const oldest = Math.min(...items.map(item => item.at ?? now));
        // A packet that has only just become the first was sent along with
        // the one before it, so its acknowledgement is about to arrive.
        const due = first ? Math.min(Math.max(oldest, this.progressAt) + quick, oldest + late) : oldest + late;
        if (!fresh && now < due) {
          next = Math.min(next, due - now);
          continue;
        }
        if (!this.transmit(items, now)) {
          if (this.fast.readyState !== 'open') return this.fail();
          this.full = true;
          next = quick; // the browser's queue is full; try again
          break;
        }
        next = Math.min(next, first ? quick : late);
      }
    }
    this.schedule(Math.max(1, next)); // rounding can leave a deadline just ahead
  }

  // Split the window into packets. After the first, don't mix sent and unsent
  // events: repeating a part of an earlier packet has no use there.
  packets() {
    const list = [];
    let items = [], size = 0, total = 0;
    this.full = false;
    for (const item of this.queue) {
      const { bytes } = item;
      total += bytes;
      if (total > WINDOW && total > bytes) {
        this.full = true;
        break;
      }
      const split = list.length && (item.at === undefined) !== (items[0]?.at === undefined);
      if (items.length && (size + bytes > MAX_PACKET || split)) {
        list.push({ items, first: !list.length });
        items = [];
        size = 0;
      }
      items.push(item);
      size += bytes;
    }
    if (items.length) list.push({ items, first: !list.length });
    return list;
  }

  transmit(items, now) {
    const id = this.packet + 1;
    try {
      const g = this.generation ? `"g":${this.generation},` : '';
      this.fast.send(`{"p":${id},${g}"s":${items[0].seq},"e":[${items.map(item => item.json)}]}`);
    } catch {
      return false;
    }
    this.packet = id;
    this.sentAt.set(id, now);
    if (this.sentAt.size > 256) this.sentAt.delete(this.sentAt.keys().next().value);
    this.lastSend = now;
    this.sentSeq = Math.max(this.sentSeq, items.at(-1).seq);
    for (const item of items) item.at = now;
    return true;
  }

  schedule(ms) {
    const due = this.clock.now() + ms;
    if (this.due <= due) return;
    this.clock.clear(this.timer);
    this.due = due;
    this.timer = this.clock.set(() => this.flush(), ms);
  }

  ack({ p, g = 0, ack }) {
    if (this.state !== 'fast' || ![p, g, ack].every(valid) || p < 1 || p > this.packet) return;
    if (g > this.generation) {
      if (ack) return; // the host has nothing of ours in it yet
      this.restart(g);
      if (!this.suspended) this.onrestart();
      return;
    }
    if (g < this.generation || ack > this.sentSeq) return;
    const now = this.clock.now(), sent = this.sentAt.get(p);
    if (sent !== undefined) {
      this.rtt += (Math.min(now - sent, MAX_RTT) - this.rtt) / 4;
      for (const id of this.sentAt.keys()) if (id <= p) this.sentAt.delete(id);
    }
    const done = this.queue.length ? Math.min(this.queue.length, ack - this.queue[0].seq + 1) : 0;
    if (done <= 0) return;
    this.queue.splice(0, done);
    this.progress();
    if (!this.queue.length) {
      this.full = false;
      this.clock.clear(this.timer);
      this.due = undefined;
    } else {
      this.flush(); // the window moved, and an earlier deadline may apply
    }
  }

  progress() {
    this.waited = 0;
    this.progressAt = this.checked = this.clock.now();
  }

  // Discard what the host hasn't acknowledged, applied or not.
  restart(generation) {
    this.generation = generation;
    this.queue = [];
    this.seq = this.sentSeq = 0;
    this.sentAt.clear();
    this.lastSend = -Infinity; // send the next event at once
    this.full = false;
    this.clock.clear(this.timer);
    this.due = undefined;
  }

  // Send nothing while the connection looks for a new network path. Drop input
  // made during that, and what's still queued. Packets that the browser
  // already has can still arrive, until the host hears of the interruption.
  suspend() {
    this.suspended = true;
    this.restart(this.generation + GENERATION_STEP);
  }
  resume() {
    this.onrestart(); // forget keys pressed meanwhile, before sending again
    this.restart(this.generation + 1); // so that a paste begun meanwhile is noticed
    this.suspended = false;
    this.send({ t: 'reset' }); // moves the host to this generation
  }

  // The host drops what it hasn't applied and releases what's held.
  fail() {
    if (this.state === 'failed') return;
    this.state = 'failed';
    this.clock.clear(this.timer);
    this.due = undefined;
    this.queue = [];
    this.onfail();
  }
}

// Keys that are still down after the host let go of them. The user has to
// press them again, or Ctrl+S would arrive as S.
export class LostKeys {
  keys = new Set();
  add(codes) { for (const code of codes) this.keys.add(code); }
  // Whether to ignore a keydown: it repeats a lost key, or belongs to a chord
  // with a lost modifier.
  down(code, repeat) {
    if (!repeat) this.keys.delete(code);
    if ([...this.keys].some(k => /^(Control|Shift|Alt|Meta)/.test(k))) this.keys.add(code);
    return this.keys.has(code);
  }
  up(code) { this.keys.delete(code); }
  clear() { this.keys.clear(); }
}

export function inputChannels(pc, onfail, onrestart) {
  const input = pc.createDataChannel('input', { ordered: true, priority: 'high' });
  const fast = pc.createDataChannel('input-fast', { ordered: false, maxRetransmits: 0, priority: 'high' });
  return { input, sender: new InputSender(input, fast, onfail, onrestart) };
}
