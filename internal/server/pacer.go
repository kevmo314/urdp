package server

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/rtp"
)

const (
	// Large frames leave at paceGain times the viewer's estimated bandwidth,
	// or faster if that wouldn't finish within the frame's budget.
	paceGain = 2.5
	// The first paceBurst average frames' worth (at the estimated rate, but at
	// least paceMinBurst bytes) of every frame leaves at once, so only frames
	// well above average are spread out.
	paceBurst    = 2
	paceMinBurst = 12_000
	paceTick     = time.Millisecond
	// How long after the last sign of congestion to keep pacing.
	paceHold = 10 * time.Second
)

// pacer spreads the packets of large video frames over part of the frame
// interval, so a keyframe doesn't overflow a short router queue. A new frame
// first flushes what's left of the one before, so pacing never delays the
// next frame. On a path that has shown no congestion it does nothing: there
// a burst is the fastest way to deliver a frame.
//
// It sits above the interceptors that stamp transport-wide sequence numbers,
// generate FEC, count sent packets and answer NACKs. Those see each packet
// when it really leaves, and retransmissions don't queue here.
type pacer struct {
	interceptor.NoOp
	target   func() int // estimated bandwidth in bps
	limited  func() bool
	interval time.Duration // between frames
	frames   atomic.Uint64 // that needed pacing

	mu        sync.Mutex
	wake      *sync.Cond
	closed    bool
	timestamp uint32 // of the frame being sent
	started   bool
	burst     int // bytes this frame may still send at once
	deadline  time.Time
	rate      float64 // bytes per second
	queue     []pacedPacket
	queued    int // bytes
	free      []pacedPacket
}

type pacedPacket struct {
	w       interceptor.RTPWriter
	header  rtp.Header
	payload []byte
	attr    interceptor.Attributes
}

func newPacer(interval time.Duration, target func() int, limited func() bool) *pacer {
	p := &pacer{interval: interval, target: target, limited: limited}
	p.wake = sync.NewCond(&p.mu)
	return p
}

func (p *pacer) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	go p.run()
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		return p.write(w, h, payload, a)
	})
}

func (p *pacer) write(w interceptor.RTPWriter, h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started || h.Timestamp != p.timestamp {
		p.flush()
		p.started, p.timestamp = true, h.Timestamp
		p.deadline = time.Now().Add(p.interval * 3 / 4)
		rate := float64(p.target()) / 8
		p.rate = rate * paceGain
		p.burst = max(paceMinBurst, int(paceBurst*rate*p.interval.Seconds()))
		if !p.limited() {
			p.burst = 1 << 30
		}
	}
	if len(p.queue) == 0 && (p.burst >= len(payload) || p.closed) {
		p.burst -= len(payload)
		return w.Write(h, payload, a)
	}
	if p.burst >= 0 {
		p.burst = -1
		p.frames.Add(1)
	}
	var pkt pacedPacket
	if n := len(p.free); n > 0 {
		pkt, p.free = p.free[n-1], p.free[:n-1]
	}
	pkt.w, pkt.header, pkt.attr = w, h.Clone(), a
	pkt.payload = append(pkt.payload[:0], payload...)
	p.queue = append(p.queue, pkt)
	p.queued += len(payload)
	if len(p.queue) == 1 {
		p.wake.Signal()
	}
	return len(payload), nil
}

// send writes out the first n queued packets. Called with mu held.
func (p *pacer) send(n int) {
	for i := range p.queue[:n] {
		pkt := &p.queue[i]
		p.queued -= len(pkt.payload)
		_, _ = pkt.w.Write(&pkt.header, pkt.payload, pkt.attr)
		p.free = append(p.free, pacedPacket{payload: pkt.payload})
	}
	p.queue = p.queue[:copy(p.queue, p.queue[n:])]
}

func (p *pacer) flush() { p.send(len(p.queue)) }

// run drains the queue in steps.
func (p *pacer) run() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for !p.closed {
		if len(p.queue) == 0 {
			p.wake.Wait()
			continue
		}
		last, frame := time.Now(), p.timestamp
		credit := 0.0
		for len(p.queue) > 0 && p.timestamp == frame {
			p.mu.Unlock()
			time.Sleep(paceTick)
			p.mu.Lock()
			if p.timestamp != frame {
				break // flushed; the new frame starts afresh
			}
			now := time.Now()
			left := p.deadline.Sub(now)
			if left <= 0 {
				p.flush()
				break
			}
			step := now.Sub(last)
			last = now
			// What remains, including slices still being encoded, must fit
			// the time left.
			rate := max(p.rate, float64(p.queued)/(left+step).Seconds())
			credit += rate * step.Seconds()
			n := 0
			for ; n < len(p.queue) && credit >= float64(len(p.queue[n].payload)); n++ {
				credit -= float64(len(p.queue[n].payload))
			}
			p.send(n)
		}
	}
}

func (p *pacer) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.queue, p.queued = nil, 0
	p.wake.Signal()
	return nil
}

type pacerFactory struct{ *pacer }

func (f pacerFactory) NewInterceptor(string) (interceptor.Interceptor, error) { return f.pacer, nil }

// congestionSigns reports whether bwe's path has recently lost packets or
// been estimated below maxBps.
func congestionSigns(bwe func() cc.BandwidthEstimator, maxBps int) func() bool {
	var last time.Time
	return func() bool {
		b := bwe()
		if b == nil {
			return false
		}
		now := time.Now()
		congested := b.GetTargetBitrate() < maxBps*9/10
		if r, ok := b.(*repairBWE); ok {
			s := r.delivery.snapshot()
			congested = congested || (now.Sub(s.at) < time.Second && s.loss > 0)
		}
		if congested {
			last = now
		}
		return now.Sub(last) < paceHold
	}
}
