package server

import (
	"fmt"
	"math/rand/v2"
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
			want            bool
		}{
			{"no feedback yet", deliverySample{}, true, true, false},
			{"clear", sample(0, 5*time.Millisecond, 100, 0.01), false, false, false},
			{"queue", sample(0, 40*time.Millisecond, 100, 0), false, false, true},
			{"loss, which lossWindow judges", sample(0, 0, 100, 0.1), false, false, false},
			{"overuse", sample(0, 0, 100, 0), true, false, true},
			{"encoder held below its limit", sample(0, 0, 100, 0), false, true, true},
		} {
			var c pathCongestion
			c.observe(tc.s, tc.overuse, tc.capped)
			if got := c.active(at(0)); got != tc.want {
				t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
			}
		}
	})
	t.Run("feedback stops while congested", func(t *testing.T) {
		var c pathCongestion
		for s := 0.0; s < 30; s += 0.25 { // the same sample, seen again and again
			c.observe(sample(0, 40*time.Millisecond, 100, 0.2), true, true)
		}
		check(t, &c, 9.9, true)
		check(t, &c, 10, false)
	})
	t.Run("hold restarts with new evidence", func(t *testing.T) {
		var c pathCongestion
		c.observe(sample(0, 40*time.Millisecond, 100, 0), false, false)
		c.observe(sample(8, 40*time.Millisecond, 100, 0), false, false)
		c.observe(sample(9, 0, 100, 0), false, false)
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
			c.observe(d, false, rc.cap < limit*9/10)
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
						c.observe(d.snapshot(), false, false)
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

// reportLoss feeds packets to d as Pion does: each once, in the order sent.
func reportLoss(d *deliveryMonitor, at time.Time, pkts []rtpfb.PacketReport) {
	d.observe(rtpfb.Report{Arrival: at, PacketReports: pkts}, []rtcp.Packet{&rtcp.TransportLayerCC{
		BaseSequenceNumber: pkts[0].TWCCSequenceNumber, PacketStatusCount: uint16(len(pkts)),
	}})
}

func TestLossWindow(t *testing.T) {
	const video, repair = 1, 2
	start := time.Now()
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	type burst struct {
		at          float64
		ssrc        uint32
		n           int
		first, last int // lost at the start and the end
	}
	type reports [][]burst
	for _, tc := range []struct {
		name string
		reports
		want float64 // when loss was last seen: a report's last departure, 0 for never
	}{
		{"idle, then clean", reports{{{1, video, 40, 0, 10}}, {{31, video, 40, 0, 0}}}, 1},
		{"clean in the next window", reports{{{1, video, 40, 0, 10}}, {{2.5, video, 40, 0, 0}}}, 1},
		{"then only repair packets", reports{{{1, video, 40, 0, 10}}, {{1.2, repair, 40, 0, 0}}, {{5, repair, 40, 0, 0}}}, 1},
		{"start of a burst", reports{{{1, video, 200, 0, 0}}, {{4, video, 40, 10, 0}}}, 4},
		{"start of a burst in the next window", reports{{{1, video, 200, 0, 0}}, {{2.5, video, 40, 10, 0}}}, 2.5},
		{"too little at the start", reports{{{1, video, 18, 0, 0}}, {{4, video, 100, 2, 0}}}, 0},
		{"too little at the start of a big burst", reports{{{1, video, 40, 0, 0}}, {{4, video, 1000, 25, 0}}}, 0},
		{"whole burst, then repair", reports{{{1, video, 40, 0, 0}}, {{4, video, 40, 40, 0}, {4.01, repair, 5, 0, 0}}}, 4.01},
		{"whole burst, then video in the same report", reports{{{1, video, 40, 0, 0}}, {{4, video, 40, 40, 0}, {5, video, 1, 0, 0}}}, 5},
		{"whole burst, then a later loss", reports{{{1, video, 40, 0, 0}}, {{4, video, 40, 40, 0}, {7, video, 1, 1, 0}, {7, repair, 1, 0, 0}}}, 7},
		{"lone loss, then a lossy burst", reports{{{1, video, 200, 0, 0}, {1.6, video, 1, 1, 0}, {2.3, video, 40, 10, 0}}}, 2.3},
		{"lone loss, then a lossy burst past the rebase", reports{{{1, video, 40, 0, 0}}, {{1.6, video, 1, 1, 0}, {3.1, video, 40, 10, 0}}}, 3.1},
		{"lone loss, then a burst losing little", reports{{{1, video, 18, 0, 0}}, {{1.6, video, 1, 1, 0}, {2.2, video, 100, 2, 0}}}, 0},
		{"one of a few", reports{{{1, video, 4, 1, 0}}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := deliveryMonitor{video: video}
			var c pathCongestion
			seq := uint16(65500) // wraps
			for _, bursts := range tc.reports {
				var pkts []rtpfb.PacketReport
				var end time.Time
				for _, b := range bursts {
					end = at(b.at)
					for i := range b.n {
						pkts = append(pkts, rtpfb.PacketReport{
							IsTWCC: true, SSRC: b.ssrc, Size: 1000, TWCCSequenceNumber: seq,
							Arrived: i >= b.first && i < b.n-b.last, Departure: end, Arrival: end,
						})
						seq++
					}
				}
				reportLoss(&d, end, pkts)
				c.mark(d.lastLoss())
				c.observe(d.snapshot(), false, false)
			}
			if tc.want == 0 {
				if !c.evidence.IsZero() {
					t.Errorf("loss seen at %v", c.evidence.Sub(start))
				}
				return
			}
			// The hold must run from then, whichever way the loss was found.
			if end := at(tc.want).Add(congestionHold); !c.active(end.Add(-time.Millisecond)) || c.active(end) {
				t.Errorf("loss seen at %v, want %vs", c.evidence.Sub(start), tc.want)
			}
		})
	}
}

// Random traffic, against counting every window afresh after every report.
func TestLossWindowRandom(t *testing.T) {
	const video = 1
	rng := rand.New(rand.NewPCG(1, 2))
	marked, unmarked := 0, 0
	for run := range 300 {
		d := deliveryMonitor{video: video}
		now := time.Now()
		var sent []rtpfb.PacketReport // all reported so far
		var want time.Time
		seq := uint16(rng.Uint32())
		lossRate := rng.Float64() * 0.15
		for range 30 {
			var pkts []rtpfb.PacketReport
			for range 1 + rng.IntN(60) {
				switch rng.IntN(40) {
				case 0:
					now = now.Add(time.Duration(rng.IntN(3000)) * time.Millisecond)
				case 1, 2, 3, 4, 5:
					now = now.Add(time.Duration(rng.IntN(100)) * time.Millisecond)
				}
				pkts = append(pkts, rtpfb.PacketReport{
					IsTWCC: true, SSRC: video + uint32(rng.IntN(5)/4), Size: 1000, TWCCSequenceNumber: seq,
					Arrived: rng.Float64() >= lossRate, Departure: now, Arrival: now,
				})
				seq++
			}
			old := len(sent)
			sent = append(sent, pkts...)
			at := now.Add(time.Millisecond)
			for i := 0; i < len(sent); {
				if sent[i].SSRC != video {
					i++
					continue
				}
				n, lost, added, first := 0, 0, false, sent[i].Departure
				for ; i < len(sent) && sent[i].Departure.Before(first.Add(500*time.Millisecond)); i++ {
					if sent[i].SSRC == video {
						n++
						added = added || i >= old
						if !sent[i].Arrived {
							lost++
						}
					}
				}
				if added && n >= 20 && lost*20 > n {
					want = at
				}
			}
			reportLoss(&d, at, pkts)
			if got := d.lastLoss(); !got.Equal(want) {
				t.Fatalf("run %d: loss seen at %v, want %v", run, got, want)
			}
			if want.Equal(at) {
				marked++
			} else {
				unmarked++
			}
		}
	}
	if marked < 1000 || unmarked < 1000 {
		t.Errorf("one-sided test: %d reports with loss, %d without", marked, unmarked)
	}
}

// The video and audio RTCP readers share the monitor, so a report can be
// observed after a later one. It must leave that one's window alone.
func TestLossWindowReversed(t *testing.T) {
	start := time.Now()
	type burst struct {
		at      float64
		n, lost int
	}
	for _, tc := range []struct {
		name    string
		reports []burst // in the order observed
		want    float64 // when loss was last seen, 0 for never
	}{
		{"too few packets in either", []burst{{6, 10, 2}, {1, 10, 0}}, 0},
		{"loss in the late report is ignored", []burst{{6, 200, 0}, {1, 40, 10}}, 0},
		{"loss in both", []burst{{6, 40, 10}, {1, 40, 10}}, 6},
		{"window continues after the late report", []burst{{1, 10, 2}, {0.4, 5, 0}, {1.1, 10, 0}}, 1.1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := deliveryMonitor{video: 1} // no window yet
			at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
			for i, b := range tc.reports {
				var pkts []rtpfb.PacketReport
				for j := range b.n {
					pkts = append(pkts, rtpfb.PacketReport{
						IsTWCC: true, SSRC: 1, Size: 1000, TWCCSequenceNumber: uint16(i*1000 + j),
						Arrived: j >= b.lost, Departure: at(b.at), Arrival: at(b.at),
					})
				}
				reportLoss(&d, at(b.at), pkts)
			}
			got := d.lastLoss()
			if tc.want == 0 && !got.IsZero() || tc.want != 0 && !got.Equal(at(tc.want)) {
				t.Errorf("loss seen at %v, want %vs", got.Sub(start), tc.want)
			}
		})
	}
}
