package server

import (
	"sync/atomic"
	"time"
)

// congestionHold is how long a path counts as congested after the last
// evidence of it. Paths flap; the measures taken shouldn't.
const congestionHold = 10 * time.Second

// pathCongestion tells whether a viewer's path has room for bursts. It judges
// evidence the way rateControl does, from the same inputs, and is safe to
// read from any goroutine.
type pathCongestion struct {
	evidence atomic.Int64 // when the latest arrived, in Unix ns
}

// observe weighs a delivery sample with the controller's state at the time.
// capped means rateControl holds the encoder below its limit; that is not
// the raw estimate, which is also low when an idle screen sends little.
//
// Estimates and samples outlive the feedback behind them, so the evidence
// is dated by the sample and a stale sample is none at all. One packet lost
// on a quiet screen is weak evidence too.
func (c *pathCongestion) observe(now time.Time, s deliverySample, overuse, capped bool, loss float64) {
	if s.at.IsZero() || now.Sub(s.at) > time.Second {
		return
	}
	if overuse || capped || s.queue > 25*time.Millisecond || s.packets >= 20 && max(s.loss, loss) > congestionLoss {
		c.evidence.Store(s.at.UnixNano())
	}
}

func (c *pathCongestion) active(now time.Time) bool {
	at := c.evidence.Load()
	return at != 0 && now.UnixNano()-at < int64(congestionHold)
}
