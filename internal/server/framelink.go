package server

import (
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/klauspost/reedsolomon"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"

	"github.com/kevmo314/urdp/internal/encoder"
)

// frameLink sends one viewer's video as datagrams of our own format, for
// viewers that decode with WebCodecs instead of a WebRTC receiver. Owning
// both ends lets it recover from loss without a keyframe: the viewer says
// which frames it decoded, and after a loss the next frame is predicted
// from one of those. See docs/webcodecs.md for the wire format.
type frameLink struct {
	wakeCapture func()
	conn        datagramConn
	bwe         *lossV2
	// delivery checks the estimator's delay signal: the viewer timestamps
	// packets in JavaScript, where a busy thread looks like a queue.
	delivery deliveryMonitor
	now      func() time.Time
	done     chan struct{} // closed with the link
	changed  chan struct{} // coalesced feedback, connect and buffer drain
	alarm    *time.Timer   // earliest outstanding repair or tail probe

	mu        sync.Mutex
	closed    bool
	connected bool
	sending   bool // a frame is being handed to conn

	frames  map[uint32]*sentFrame
	next    uint32 // id of the next frame; ids start at 1
	refs    refTracker
	pending encoder.References // chosen by plan for the next frame
	bases   []uint32
	// planned is set when the frame being encoded is the recovery; losses
	// reported meanwhile need another.
	planned bool

	packets          [packetHistory]sentPacket // by transport sequence number
	seq              uint64                    // next transport sequence number
	clock, clockZero int64                     // the viewer's clock unwrapped, now and at epoch
	acked            uint64                    // one past the highest one the viewer received
	checked          uint64                    // losses below this are already counted
	loss             float64                   // smoothed packet loss
	rtt              time.Duration
	epoch            time.Time // when the first feedback came, and the viewer's clock then
	lastFB           time.Time
	lastSend         time.Time
	waiting          time.Time // when packets were first outstanding since all were received
	probes           int       // tail probes since the last feedback
	received         uint32    // latest frame the viewer completed
	queue            int       // frames waiting in the viewer's decoder

	needRecovery, needKey bool
	wantKey               bool // the frame last planned must be a keyframe
	canRefer              bool // the encoder can choose references
	keySent               time.Time
	// The encoder refers to a frame that was never sent: only a keyframe
	// will do, at once.
	mustKey            bool
	unsent             int // bytes reserved in the queue but not in Backlog yet
	minRTT, nextMinRTT time.Duration
	minSince           time.Time
	recovery           uint32 // latest frame sent to recover, or keyframe

	stats linkStats
}

// datagramConn carries unreliable, unordered messages of up to maxDatagram
// bytes. An error from Send means the path is gone for good.
type datagramConn interface {
	Send([]byte) error
	// Backlog is how many bytes were sent but not yet acknowledged or given
	// up on.
	Backlog() int
	Close() error
}

type linkStats struct {
	Frames, Keyframes, KeyframeBytes, Recoveries, RecoveryBytes int
	Packets, Parity, Retransmitted, Lost, Probes                int
}

type sentFrame struct {
	sent       time.Time
	shards     [][]byte // complete datagrams; the sequence number is rewritten per send
	resent     []time.Time
	arrived    []bool
	deadline   time.Time // when a reported loss should have been repaired
	abandoned  bool
	disposable bool
}

type sentPacket struct {
	seq         uint64
	frame       uint32
	index, size int
	at          time.Time
	parity      bool
	settled     bool
}

const (
	linkHeader = 28
	// A full datagram fits one 1280-byte packet with SCTP, DTLS, UDP, IPv6
	// and TURN around it.
	linkPayload   = 1100
	maxDatagram   = linkHeader + linkPayload
	packetHistory = 1 << 14
	frameHistory  = 128
	// Above this round trip a second chance to retransmit costs too much:
	// ask for the packets and recover at the same time.
	nackMaxRTT = 60 * time.Millisecond
	// The data channel buffers without limit, and shares its association
	// with the clipboard and cursor: past maxBacklog the sender waits, and
	// after sendTimeout gives the frame up.
	maxBacklog  = 1 << 20
	sendTimeout = 500 * time.Millisecond
	// Frames the viewer's decoder may have waiting before capture pauses.
	maxDecodeQueue = 3
	// How far the viewer's clock may be from where it should be.
	maxClockSkew = time.Second
	// Capture waits while the oldest unacknowledged packet has been queued
	// this long. Unlike a limit in bytes it holds when the rate estimate is
	// far too high.
	maxQueueDelay = 150 * time.Millisecond
	// Incomplete frames in one feedback message, and packets listed for each.
	maxMissing        = 8
	maxMissingIndexes = 64
	// Packets to repeat per frame before a new frame is cheaper, and for all
	// frames in answer to one feedback message.
	maxFrameRepairs = 32
	maxRepairs      = 64
	// Keyframes a viewer can cause are at least this far apart.
	minKeyInterval = 200 * time.Millisecond

	msgFrame    = 1
	msgFeedback = 2

	feedbackHeader = 32
)

