//go:build windows || darwin

package capture

import (
	"testing"
	"time"
)

func TestFramePacer(t *testing.T) {
	var p framePacer
	const interval = time.Second / 60
	start := time.Now()
	if !p.reset(interval) {
		t.Fatal("pacing disabled")
	}
	for i := 0; i < 120; i++ {
		stamp := start.Add(time.Duration(i) * interval)
		now := stamp.Add(time.Duration(i%4) * time.Millisecond)
		p.advance(stamp, now)
		if want := stamp.Add(interval); !p.next.Equal(want) {
			t.Fatalf("slot %d: deadline drifted by %v", i, p.next.Sub(want))
		}
	}
	// A stale presentation time after a stall must not trigger a burst.
	now := start.Add(5 * time.Second)
	p.advance(start, now)
	if !p.next.Equal(now.Add(interval)) {
		t.Fatal("did not rebase after stall")
	}
	if !p.reset(2*interval) || !p.next.IsZero() {
		t.Fatal("rate change kept the previous deadline")
	}
	p.advance(time.Time{}, now)
	if !p.next.Equal(now.Add(2 * interval)) {
		t.Fatal("missing timestamp should use arrival time")
	}
	if p.reset(0) {
		t.Fatal("zero interval should disable pacing")
	}
	p.advance(now, now)
	if !p.next.IsZero() {
		t.Fatal("unpaced source set a deadline")
	}
}
