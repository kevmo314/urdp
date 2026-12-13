package server

import (
	"testing"
	"time"
)

func TestNextCapture(t *testing.T) {
	const interval = time.Second / 60
	start := time.Now()
	deadline := nextCapture(time.Time{}, start, start.Add(time.Millisecond), interval)
	for i := 1; i <= 120; i++ {
		want := start.Add(time.Duration(i) * interval)
		if !deadline.Equal(want) {
			t.Fatalf("frame %d drifted by %s", i, deadline.Sub(want))
		}
		late := deadline.Add(600 * time.Microsecond)
		deadline = nextCapture(deadline, late, late.Add(time.Millisecond), interval)
	}
	stall := deadline.Add(10 * interval)
	if got := nextCapture(deadline, stall, stall, interval); !got.Equal(stall.Add(interval)) {
		t.Fatal("catch-up after stall")
	}
	if got := nextCapture(deadline, deadline, stall, interval); !got.Equal(stall.Add(interval - interval/4)) {
		t.Fatal("failed to rebase after blocking capture")
	}
}