func newFrameLink(maxBps int) (*frameLink, error) {
	bwe, err := newLossV2(maxBps)
	if err != nil {
		return nil, err
	}
	return &frameLink{bwe: bwe, now: time.Now, frames: map[uint32]*sentFrame{}, next: 1, refs: refTracker{keeper: 1}, rtt: 50 * time.Millisecond, done: make(chan struct{}), changed: make(chan struct{}, 1)}, nil
}

func (l *frameLink) notify() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

func (l *frameLink) waitReady(stop <-chan struct{}, encoderBps int) bool {
	for {
		ready, until := l.admission(encoderBps)
		if ready {
			return true
		}
		var expiry <-chan time.Time
		if !until.IsZero() {
			expiry = time.After(time.Until(until))
		}
		select {
		case <-l.changed:
		case <-expiry:
		case <-l.done:
			return false
		case <-stop:
			return false
		}
	}
}

func (l *frameLink) isConnected() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.connected
}

func (l *frameLink) attach(c datagramConn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.connected {
		return false
	}
	l.conn, l.connected, l.lastFB = c, true, l.now()
	l.notify()
	return true
}

func (l *frameLink) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	c := l.conn
	l.closed = true
	close(l.done)
	if l.alarm != nil {
		l.alarm.Stop()
	}
	l.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

// A zero deadline means only a transport event can unblock capture.
func (l *frameLink) admission(encoderBps int) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.connected || l.closed || l.sending {
		return false, time.Time{}
	}
	now, since := l.now(), l.lastFB
	// Backlog includes a round trip of unacknowledged data. Use the rate
	// applied to the encoder: after a quiet scene the raw estimate can be
	// too low to admit enough frames to measure the path again.
	budget := float64(encoderBps)/8*(l.rtt+maxQueueDelay).Seconds() + 64<<10
	if float64(l.conn.Backlog()) >= min(budget, maxBacklog) {
		return false, time.Time{}
	}
	complete := l.received == l.next-1
	if p := &l.packets[l.acked%packetHistory]; !complete && l.acked < l.seq && p.seq == l.acked && now.Sub(l.lastSend) < 2*time.Second {
		queued := p.at
		if l.waiting.After(queued) {
			queued = l.waiting
		}
		if now.Sub(queued) > l.pathRTT()+maxQueueDelay {
			return false, l.lastSend.Add(2 * time.Second)
		}
	}
	// The viewer repeats a report like this, so an old one no longer holds.
	if l.queue > maxDecodeQueue && now.Sub(l.lastFB) < 250*time.Millisecond {
		return false, l.lastFB.Add(250 * time.Millisecond)
	}
	// Feedback stopped with packets outstanding: the path is down or badly
	// queued. Only tail probes go out until the viewer answers.
	if l.waiting.After(since) {
		since = l.waiting
	}
	// The latest frame is complete, or everything arrived: nothing to wait for.
	if complete || l.acked == l.seq || now.Sub(since) < 2*l.rtt+300*time.Millisecond ||
		now.Sub(l.lastSend) >= 2*time.Second {
		return true, time.Time{}
	}
	return false, l.lastSend.Add(2 * time.Second)
}

// recovering reports whether to encode even an unchanged picture.
func (l *frameLink) recovering() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mustKey || l.needRecovery && l.canRefer && l.refs.canRecover() ||
		(l.needRecovery || l.needKey) && !l.keyframeInFlight(l.now())
}

