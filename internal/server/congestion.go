package server

import (
	"time"

	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
)

// congestionHold is how long a path counts as congested after the last
// evidence of it. Paths flap; the measures taken shouldn't.
const congestionHold = 10 * time.Second

// lossWindow counts the video packets sent within half a second of the first.
// Feedback reports each packet once, in the order sent, so the first packet
// sent later starts the next window. A report can be observed after a later one,
// though; packets sent before the window are ignored, and any loss among them.
type lossWindow struct {
	start         time.Time
	packets, lost int
	seen          time.Time // when a report last added to a window with congestion loss
}

func (w *lossWindow) observe(r rtpfb.Report, pkts []rtcp.Packet, video uint32) {
	added := false
	judge := func() {
		// One packet lost on a quiet screen is weak evidence.
		if added && w.packets >= 20 && float64(w.lost) > congestionLoss*float64(w.packets) {
			w.seen = r.Arrival
		}
	}
	for _, p := range r.PacketReports {
		if !p.IsTWCC || p.SSRC != video || !p.Arrived && !coveredByFeedback(p.TWCCSequenceNumber, pkts) {
			continue
		}
		if p.Departure.Before(w.start) {
			continue
		}
		if p.Departure.Sub(w.start) >= 500*time.Millisecond {
			judge()
			w.start, w.packets, w.lost = p.Departure, 0, 0
		}
		added = true
		w.packets++
		if !p.Arrived {
			w.lost++
		}
	}
	judge()
}

// pathCongestion tells whether a viewer's path has room for bursts. It judges
// evidence the way rateControl does, from the same inputs.
type pathCongestion struct {
	evidence time.Time // when the latest arrived
}

// observe weighs queueing and the controller's state at the time. Loss is
// marked separately, by lossWindow.
//
// capped means rateControl holds the encoder below its limit; that is not
// the raw estimate, which is also low when an idle screen sends little.
//
// Estimates and samples outlive the feedback behind them, so the evidence
// is dated by the sample: looking at it again doesn't extend the hold.
func (c *pathCongestion) observe(s deliverySample, overuse, capped bool) {
	if overuse || capped || s.queue > 25*time.Millisecond {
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
