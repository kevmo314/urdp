package server

import (
	"sync"
	"time"

	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
)

// Why a keyframe was sent, as shown in /api/stats.
const (
	keyOpen     = "open"     // the encoder was (re)opened
	keyJoin     = "join"     // a viewer connected
	keyScale    = "scale"    // the resolution changed
	keyLoss     = "loss"     // a viewer asked with PLI/FIR
	keyPeriodic = "periodic" // -keyint
)

const (
	// Assumed until the first receiver report.
	defaultRTT = 100 * time.Millisecond
	// feedbackDelay is how long past its arrival we wait to hear that a
	// keyframe got through; browsers send feedback every 50-100ms.
	feedbackDelay = 100 * time.Millisecond
	maxKeyWindow  = 500 * time.Millisecond
)

// keyframes decides when to encode a keyframe. Joining viewers, reopened
// encoders and scale changes always get one. Viewers repeat PLIs until a
// keyframe arrives, so a request that crossed one already on its way waits
// to see whether that one arrives, and only then costs every viewer another.
type keyframes struct {
	mu      sync.Mutex
	want    string // cause of a request that can't wait
	viewers map[*viewerKeyframes]struct{}

	// The last keyframe sent. id tells keyframes apart.
	id          uint64
	at          time.Time
	first, last uint16 // RTP sequence numbers
	bytes       int
	stats       keyframeStats
}

type keyframeStats struct {
	Sent                map[string]int // by cause
	LastBytes, MaxBytes int
	TotalBytes          int64
	LastCause           string
}

// viewerKeyframes tracks one viewer's requests. Guarded by keyframes.mu.
type viewerKeyframes struct {
	bps func() int // the viewer's estimated bandwidth; may be nil
	rtt time.Duration
	// since is when the oldest unanswered request arrived.
	since time.Time

	// Delivery of keyframe id, from transport-wide feedback.
	id      uint64
	arrived map[uint16]struct{}
	lost    bool // anything since it started

	plis, coalesced int
}

func (k *keyframes) add(v *viewerKeyframes) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.viewers == nil {
		k.viewers = map[*viewerKeyframes]struct{}{}
	}
	k.viewers[v] = struct{}{}
}

func (k *keyframes) remove(v *viewerKeyframes) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.viewers, v)
}

// request asks for a keyframe unconditionally.
func (k *keyframes) request(cause string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.want == "" || k.want == keyLoss {
		k.want = cause
	}
}

// pli handles a viewer's keyframe request.
func (k *keyframes) pli(v *viewerKeyframes, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v.plis++
	if k.want != "" {
		v.coalesced++
		return
	}
	if k.at.IsZero() || !now.Before(k.at.Add(k.window(v))) {
		k.want = keyLoss
		return
	}
	v.coalesced++
	if v.since.IsZero() {
		v.since = now
	}
}

// window is how long after the last keyframe a request may still have been
// sent before that keyframe reached v.
func (k *keyframes) window(v *viewerKeyframes) time.Duration {
	d := v.rtt
	if d == 0 {
		d = defaultRTT
	}
	if v.bps != nil {
		if bps := v.bps(); bps > 0 {
			d += time.Duration(float64(k.bytes*8) / float64(bps) * float64(time.Second))
		}
	}
	return min(d, maxKeyWindow)
}

// due returns why a keyframe is needed now, or "".
func (k *keyframes) due(now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.want != "" {
		return k.want
	}
	for v := range k.viewers {
		if v.since.IsZero() {
			continue
		}
		wait := k.window(v)
		switch {
		case v.id == k.id && !v.lost && len(v.arrived) == int(k.last-k.first)+1:
			v.since = time.Time{} // it got the keyframe, and everything since
		case v.id == k.id && v.lost && now.Sub(k.at) >= wait, now.Sub(k.at) >= wait+feedbackDelay:
			// Lost, or no word of it.
			return keyLoss
		}
	}
	return ""
}

// take claims the pending request, if any, for the frame about to be encoded.
func (k *keyframes) take(now time.Time) string {
	cause := k.due(now)
	k.mu.Lock()
	defer k.mu.Unlock()
	if cause != "" {
		k.want = ""
		for v := range k.viewers {
			v.since = time.Time{}
		}
	}
	return cause
}

// sending records that packets first through last of a keyframe are about to
// go out; start marks its first packets, as slices are sent one at a time.
func (k *keyframes) sending(now time.Time, first, last uint16, bytes int, start bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if start {
		k.id++
		k.at, k.first, k.bytes = now, first, 0
		if k.want == keyLoss {
			k.want = "" // asked while this one was being encoded
		}
	}
	k.last = last
	k.bytes += bytes
}

// sent counts a finished keyframe.
func (k *keyframes) sent(cause string, bytes int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if cause == "" {
		cause = keyPeriodic
	}
	s := &k.stats
	if s.Sent == nil {
		s.Sent = map[string]int{}
	}
	s.Sent[cause]++
	s.LastCause, s.LastBytes, s.MaxBytes = cause, bytes, max(s.MaxBytes, bytes)
	s.TotalBytes += int64(bytes)
}

func (k *keyframes) snapshot() keyframeStats {
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.stats
	s.Sent = make(map[string]int, len(k.stats.Sent))
	for c, n := range k.stats.Sent {
		s.Sent[c] = n
	}
	return s
}

func (k *keyframes) viewerStats(v *viewerKeyframes, out map[string]any) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out["keyframeRequests"], out["keyframeRequestsCoalesced"] = v.plis, v.coalesced
	out["rttMs"] = float64(v.rtt.Microseconds()) / 1000
}

// feedback notes which packets since the last keyframe reached v.
func (k *keyframes) feedback(v *viewerKeyframes, ssrc uint32, report rtpfb.Report, pkts []rtcp.Packet) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.id == 0 {
		return
	}
	if v.id != k.id {
		v.id, v.lost, v.arrived = k.id, false, map[uint16]struct{}{}
	}
	for _, p := range report.PacketReports {
		if !p.IsTWCC || p.SSRC != ssrc || seqBefore(p.RTPSequenceNumber, k.first) || p.Departure.Before(k.at) {
			continue
		}
		if !p.Arrived {
			v.lost = v.lost || coveredByFeedback(p.TWCCSequenceNumber, pkts)
		} else if !seqBefore(k.last, p.RTPSequenceNumber) {
			v.arrived[p.RTPSequenceNumber] = struct{}{}
		}
	}
}

// roundTrip updates v's round-trip time from a receiver report (RFC 3550 6.4.1).
func (k *keyframes) roundTrip(v *viewerKeyframes, now time.Time, r rtcp.ReceptionReport) {
	if r.LastSenderReport == 0 {
		return
	}
	d := ntpMiddle(now) - r.LastSenderReport - r.Delay
	if int32(d) < 0 {
		return // clock granularity on a very short path
	}
	rtt := time.Duration(d) * time.Second >> 16
	if rtt > 10*time.Second {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	v.rtt = max(rtt, time.Millisecond)
}

// ntpMiddle is the middle 32 bits of t as an NTP timestamp, in 1/65536 s.
func ntpMiddle(t time.Time) uint32 {
	const ntpEpoch = 2208988800 // 1900 to 1970, in seconds
	return uint32(uint64(t.Unix()+ntpEpoch)<<16 | uint64(t.Nanosecond())<<16/1e9)
}