// plan chooses the next frame's references; key asks for a keyframe.
func (l *frameLink) plan(canRefer, key bool) (encoder.References, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Whatever the viewer reports, one keyframe gets time to arrive before
	// it can cause another.
	l.canRefer = canRefer
	hold := l.keyframeInFlight(l.now())
	l.planned = l.needRecovery
	if l.planned && hold && (!canRefer || !l.refs.canRecover()) {
		l.planned = false
	}
	key = key || l.mustKey || l.next == 1 || (l.needKey && !hold) || (l.planned && !canRefer)
	defer func() { l.wantKey = key }()
	if !key {
		if !canRefer {
			// Native temporal encoders decide the layer during Encode.
			// Only base pictures advance the reference chain.
			l.pending, l.bases = encoder.References{Use: 1, Update: 1}, []uint32{l.refs.slots[0]}
			return l.pending, false
		}
		var ok bool
		l.pending, l.bases, ok = l.refs.plan(l.planned)
		key = !ok
		// Two temporal layers. After each base picture, send one
		// enhancement picture that leaves every reference slot intact.
		// Recovery always starts a new base.
		if ok && !l.planned && l.refs.slots[0] == l.next-1 {
			l.pending.Update = 0
		}
	}
	if key {
		l.pending, l.bases = encoder.References{}, nil
	}
	return l.pending, key
}

// send packetizes and sends the frame last planned for, waiting while the
// transport is backed up. If the path is gone it closes the link.
func (l *frameLink) send(data []byte, isKey, disposable bool, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || !l.connected {
		return errLinkClosed
	}
	if l.wantKey && !isKey {
		// The encoder didn't comply. The viewer couldn't decode this, so
		// ask again.
		l.mustKey = true
		return nil
	}
	id, bases, recovery := l.next, l.bases, l.recovery
	if isKey {
		bases = nil
	}
	if isKey || l.planned {
		recovery = id
	}
	shards, parity, err := frameShards(id, isKey, bases, recovery, uint32(at.UnixMilli()), data, l.loss)
	if err != nil {
		// The encoder already predicts from a frame nobody will get.
		l.mustKey = true
		return err
	}
	// Once a newer picture exists the preceding enhancement is optional.
	// Until then repair it normally: it may be the final desktop update.
	if prev := l.frames[id-1]; prev != nil && prev.disposable {
		prev.abandoned = true
		prev.deadline = time.Time{}
	}
	l.next++
	if isKey {
		l.refs.key(id)
		l.keySent = l.now()
		l.stats.Keyframes++
		l.stats.KeyframeBytes += len(data)
	} else {
		if disposable {
			l.pending.Update = 0
		}
		l.refs.sent(id, l.pending)
		if l.planned {
			l.stats.Recoveries++
			l.stats.RecoveryBytes += len(data)
		}
	}
	if recovery == id {
		l.recovery = id
		l.needRecovery = false
		for old, f := range l.frames {
			f.abandoned = old < id
		}
	}
	l.needKey, l.mustKey = l.needKey && !isKey, false
	l.stats.Frames++
	l.stats.Parity += parity
	l.frames[id] = &sentFrame{disposable: !isKey && l.pending.Update == 0, sent: l.now(), shards: shards, resent: make([]time.Time, len(shards)), arrived: make([]bool, len(shards))}
	delete(l.frames, id-frameHistory)
	if l.received == id-1 {
		l.waiting = l.now() // packets still unreported no longer matter
	}
	conn := l.conn
	l.sending = true
	defer func() { l.sending = false; l.schedule() }()
	giveUp := l.now().Add(sendTimeout)
	for i := range shards {
		for !l.reserve(len(shards[i])) {
			if l.now().After(giveUp) {
				l.needRecovery = true
				return nil
			}
			l.mu.Unlock()
			select {
			case <-l.changed:
			case <-l.done:
			case <-time.After(time.Until(giveUp)):
			}
			l.mu.Lock()
			if l.closed {
				return errLinkClosed
			}
		}
		pkt := l.stamp(id, i)
		l.mu.Unlock()
		err := conn.Send(pkt)
		if err != nil {
			l.close()
		}
		l.mu.Lock()
		l.unsent -= len(pkt)
		if err != nil {
			return err
		}
	}
	return nil
}

var errLinkClosed = errors.New("frame link closed")

// reserve claims room for n more bytes in the queue, so frames, repairs and
// probes together stay within maxBacklog. l.mu is held; the caller takes n
// off l.unsent once sent.
func (l *frameLink) reserve(n int) bool {
	if l.conn.Backlog()+l.unsent+n > maxBacklog {
		return false
	}
	l.unsent += n
	return true
}

