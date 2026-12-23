package server

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// repairable reports whether peeling XOR packets one missing packet at a time,
// as libwebrtc does, rebuilds every media packet. lost covers the media
// packets, then the row repair packets, then the columns'.
func repairable(n int, l repairLayout, lost []bool) bool {
	missing := append([]bool(nil), lost[:n]...)
	for again := true; again; {
		again = false
		for i := range l.packets() {
			if lost[n+i] {
				continue
			}
			hole, holes := 0, 0
			for m := range n {
				if in := i < l.rows && m/l.cols == i || i >= l.rows && m%l.cols == i-l.rows; in && missing[m] {
					hole, holes = m, holes+1
				}
			}
			if holes == 1 {
				missing[hole], again = false, true
			}
		}
	}
	for _, m := range missing {
		if m {
			return false
		}
	}
	return true
}

// The estimate that picks a layout has to match what really gets repaired.
func TestUnrepaired(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, link := range []struct{ loss, burst float64 }{{0.01, 1}, {0.03, 1}, {0.05, 1}, {0.03, 3}} {
		for _, n := range []int{1, 6, 20, 48} {
			in := linkQuality{loss: link.loss, burst: link.burst, rtt: 100 * time.Millisecond, capBps: 20_000_000}
			l := fecLayout(n, 1200, in)
			const frames = 40000
			failed := 0
			lost := make([]bool, n+l.packets())
			bad := false
			for range frames {
				for i := range lost {
					if bad {
						bad = r.Float64() >= 1/link.burst
					} else {
						bad = r.Float64() < link.loss/link.burst/(1-link.loss*(1-1/link.burst))
					}
					lost[i] = bad
					if link.burst == 1 {
						bad = false
					}
				}
				if !repairable(n, l, lost) {
					failed++
				}
			}
			got, want := float64(failed)/frames, unrepaired(n, l, link.loss, link.burst)
			name := fmt.Sprintf("loss %g burst %g n %d %+v", link.loss, link.burst, n, l)
			t.Logf("%s: %.4f, estimated %.4f", name, got, want)
			if got > 3*want+0.001 || want > 4*got+0.002 {
				t.Errorf("%s: %.4f of frames unrepaired, estimated %.4f", name, got, want)
			}
		}
	}
}
