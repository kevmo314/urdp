package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
)

func TestPathCongestion(t *testing.T) {
	start := time.Now()
	const limit = 20_000_000
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	sample := func(s float64, queue time.Duration, packets int, loss float64) deliverySample {
		return deliverySample{at: at(s), queue: queue, packets: packets, loss: loss, bps: limit}
	}
	check := func(t *testing.T, c *pathCongestion, s float64, want bool) {
		t.Helper()
		if got := c.active(at(s)); got != want {
			t.Errorf("after %vs: congested=%v, want %v", s, got, want)
		}
	}

	t.Run("signs", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			s               deliverySample
			overuse, capped bool
			loss            float64
			want            bool
		}{
			{"no feedback yet", deliverySample{}, true, true, 0.5, false},
			{"clear", sample(0, 5*time.Millisecond, 100, 0.01), false, false, 0, false},
			{"queue", sample(0, 40*time.Millisecond, 100, 0), false, false, 0, true},
			{"loss", sample(0, 0, 100, 0.1), false, false, 0, true},
			{"single packet lost on a quiet screen", sample(0, 0, 4, 0.25), false, false, 0.25, false},
			{"controller's loss", sample(0, 0, 100, 0), false, false, 0.1, true},
			{"overuse", sample(0, 0, 100, 0), true, false, 0, true},
			{"encoder held below its limit", sample(0, 0, 100, 0), false, true, 0, true},
		} {
			var c pathCongestion
			c.observe(tc.s, tc.overuse, tc.capped, tc.loss)
			if got := c.active(at(0)); got != tc.want {
				t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
			}
		}
	})
	t.Run("feedback stops while congested", func(t *testing.T) {
		var c pathCongestion
		for s := 0.0; s < 30; s += 0.25 { // the same sample, seen again and again
			c.observe(sample(0, 40*time.Millisecond, 100, 0.2), true, true, 0.2)
		}
		check(t, &c, 9.9, true)
		check(t, &c, 10, false)
	})
	t.Run("hold restarts with new evidence", func(t *testing.T) {
		var c pathCongestion
		c.observe(sample(0, 40*time.Millisecond, 100, 0), false, false, 0)
		c.observe(sample(8, 40*time.Millisecond, 100, 0), false, false, 0)
		c.observe(sample(9, 0, 100, 0), false, false, 0)
		check(t, &c, 17.9, true)
		check(t, &c, 18, false)
	})
	// The raw estimate collapses while nothing is sent, but rateControl
	// ignores that, so the burst that ends it isn't taken for congestion.
	t.Run("idle then burst on a clean link", func(t *testing.T) {
		var c pathCongestion
		rc := newRateControl(minBitrate, limit)
		for s := 0.0; s < 20; s += 0.5 {
			sent := 50_000
			if s >= 15 {
				sent = limit
			}
			d := sample(s, 0, 8, 0)
			d.bps = sent
			rc.withDelivery(at(s), d, 1_000_000, sent, false, 0)
			c.observe(d, false, rc.cap < limit*9/10, 0)
			check(t, &c, s, false)
		}
	})

	// Each burst's feedback is over before the next frame looks at it, and
	// no sample completes if they are over two seconds apart.
	for _, gap := range []float64{1.5, 3} {
		for _, lost := range []int{0, 1, 10} {
			t.Run(fmt.Sprintf("%d of 40 packets lost every %vs", lost, gap), func(t *testing.T) {
				d := deliveryMonitor{video: 1}
				var c pathCongestion
				for burst := range 4 {
					sent := float64(burst) * gap
					if burst > 0 { // when the frame is about to be encoded
						c.mark(d.lastLoss())
						c.observe(d.snapshot(), false, false, 0)
						check(t, &c, sent, lost == 10)
					}
					var r rtpfb.Report
					r.Arrival = at(sent + 0.05)
					for i := range 40 {
						r.PacketReports = append(r.PacketReports, rtpfb.PacketReport{
							IsTWCC: true, SSRC: 1, Size: 1000, TWCCSequenceNumber: uint16(burst*40 + i),
							Arrived: i < 20 || i >= 20+lost, Departure: at(sent), Arrival: at(sent + 0.02),
						})
					}
					d.observe(r, []rtcp.Packet{&rtcp.TransportLayerCC{BaseSequenceNumber: uint16(burst * 40), PacketStatusCount: 40}})
				}
			})
		}
	}
}