// transmit sends reserved repairs and probes. l.mu is not held.
func (l *frameLink) transmit(pkts [][]byte) error {
	for _, p := range pkts {
		err := l.conn.Send(p)
		l.mu.Lock()
		l.unsent -= len(p)
		if l.sending {
			l.notify()
		}
		l.mu.Unlock()
		if err != nil {
			l.close()
			return err
		}
	}
	return nil
}

// stamp records one transmission and returns its datagram. l.mu is held.
func (l *frameLink) stamp(id uint32, index int) []byte {
	pkt := append([]byte(nil), l.frames[id].shards[index]...)
	binary.LittleEndian.PutUint16(pkt[2:], uint16(l.seq))
	now := l.now()
	if l.acked == l.seq {
		l.waiting = now
	}
	l.packets[l.seq%packetHistory] = sentPacket{seq: l.seq, frame: id, index: index, size: len(pkt), at: now,
		parity: index >= int(binary.LittleEndian.Uint16(pkt[14:]))}
	l.seq++
	l.lastSend = now
	l.stats.Packets++
	return pkt
}

// parityRate is the share of parity to send. It's simpler than fecLayout, as
// Reed-Solomon parity can stand in for any lost packet of its block.
func parityRate(loss float64) float64 { return min(0.10+2*loss, 0.50) }

// linkParity is how many parity packets protect n data packets: at least one.
func linkParity(n int, loss float64) int {
	// The epsilon keeps float error from rounding up a whole extra packet.
	return max(1, int(math.Ceil(float64(n)*parityRate(loss)-1e-9)))
}

// maxShards bounds a frame to what the header and the viewer accept.
const maxShards = 8192

// frameShards splits a frame into data and parity datagrams. Large frames
// use several interleaved Reed-Solomon blocks, which bounds the work and
// spreads a burst of losses.
func frameShards(id uint32, key bool, bases []uint32, recovery, ts uint32, data []byte, loss float64) ([][]byte, int, error) {
	n := (len(data) + linkPayload - 1) / linkPayload
	if n == 0 || n > maxShards {
		return nil, 0, errors.New("frame size unsupported")
	}
	blocks := (n + maxFECGroup - 1) / maxFECGroup
	perBlock := (n + blocks - 1) / blocks
	k := linkParity(perBlock, loss)
	size := linkPayload
	if n == 1 {
		size = len(data)
	}
	buf := make([]byte, (n+k*blocks)*(linkHeader+size))
	out := make([][]byte, n+k*blocks)
	payload := func(i int) []byte { return out[i][linkHeader : linkHeader+size] }
	for i := range out {
		p := buf[i*(linkHeader+size) : (i+1)*(linkHeader+size) : (i+1)*(linkHeader+size)]
		p[0] = msgFrame
		if key {
			p[1] = 1
		}
		binary.LittleEndian.PutUint32(p[4:], id)
		binary.LittleEndian.PutUint32(p[8:], ts)
		binary.LittleEndian.PutUint16(p[12:], uint16(i))
		binary.LittleEndian.PutUint16(p[14:], uint16(n))
		binary.LittleEndian.PutUint32(p[16:], uint32(len(data)))
		for j, base := range bases {
			d := id - base
			if d > math.MaxUint16 {
				return nil, 0, errors.New("reference too old")
			}
			binary.LittleEndian.PutUint16(p[20+2*j:], uint16(d))
		}
		p[24], p[25] = byte(k), byte(blocks)
		binary.LittleEndian.PutUint16(p[26:], uint16(min(id-recovery, math.MaxUint16)))
		out[i] = p
		if i < n {
			copy(p[linkHeader:], data[i*size:min(len(data), (i+1)*size)])
		}
	}
	for b := range blocks {
		var shards [][]byte
		for i := b; i < n; i += blocks {
			shards = append(shards, payload(i))
		}
		rs, err := reedsolomon.New(len(shards), k, reedsolomon.WithCauchyMatrix(), reedsolomon.WithMaxGoroutines(1))
		if err != nil {
			return nil, 0, err
		}
		for j := range k {
			shards = append(shards, payload(n+j*blocks+b))
		}
		if err := rs.Encode(shards); err != nil {
			return nil, 0, err
		}
	}
	// The last data packet needn't carry its padding.
	out[n-1] = out[n-1][:linkHeader+len(data)-(n-1)*size]
	return out, k * blocks, nil
}

