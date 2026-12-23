// Keys, buttons and wheel events, sent on an unordered channel without
// retransmits. Every packet carries all events the host hasn't acknowledged
// yet, so any later packet repairs a lost one without waiting for an SCTP
// timeout. Everything else stays on the reliable channel. Each side names what
// it must follow on the other, so the host applies events in the order sent.
// The host half is internal/server/fastinput.go.
const FAST = new Set(['kd', 'ku', 'd', 'u', 'w', 'text', 'reset', 'm', 'target']);
// These don't affect what later input does.
const UNORDERED = new Set(['resize', 'caret']);
const MAX_PACKET = 1100; // bytes of events: one datagram
const MAX_QUEUE = 256;
const MOTION_MS = 8; // wheel and motion events within this long share a packet; double on long paths

export class InputSender {
  queue = []; // unacknowledged {seq, event, json, sent}
  seq = 0; // last fast event queued
  ordinal = 0; // last numbered reliable message
  barrier = 0; // the ordinal fast events already follow
  packet = 0;
  sentAt = new Map(); // packet id -> time
  rtt = 100;
  lastSend = -Infinity;
  announced = false;

  constructor(reliable, fast, clock = {
    now: () => performance.now(), set: (f, ms) => setTimeout(f, ms), clear: id => clearTimeout(id),
  }) {
    Object.assign(this, { reliable, fast, clock });
    fast.addEventListener('message', e => this.ack(JSON.parse(e.data)));
    fast.addEventListener('close', () => this.closed());
  }

  // The host has said that it reads the fast channel. Older hosts never do.
  ready() { this.announced = true; }

  get usable() { return this.announced && this.fast.readyState === 'open'; }

  send(event) {
    if (this.usable && FAST.has(event.t)) this.push(event);
    else if (this.reliable.readyState === 'open') this.reliable.send(JSON.stringify(this.stamp(event)));
  }

  // Place a reliable message among the fast events.
  stamp(event) {
    const msg = { ...event };
    if (!UNORDERED.has(event.t)) msg.n = ++this.ordinal;
    if (this.queue.length) msg.f = this.seq;
    return msg;
  }

  push(event) {
    const motion = event.t === 'w' || event.t === 'm';
    const tail = this.queue.at(-1);
    if (motion && tail && !tail.sent && tail.event.t === event.t && this.barrier === this.ordinal) {
      if (event.t === 'w') event = { ...event, dx: tail.event.dx + event.dx, dy: tail.event.dy + event.dy };
      if (tail.event.n) event = { ...event, n: tail.event.n };
      Object.assign(tail, { event, json: JSON.stringify(event) });
    } else {
      if (this.queue.length >= MAX_QUEUE) {
        // Nothing got through for a long time. Replaying it all later would
        // be worse than losing it. The host sees the gap in the sequence and
        // releases everything held.
        this.queue = [];
        this.barrier = 0;
      }
      if (this.barrier !== this.ordinal) event = { ...event, n: this.barrier = this.ordinal };
      this.queue.push({ seq: ++this.seq, event, json: JSON.stringify(event), sent: 0 });
    }
    const wait = motion ? this.lastSend + (this.rtt < 60 ? MOTION_MS : 2 * MOTION_MS) - this.clock.now() : 0;
    if (wait > 0) this.schedule(wait);
    else this.flush();
  }

  flush() {
    this.clock.clear(this.timer);
    this.due = undefined;
    if (!this.queue.length || !this.usable) return;
    const now = this.clock.now();
    // Copies queued behind a congested link only delay newer ones.
    if (this.fast.bufferedAmount < 2 * MAX_PACKET) {
      const events = [];
      let size = 0;
      for (const item of this.queue) {
        if (size && size + item.json.length > MAX_PACKET) break;
        size += item.json.length + 1;
        events.push(item.json);
        item.sent ||= now;
      }
      this.sentAt.set(++this.packet, now);
      if (this.sentAt.size > 256) this.sentAt.delete(this.sentAt.keys().next().value);
      this.lastSend = now;
      this.fast.send(`{"p":${this.packet},"s":${this.queue[0].seq},"e":[${events}]}`);
    }
    // Resend well within a round trip: these packets are tiny, and waiting to
    // learn of a loss is what makes it felt. Back off once the path looks dead.
    const age = now - (this.queue[0].sent || now);
    this.schedule(age > 2 * this.rtt + 100 ? 100 : Math.min(25, Math.max(8, this.rtt / 4)));
  }

  schedule(ms) {
    const due = this.clock.now() + ms;
    if (this.due <= due) return;
    this.clock.clear(this.timer);
    this.due = due;
    this.timer = this.clock.set(() => this.flush(), ms);
  }

  ack({ p, ack }) {
    const sent = this.sentAt.get(p);
    if (sent !== undefined) {
      this.rtt += (this.clock.now() - sent - this.rtt) / 4;
      for (const id of this.sentAt.keys()) if (id <= p) this.sentAt.delete(id);
    }
    const full = this.queue.some(item => !item.sent);
    let progress = false;
    while (this.queue.length && this.queue[0].seq <= ack) {
      this.queue.shift();
      progress = true;
    }
    if (!this.queue.length) {
      this.clock.clear(this.timer);
      this.due = undefined;
    } else if (progress && full) {
      this.flush(); // there's room for events that didn't fit
    }
  }

  // The host releases what's held when the channel goes away. It may or may
  // not have seen what's still queued, so drop that rather than repeat it.
  closed() {
    this.clock.clear(this.timer);
    this.due = undefined;
    this.announced = false;
    this.queue = [];
  }
}

export function inputChannels(pc) {
  const input = pc.createDataChannel('input', { ordered: true, priority: 'high' });
  const fast = pc.createDataChannel('input-fast', { ordered: false, maxRetransmits: 0, priority: 'high' });
  return { input, sender: new InputSender(input, fast) };
}
