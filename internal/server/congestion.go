package server

import "time"

// congestionHold is how long a path counts as congested after the last
// evidence of it. Paths flap; the measures taken shouldn't.
const congestionHold = 10 * time.Second

// pathCongestion tells whether a viewer's path has room for bursts. It judges
// evidence the way rateControl does, from the same inputs.
type pathCongestion struct {
	evidence time.Time // when the latest arrived
}

// observe weighs a delivery sample with the controller's state at the time.
// capped means rateControl holds the encoder below its limit; that is not
// the raw estimate, which is also low when an idle screen sends little.
//
// Estimates and samples outlive the feedback behind them, so the evidence
// is dated by the sample: looking at it again doesn't extend the hold.
func (c *pathCongestion) observe(s deliverySample, overuse, capped bool, loss float64) {
	if overuse || capped || s.queue > 25*time.Millisecond || lossy(s.packets, max(s.loss, loss)) {
		c.mark(s.at)
	}
}

func (c *pathCongestion) mark(at time.Time) {
	if at.After(c.evidence) {
		c.evidence = at
	}
}

func (c *pathCongestion) active(now time.Time) bool {
	return !c.evidence.IsZero() && now.Sub(c.evidence) < congestionHold
}

// lossy reports whether loss is evidence of congestion. One packet lost on a
// quiet screen isn't.
func lossy(packets int, loss float64) bool { return packets >= 20 && loss > congestionLoss }