// Arm a one-shot alarm only for missing feedback or a repair deadline.
// Simulated transports advance their own clocks and invoke tick directly.
func (l *frameLink) schedule() {
	if l.closed || l.sending || l.wakeCapture == nil {
		return
	}
	var due time.Time
	if l.received < l.next-1 {
		due = l.lastSend.Add(l.probeDelay())
	}
	for _, f := range l.frames {
		if !f.deadline.IsZero() && (due.IsZero() || f.deadline.Before(due)) {
			due = f.deadline
		}
	}
	if l.needRecovery || l.needKey || l.mustKey {
		l.wakeCapture()
		if l.keyframeInFlight(l.now()) {
			hold := l.keySent.Add(l.keyHold())
			if due.IsZero() || hold.Before(due) {
				due = hold
			}
		}
	}
	if !due.IsZero() {
		if l.alarm == nil {
			l.alarm = time.AfterFunc(time.Until(due), l.tick)
		} else {
			l.alarm.Reset(time.Until(due))
		}
	} else if l.alarm != nil {
		l.alarm.Stop()
	}
}

func (l *frameLink) probeDelay() time.Duration {
	return min((l.rtt*3/2+30*time.Millisecond)<<min(l.probes, 5), 2*time.Second)
}

func (l *frameLink) tick() {
	l.mu.Lock()
	if l.closed || !l.connected || l.sending {
		l.mu.Unlock()
		return
	}
	now := l.now()
	for id, f := range l.frames {
		if !f.deadline.IsZero() && !now.Before(f.deadline) {
			f.deadline = time.Time{}
			if id >= l.recovery && id > l.received {
				l.needRecovery = true
			}
		}
	}
	last := l.frames[l.next-1]

	var pkts [][]byte
	if last != nil && l.received < l.next-1 && now.Sub(l.lastSend) >= l.probeDelay() {
		l.probes++
		l.stats.Probes++
		l.lastSend = now // back off even if there is no room for a probe
		// The final packets alone let the viewer report what's missing.
		for i := len(last.shards) - 1; i >= 0 && len(pkts) < 2; i-- {
			if (!last.arrived[i] || i == len(last.shards)-1) && l.reserve(len(last.shards[i])) {
				last.resent[i] = now
				pkts = append(pkts, l.stamp(l.next-1, i))
			}
		}
	}
	l.schedule()
	l.notify()
	l.mu.Unlock()
	_ = l.transmit(pkts)
}

// missing is one incomplete frame the viewer reports. No indexes means
// nothing of it arrived.
type missing struct {
	frame   uint32
	indexes []uint16
}

type feedback struct {
	key      bool   // the decoder failed and needs a keyframe
	received uint32 // latest frame completed
	newest   uint32 // latest frame decoded
	decoded  uint64 // bit i: frame newest-1-i was decoded too
	base     uint16 // first packet covered
	clock    uint32 // the viewer's, 100µs units
	queue    int    // frames waiting to be decoded
	hold     time.Duration
	// How long ago each packet arrived, 100µs units; -1 if it hasn't.
	arrivals []int32
	missing  []missing
}

var errFeedback = errors.New("malformed feedback")

func parseFeedback(b []byte) (feedback, error) {
	var f feedback
	if len(b) < feedbackHeader || len(b) > maxDatagram || b[28] > maxMissing || b[0] != msgFeedback {
		return f, errFeedback
	}
	le := binary.LittleEndian
	f.key = b[1]&1 != 0
	f.base = le.Uint16(b[2:])
	f.received = le.Uint32(b[4:])
	f.newest = le.Uint32(b[8:])
	f.decoded = le.Uint64(b[12:])
	f.clock = le.Uint32(b[20:])
	f.hold = time.Duration(le.Uint16(b[24:])) * 100 * time.Microsecond
	n, m := int(le.Uint16(b[26:])), int(b[28])
	f.queue = int(b[29])
	b = b[feedbackHeader:]
	if len(b) < 2*n {
		return f, errFeedback
	}
	for i := range n {
		at := int32(-1)
		if d := le.Uint16(b[2*i:]); d != math.MaxUint16 {
			at = int32(d)
		}
		f.arrivals = append(f.arrivals, at)
	}
	b = b[2*n:]
	for range m {
		if len(b) < 5 || b[4] > maxMissingIndexes || len(b) < 5+2*int(b[4]) {
			return f, errFeedback
		}
		miss := missing{frame: le.Uint32(b)}
		c := int(b[4])
		b = b[5:]
		for i := range c {
			miss.indexes = append(miss.indexes, le.Uint16(b[2*i:]))
		}
		b = b[2*c:]
		f.missing = append(f.missing, miss)
	}
	return f, nil
}

