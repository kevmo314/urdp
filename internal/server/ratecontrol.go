package server

import "time"

// rateControl turns a GCC bandwidth estimate into an encoder bitrate cap.
//
// GCC can mistake an idle screen for a slow link. A static desktop can
// drive its estimate to the minimum and starve the next burst of motion.
// Ignore decreases
// while application limited unless GCC detects congestion. Always accept
// recovery: at reduced resolution the stream may never fill the old cap.
type rateControl struct {
	min, max   int // bps
	cap        int
	lastSample time.Time
	lastQueue  time.Duration
}

const (
	congestionLoss = 0.05
	// Below this fraction of the cap the stream is application limited
	// and GCC's estimate says more about the content than the link.
	appLimitedShare = 0.5
)

func newRateControl(minBps, maxBps int) *rateControl {
	return &rateControl{min: minBps, max: maxBps, cap: maxBps}
}

// update feeds GCC's target and congestion signals along with the rate
// actually sent, and returns the new cap in bps.
func (r *rateControl) update(target, sent int, overuse bool, loss float64) int {
	switch {
	case overuse || loss > congestionLoss:
		r.cap = min(r.cap, target)
	case target > r.cap || float64(sent) >= appLimitedShare*float64(r.cap):
		r.cap = target
	}
	r.cap = min(max(r.cap, r.min), r.max)
	return r.cap
}

// withDelivery uses complete feedback windows to check GCC's instantaneous
// estimate. A late batch followed by a return to baseline is not a persistent
// queue. Never increase twice on the same feedback or on stale feedback.
func (r *rateControl) withDelivery(now time.Time, s deliverySample, target, sent int, overuse bool, loss float64) int {
	if s.at.IsZero() {
		return r.update(target, sent, overuse, loss)
	}
	if now.Sub(s.at) > time.Second {
		return r.update(min(target, r.cap), sent, overuse, loss)
	}
	if !s.at.After(r.lastSample) {
		return r.cap
	}
	draining := s.queue+15*time.Millisecond < r.lastQueue
	r.lastSample, r.lastQueue = s.at, s.queue
	switch {
	case s.queue > 50*time.Millisecond && !draining:
		// Reduce promptly when even the fastest packets are delayed.
		// The delivered media rate already excludes repair traffic.
		r.cap = min(r.cap*85/100, max(target, s.bps*85/100))
	case s.loss > congestionLoss:
		// Back off proportionally for burst loss without a standing queue.
		// A single missing packet on a quiet screen is weak evidence.
		if s.packets >= 20 || loss > congestionLoss {
			r.cap = max(min(target, r.cap*95/100), int(float64(r.cap)*(1-min(s.loss, 0.5))))
		}
	case overuse || loss > congestionLoss || s.queue > 25*time.Millisecond:
		// Hold until the path clears.
	default:
		// Recover with real video, never padding. Bound each increase and
		// require actual media delivery before growing beyond GCC.
		next := target
		if s.loss < 0.02 && s.packets >= 8 && s.bps >= r.cap/3 && sent >= r.cap/3 {
			next = max(next, r.cap*112/100)
		}
		r.cap = max(r.cap, min(next, r.cap*125/100))
	}
	r.cap = min(max(r.cap, r.min), r.max)
	return r.cap
}
