package server

import (
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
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

// A nominal one fps encoder should process an entire burst immediately.
// End the stream after the burst so a broken polling loop cannot spin.
type burstSource struct {
	*capture.TestSource
	left int
}

func (*burstSource) EventDriven() bool { return true }
func (s *burstSource) Capture(wait time.Duration) (*capture.Frame, bool, error) {
	if s.left == 0 {
		return nil, false, capture.ErrNotFound
	}
	s.left--
	return s.TestSource.Capture(wait)
}

func TestNativeUpdatesIgnoreNominalFPS(t *testing.T) {
	src := &burstSource{capture.NewTestSource(64, 64), 4}
	p, err := newPipeline("burst", encoder.H264, src, encoder.Options{Backend: "software", FPS: 1, BitrateKbps: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	select {
	case <-p.done:
		if src.left != 0 || p.Stats().Bytes == 0 {
			t.Fatal("burst was not encoded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("native updates waiting on nominal encoder clock")
	}
}