// receive handles one datagram from the viewer.
func (l *frameLink) receive(b []byte) error {
	f, err := parseFeedback(b)
	if err != nil {
		return err
	}
	l.mu.Lock()
	if l.closed || !l.connected {
		l.mu.Unlock()
		return nil
	}
	now := l.now()
	// A viewer can only acknowledge what exists.
	if f.received >= l.next || f.newest > f.received {
		l.mu.Unlock()
		return errFeedback
	}
	l.lastFB, l.probes, l.queue = now, 0, f.queue
	l.received = max(l.received, f.received)
	l.settle(now, f)
	l.refs.decoded(f.newest, f.decoded)
	if f.key && !l.keyframeInFlight(now) {
		l.needKey = true
	}
	pkts := l.repair(now, f)
	l.schedule()
	l.notify()
	l.mu.Unlock()
	return l.transmit(pkts)
}

func (l *frameLink) keyHold() time.Duration {
	return max(l.rtt*3/2+50*time.Millisecond, minKeyInterval)
}

// keyframeInFlight reports whether a keyframe sent recently may still
// satisfy a request made before it arrived. l.mu is held.
func (l *frameLink) keyframeInFlight(now time.Time) bool {
	return !l.keySent.IsZero() && now.Sub(l.keySent) < l.keyHold()
}

// settle feeds packet arrivals and losses to the estimator. l.mu is held.
func (l *frameLink) settle(now time.Time, f feedback) {
	if l.epoch.IsZero() {
		l.epoch, l.clock, l.clockZero = now, int64(f.clock), int64(f.clock)
	}
	l.clock += int64(int32(f.clock - uint32(l.clock)))
	viewerNow := l.epoch.Add(time.Duration(l.clock-l.clockZero) * 100 * time.Microsecond)
	if viewerNow.Sub(now).Abs() > maxClockSkew {
		// It drifted, slept or lies. The estimator keeps packets until this
		// clock moves on, so start over from ours.
		l.epoch, l.clockZero, viewerNow = now, l.clock, now
	}
	if len(f.arrivals) == 0 || l.seq == 0 {
		return
	}
	// Widen the 16-bit base to the nearest sequence number already sent.
	base := l.seq - 1 - uint64(uint16(l.seq-1)-f.base)
	if base >= l.seq || base+uint64(len(f.arrivals)) > l.seq {
		return
	}
	highest, any := base, false
	got, lost, latest := 0, 0, false
	var report rtpfb.Report
	note := func(p *sentPacket, arrived bool, at time.Time) {
		if p.parity {
			return // only video counts toward the encoder's rate
		}
		report.PacketReports = append(report.PacketReports, rtpfb.PacketReport{
			IsTWCC: true, Arrived: arrived, Arrival: at, Departure: p.at, Size: p.size,
		})
	}
	l.bwe.mu.Lock()
	c := l.bwe.controller
	for _, i := range arrivalOrder(f.arrivals) {
		seq := base + uint64(i)
		p := &l.packets[seq%packetHistory]
		if p.seq != seq || p.at.IsZero() {
			continue
		}
		if !any || seq > highest {
			highest, latest = seq, !p.settled
		}
		any = true
		if fr := l.frames[p.frame]; fr != nil {
			fr.arrived[p.index] = true
		}
		if p.settled {
			continue
		}
		p.settled = true
		got++
		arrival := viewerNow.Add(-time.Duration(f.arrivals[i]) * 100 * time.Microsecond)
		c.OnAck(seq, p.size, p.at, arrival)
		note(p, true, arrival)
	}
	// Packets overtaken by three later ones are lost. Settle only those the
	// feedback covers: silence about others isn't evidence.
	for seq := max(l.checked, base); any && seq+3 <= highest; seq++ {
		p := &l.packets[seq%packetHistory]
		if p.seq == seq && !p.settled {
			p.settled = true
			lost++
			c.OnLossPacket(p.size, p.at)
			note(p, false, time.Time{})
		}
	}
	if any && highest >= 2 {
		l.checked = max(l.checked, highest-2)
	}
	if any && highest >= l.acked {
		if p := &l.packets[highest%packetHistory]; latest {
			if sample := now.Sub(p.at) - f.hold; sample > 0 {
				sample = min(sample, 5*time.Second)
				l.rtt = (7*l.rtt + sample) / 8
				l.observeRTT(now, sample)
			}
		}
		l.acked = highest + 1
	}
	if got+lost > 0 {
		c.OnFeedback(now, l.rtt)
	}
	l.bwe.mu.Unlock()
	report.Arrival = now
	slices.SortStableFunc(report.PacketReports, func(a, b rtpfb.PacketReport) int { return a.Departure.Compare(b.Departure) })
	l.delivery.observe(report, []rtcp.Packet{&rtcp.TransportLayerCC{PacketStatusCount: 1}})
	l.stats.Lost += lost
	// Weight by packets so a lone loss on a quiet screen isn't 100%.
	for range got {
		l.loss *= 0.99
	}
	for range lost {
		l.loss = l.loss*0.99 + 0.01
	}
}

