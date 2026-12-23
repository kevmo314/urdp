// Input goes to the host as one ordered stream on an unordered channel
// without retransmits. Every packet repeats events the host hasn't
// acknowledged, so any later packet repairs a lost one without waiting for an
// SCTP timeout. Nothing in the stream is ever skipped: if the host stops
// making progress, the viewer reconnects. Pasted text is too big for a packet
// and goes on the reliable channel; the paste event waits for it on the host.
// The host half is internal/server/fastinput.go.
const MAX_PACKET = 1100; // bytes of events: one datagram
const WINDOW = 8; // packets in flight; bulk typing is paced by acknowledgements
const MOTION_MS = 8; // wheel and motion events within this long share a packet; double on long paths
const STALL_MS = 10000;

export class InputSender {
  queue = []; // unacknowledged {seq, event, json, sent}
  seq = 0; // last event queued
  packet = 0;
  sentAt = new Map(); // packet id -> time
  rtt = 100;
  lastSend = -Infinity;
  progress = 0; // when the host last acknowledged something new
  tries = 0; // flushes since then
  state = 'reliable'; // then 'fast' once the host announces it, then maybe 'failed'

  // onfail is called once if the stream can't continue. Reconnect then.
  constructor(reliable, fast, onfail, clock = {
    now: () => performance.now(), set: (f, ms) => setTimeout(f, ms), clear: id => clearTimeout(id),
  }) {
    Object.assign(this, { reliable, fast, onfail, clock });
    fast.addEventListener('message', e => this.ack(JSON.parse(e.data)));
    fast.addEventListener('open', () => this.start());
    fast.addEventListener('close', () => this.fail());
  }

  // The host has said that it reads the fast channel. Older hosts never do.
  // Input already sent on the reliable channel comes before the stream.
  ready() {
    this.announced = true;
    this.start();
  }

  start() {
    if (!this.announced || this.state !== 'reliable' || this.fast.readyState !== 'open') return;
    this.reliable.send(JSON.stringify({ t: 'input-start' }));
    this.state = 'fast';
  }

  send(event) {
    if (this.reliable.readyState !== 'open' || this.state === 'failed') return;
    if (this.state === 'reliable') return this.reliable.send(JSON.stringify(event));
    if (event.t === 'paste') {
      this.reliable.send(JSON.stringify({ ...event, t: 'paste-text' }));
      event = { t: 'paste', id: event.id };
    }
    this.push(event);
  }

  push(event) {
    const now = this.clock.now();
    const motion = event.t === 'w' || event.t === 'm';
    const tail = this.queue.at(-1);
    if (!tail) { this.progress = now; this.tries = 0; }
    if (motion && tail && !tail.sent && tail.event.t === event.t) {
      if (event.t === 'w') event = { ...event, dx: tail.event.dx + event.dx, dy: tail.event.dy + event.dy };
      Object.assign(tail, { event, json: JSON.stringify(event) });
    } else {
      this.queue.push({ seq: ++this.seq, event, json: JSON.stringify(event), sent: false });
    }
    const wait = motion ? this.lastSend + (this.rtt < 60 ? MOTION_MS : 2 * MOTION_MS) - now : 0;
    if (wait > 0) this.schedule(wait);
    else this.flush();
  }

  // Send the oldest packet's worth again, and whatever hasn't been sent yet.
  flush() {
    this.clock.clear(this.timer);
    this.due = undefined;
    if (!this.queue.length || this.state !== 'fast') return;
    const now = this.clock.now();
    const stalled = now - this.progress;
    // Count tries too, so waking from sleep isn't mistaken for a stall.
    if (stalled > STALL_MS && ++this.tries > 20) return this.fail();
    // Copies queued behind a congested link only delay newer ones.
    if (this.fast.bufferedAmount < 2 * MAX_PACKET) {
      for (let i = 0, start = 0; i < WINDOW && start < this.queue.length; i++) {
        let end = start, size = 0, fresh = i === 0;
        for (; end < this.queue.length; end++) {
          const item = this.queue[end];
          if (size && size + item.json.length > MAX_PACKET) break;
          size += item.json.length + 1;
          fresh ||= !item.sent;
        }
        if (fresh) this.transmit(this.queue.slice(start, end), now);
        start = end;
      }
    }
    // Resend well within a round trip: these packets are tiny, and waiting to
    // learn of a loss is what makes it felt. Back off once the path looks dead.
    this.schedule(stalled > 2 * this.rtt + 100 ? 100 : Math.min(25, Math.max(8, this.rtt / 4)));
  }

  transmit(items, now) {
    this.sentAt.set(++this.packet, now);
    if (this.sentAt.size > 256) this.sentAt.delete(this.sentAt.keys().next().value);
    this.lastSend = now;
    for (const item of items) item.sent = true;
    this.fast.send(`{"p":${this.packet},"s":${items[0].seq},"e":[${items.map(item => item.json)}]}`);
  }

  schedule(ms) {
    const due = this.clock.now() + ms;
    if (this.due <= due) return;
    this.clock.clear(this.timer);
    this.due = due;
    this.timer = this.clock.set(() => this.flush(), ms);
  }

  ack({ p, ack }) {
    const now = this.clock.now(), sent = this.sentAt.get(p);
    if (sent !== undefined) {
      this.rtt += (now - sent - this.rtt) / 4;
      for (const id of this.sentAt.keys()) if (id <= p) this.sentAt.delete(id);
    }
    const done = this.queue.length ? Math.min(this.queue.length, ack - this.queue[0].seq + 1) : 0;
    if (done <= 0) return;
    this.queue.splice(0, done);
    this.progress = now;
    this.tries = 0;
    if (!this.queue.length) {
      this.clock.clear(this.timer);
      this.due = undefined;
    } else if (!this.queue.at(-1).sent) {
      this.flush(); // the window moved
    }
  }

  // The host drops what it hasn't applied and releases what's held.
  fail() {
    if (this.state !== 'fast') return; // an old host refused the channel
    this.state = 'failed';
    this.clock.clear(this.timer);
    this.due = undefined;
    this.queue = [];
    this.onfail();
  }
}

export function inputChannels(pc, onfail) {
  const input = pc.createDataChannel('input', { ordered: true, priority: 'high' });
  const fast = pc.createDataChannel('input-fast', { ordered: false, maxRetransmits: 0, priority: 'high' });
  return { input, sender: new InputSender(input, fast, onfail) };
}
