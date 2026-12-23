package server

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

func TestPacer(t *testing.T) {
	const interval = 80 * time.Millisecond // long, to tolerate slow test machines
	type sent struct {
		seq uint16
		at  time.Time
	}
	setup := func(t *testing.T, limited bool) (write func(ts uint32, packets int), log func() []sent) {
		var mu sync.Mutex
		var out []sent
		// 100 bytes/ms: the burst is two average frames of 8 kB, and the
		// rest of 60 kB needs more than 250 bytes/ms to meet the deadline.
		p := newPacer(interval, func() int { return 800_000 }, func() bool { return limited })
		t.Cleanup(func() { p.Close() })
		w := p.BindLocalStream(&interceptor.StreamInfo{MimeType: "video/H264"}, interceptor.RTPWriterFunc(
			func(h *rtp.Header, b []byte, _ interceptor.Attributes) (int, error) {
				mu.Lock()
				defer mu.Unlock()
				if len(b) != 1000 || b[0] != byte(h.SequenceNumber) {
					t.Errorf("packet %d corrupted", h.SequenceNumber)
				}
				out = append(out, sent{h.SequenceNumber, time.Now()})
				return len(b), nil
			}))
		seq := uint16(0)
		buf := make([]byte, 1000) // reused, as the track does
		return func(ts uint32, packets int) {
				for range packets {
					buf[0] = byte(seq)
					_, _ = w.Write(&rtp.Header{SequenceNumber: seq, Timestamp: ts}, buf, nil)
					seq++
				}
			}, func() []sent {
				mu.Lock()
				defer mu.Unlock()
				for i, s := range out {
					if s.seq != uint16(i) {
						t.Fatalf("packet %d sent as number %d", s.seq, i)
					}
				}
				return append([]sent(nil), out...)
			}
	}

	t.Run("large frame is spread within its budget", func(t *testing.T) {
		write, log := setup(t, true)
		start := time.Now()
		write(1, 60)
		if d := time.Since(start); d > interval/4 {
			t.Errorf("writer blocked for %v", d)
		}
		if n := len(log()); n < 16 || n > 35 {
			t.Errorf("%d packets left at once, want about 16", n)
		}
		time.Sleep(interval * 5 / 4)
		got := log()
		if len(got) != 60 {
			t.Fatalf("%d of 60 packets sent", len(got))
		}
		if d := got[59].at.Sub(start); d < interval/4 || d > interval {
			t.Errorf("last packet after %v", d)
		}
	})
	t.Run("small frame leaves at once", func(t *testing.T) {
		write, log := setup(t, true)
		write(1, 12)
		if n := len(log()); n != 12 {
			t.Errorf("%d of 12 packets sent", n)
		}
	})
	t.Run("next frame flushes", func(t *testing.T) {
		write, log := setup(t, true)
		write(1, 60)
		write(2, 3)
		if n := len(log()); n != 63 {
			t.Errorf("%d of 63 packets sent", n)
		}
		time.Sleep(interval / 4)
		log()
	})
	t.Run("slices of one frame", func(t *testing.T) {
		write, log := setup(t, true)
		for range 4 {
			write(1, 15)
			time.Sleep(2 * time.Millisecond)
		}
		time.Sleep(interval * 5 / 4)
		if n := len(log()); n != 60 {
			t.Errorf("%d of 60 packets sent", n)
		}
	})
	t.Run("clear path is not paced", func(t *testing.T) {
		write, log := setup(t, false)
		write(1, 200)
		if n := len(log()); n != 200 {
			t.Errorf("%d of 200 packets sent", n)
		}
	})
}