// observeRTT tracks the lowest round trip of the last 5 to 10 seconds, which
// is the path's own delay without the queue. l.mu is held.
func (l *frameLink) observeRTT(now time.Time, sample time.Duration) {
	if l.minRTT == 0 || now.Sub(l.minSince) > 10*time.Second { // first, or after a pause
		l.minRTT, l.nextMinRTT, l.minSince = sample, sample, now
	} else if now.Sub(l.minSince) > 5*time.Second {
		l.minRTT, l.nextMinRTT, l.minSince = l.nextMinRTT, sample, now
	}
	l.minRTT, l.nextMinRTT = min(l.minRTT, sample), min(l.nextMinRTT, sample)
}

// pathRTT is the round trip without queueing, or a guess before the first
// sample. l.mu is held.
func (l *frameLink) pathRTT() time.Duration {
	if l.minRTT == 0 {
		return 300 * time.Millisecond
	}
	return l.minRTT
}

// arrivalOrder lists the packets that arrived, first to last: the delay model
// needs them that way, and an unordered channel can deliver them otherwise.
func arrivalOrder(ages []int32) []int {
	order := make([]int, 0, len(ages))
	for i, age := range ages {
		if age >= 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(ages[b], ages[a]) })
	return order
}

// mergeMissing joins repeated entries for a frame, so that limits per frame
// hold.
func mergeMissing(entries []missing) (merged []missing) {
	for _, m := range entries {
		i := slices.IndexFunc(merged, func(o missing) bool { return o.frame == m.frame })
		switch {
		case i < 0:
			merged = append(merged, m)
		case len(merged[i].indexes) == 0 || len(m.indexes) == 0:
			merged[i].indexes = nil // all of it
		default:
			merged[i].indexes = append(merged[i].indexes, m.indexes...)
		}
	}
	return merged
}

// repair retransmits what the viewer is missing or schedules a frame that
// does without it. l.mu is held.
func (l *frameLink) repair(now time.Time, f feedback) [][]byte {
	var pkts [][]byte
	for _, m := range mergeMissing(f.missing) {
		fr := l.frames[m.frame]
		if m.frame >= l.next || m.frame <= l.received {
			continue
		}
		if fr == nil {
			// Too old to repair, unless a newer frame already does without it.
			if m.frame >= l.recovery || l.frames[l.recovery] == nil {
				l.needRecovery = true
			}
			continue
		}
		// Later frames that don't need this one are already on their way.
		if fr.abandoned {
			continue
		}
		var want []int
		if len(m.indexes) == 0 {
			// Nothing arrived: the data packets are enough.
			for i := range min(int(binary.LittleEndian.Uint16(fr.shards[0][14:])), maxFrameRepairs+1) {
				want = append(want, i)
			}
		}
		for _, i := range m.indexes {
			if int(i) < len(fr.shards) && !slices.Contains(want, int(i)) {
				want = append(want, int(i))
			}
		}
		first := fr.deadline.IsZero()
		fresh := false
		if len(want) <= maxFrameRepairs {
			for _, i := range want {
				if now.Sub(fr.resent[i]) < l.rtt+10*time.Millisecond || now.Sub(fr.sent) < l.rtt/2 {
					continue
				}
				if len(pkts) == maxRepairs || !l.reserve(len(fr.shards[i])) {
					break // the viewer asks again
				}
				fresh = true
				fr.resent[i] = now
				l.stats.Retransmitted++
				pkts = append(pkts, l.stamp(m.frame, i))
			}
		} else {
			l.needRecovery = true
		}
		switch {
		case l.rtt > nackMaxRTT && fresh:
			l.needRecovery = true
		case first:
			fr.deadline = now.Add(l.rtt*5/4 + 15*time.Millisecond)
		}
	}
	return pkts
}

// estimator adapts the link to the pipeline's rate control.
type linkEstimator struct {
	*lossV2
	l *frameLink
}

func (e linkEstimator) GetTargetBitrate() int {
	target := e.lossV2.GetTargetBitrate()
	e.l.mu.Lock()
	defer e.l.mu.Unlock()
	return e.l.mediaBps(target)
}

// mediaBps leaves room for the parity sent alongside. l.mu is held.
func (l *frameLink) mediaBps(total int) int {
	return max(minBitrate, int(float64(total)/(1+parityRate(l.loss))))
}

func (e linkEstimator) monitor() *deliveryMonitor { return &e.l.delivery }

func (e linkEstimator) GetStats() map[string]any {
	st := e.lossV2.GetStats()
	e.l.mu.Lock()
	defer e.l.mu.Unlock()
	st["cc"] = "frame-link"
	st["link"] = e.l.stats
	st["linkRttMs"] = float64(e.l.rtt.Microseconds()) / 1000
	st["linkLoss"] = e.l.loss
	if e.l.connected {
		st["linkBacklog"] = e.l.conn.Backlog()
	}
	return st
}

// refTracker decides which encoder slots hold frames the viewer has.
// Slot 0 is the latest base frame. Slots 1 and 2 alternate: one keeps a frame
// known to be decoded while the other waits for its frame's fate, so there
// is always something safe to predict from.
type refTracker struct {
	slots  [encoder.ReferenceSlots]uint32 // frame ids; 0 is empty
	keeper int                            // slot 1 or 2
	have   [encoder.ReferenceSlots]bool   // the viewer decoded that frame
	newest uint32                         // latest frame decoded
}

func (r *refTracker) key(id uint32) {
	for i := range r.slots {
		r.slots[i], r.have[i] = id, false
	}
	r.keeper = 1
}

func (r *refTracker) sent(id uint32, u encoder.References) {
	for i := range r.slots {
		if u.Update&(1<<i) != 0 {
			r.slots[i], r.have[i] = id, false
		}
	}
}

func (r *refTracker) decoded(newest uint32, earlier uint64) {
	r.newest = max(r.newest, newest)
	for i, id := range r.slots {
		if id == 0 || id > newest {
			continue
		}
		if d := newest - id; d == 0 || d <= 64 && earlier&(1<<(d-1)) != 0 {
			r.have[i] = true
		}
	}
	if other := 3 - r.keeper; r.have[other] && (!r.have[r.keeper] || r.slots[other] > r.slots[r.keeper]) {
		r.keeper = other
	}
}

// canRecover reports whether the viewer decoded a frame still in a slot.
func (r *refTracker) canRecover() bool { return r.have[0] || r.have[1] || r.have[2] }

// plan returns the slots for the next frame and the ids it may predict
// from. ok is false when only a keyframe will do.
func (r *refTracker) plan(recovery bool) (u encoder.References, bases []uint32, ok bool) {
	newest := max(r.slots[0], r.slots[1], r.slots[2])
	if recovery {
		best := -1
		for i := range r.slots {
			if r.have[i] && (best < 0 || r.slots[i] > r.slots[best]) {
				best = i
			}
		}
		if best < 0 || newest-r.slots[best] >= math.MaxUint16 {
			return u, nil, false
		}
		u.Use, bases = 1<<best, []uint32{r.slots[best]}
	} else {
		u.Use, bases = 1, []uint32{r.slots[0]}
		if r.have[r.keeper] && r.slots[r.keeper] != r.slots[0] && r.slots[0]-r.slots[r.keeper] < math.MaxUint16 {
			u.Use |= 1 << r.keeper
			bases = append(bases, r.slots[r.keeper])
		}
	}
	u.Update = 1
	// Replace the waiting slot once its frame is settled: promoted or older
	// than the keeper, overtaken by a decoded frame, or cut off by recovery.
	other := 3 - r.keeper
	if r.have[r.keeper] && (recovery || r.have[other] || r.slots[other] <= max(r.slots[r.keeper], r.newest)) {
		u.Update |= 1 << other
	}
	return u, bases, true
}
