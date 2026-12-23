package server

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/input"
)

type streamHarness struct {
	inputStream
	mu  sync.Mutex
	log []string
}

func (h *streamHarness) apply(e input.Event) { h.log = append(h.log, e.Type+e.Code) }

func (h *streamHarness) packet(t *testing.T, msg string) string {
	t.Helper()
	ack, err := h.handle(&h.mu, []byte(msg), h.apply)
	if err != nil {
		t.Fatal(err)
	}
	return ack
}

func (h *streamHarness) expect(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(h.log, want) {
		t.Fatalf("applied %q, want %q", h.log, want)
	}
}

func (h *streamHarness) reliable(e input.Event) bool { return h.control(&h.mu, e, h.apply) }

func TestFastInputLossReorderDuplicate(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	h := &streamHarness{inputStream: inputStream{started: true}}
	const events = 500
	var want []string
	acked, sent := uint64(0), uint64(0)
	var flight []string // delivered in random order, some never or twice
	for step := 0; acked < events; step++ {
		if step > 100_000 {
			t.Fatal("stuck")
		}
		if sent < events && sent-acked < 20 {
			sent++
			want = append(want, fmt.Sprintf("kd%d", sent))
		}
		// Any run of unacknowledged events, not only from the oldest.
		first := acked + 1 + uint64(rng.IntN(int(sent-acked)))
		var list []string
		for i := first; i <= sent; i++ {
			list = append(list, fmt.Sprintf(`{"t":"kd","c":"%d"}`, i))
		}
		flight = append(flight, fmt.Sprintf(`{"p":%d,"s":%d,"e":[%s]}`, step, first, strings.Join(list, ",")))
		for len(flight) > 5 {
			i := rng.IntN(len(flight))
			msg := flight[i]
			if rng.IntN(4) != 0 { // else arrives again later
				flight = slices.Delete(flight, i, i+1)
			}
			if rng.IntN(3) == 0 {
				continue // lost
			}
			if h.packet(t, msg); rng.IntN(3) != 0 {
				acked = h.seq
			}
		}
	}
	h.expect(t, want...)
	if len(h.pending) != 0 {
		t.Errorf("%d events left over", len(h.pending))
	}
}

func TestInputStreamOrder(t *testing.T) {
	h := &streamHarness{}
	// Input sent before the viewer switched channels is still on its way.
	if ack := h.packet(t, `{"p":1,"s":1,"e":[{"t":"ku","c":"A"}]}`); ack != `{"p":1,"ack":0}` {
		t.Fatal(ack)
	}
	if h.reliable(input.Event{Type: "kd"}) {
		t.Fatal("swallowed an event")
	}
	h.expect(t)
	h.reliable(input.Event{Type: "input-start"})
	h.expect(t, "kuA")

	// Text overtakes the click it must follow, which was lost.
	h.log = nil
	h.reliable(input.Event{Type: "paste-text", ID: 1, Code: "secret"})
	h.packet(t, `{"p":2,"s":3,"e":[{"t":"paste","id":1},{"t":"kd","c":"Tab"}]}`)
	h.expect(t)
	h.packet(t, `{"p":3,"s":2,"e":[{"t":"d"},{"t":"paste","id":1}]}`)
	h.expect(t, "d", "pastesecret", "kdTab")

	// The paste event overtakes its text. What follows waits as well.
	h.log = nil
	if ack := h.packet(t, `{"p":4,"s":5,"e":[{"t":"caret"},{"t":"paste","id":2},{"t":"d"}]}`); ack != `{"p":4,"ack":5}` {
		t.Fatal(ack)
	}
	h.expect(t, "caret")
	h.reliable(input.Event{Type: "paste-text", ID: 2, Code: "x"})
	h.expect(t, "caret", "pastex", "d")
}

// A paste must not run if the click that chose its target never arrived.
func TestInputStreamClose(t *testing.T) {
	h := &streamHarness{inputStream: inputStream{started: true}}
	h.reliable(input.Event{Type: "paste-text", ID: 1, Code: "secret"})
	h.packet(t, `{"p":1,"s":2,"e":[{"t":"paste","id":1}]}`)
	h.close()
	h.packet(t, `{"p":2,"s":1,"e":[{"t":"d"},{"t":"paste","id":1}]}`)
	h.reliable(input.Event{Type: "paste-text", ID: 1, Code: "secret"})
	h.expect(t)
}

func TestInputStreamBounds(t *testing.T) {
	h := &streamHarness{inputStream: inputStream{started: true}}
	for i := range 50 {
		h.packet(t, fmt.Sprintf(`{"p":1,"s":%d,"e":[{"t":"kd"},{"t":"kd"}]}`, 2+i*1000))
		h.reliable(input.Event{Type: "paste-text", ID: uint32(i)})
	}
	if len(h.pending) > maxFastAhead || len(h.pastes) > maxPastes {
		t.Errorf("holding %d events, %d pastes", len(h.pending), len(h.pastes))
	}
	for _, bad := range []string{`{`, `{}`, `{"s":0,"e":[{"t":"kd"}]}`, `{"s":1,"e":[]}`, `"` + strings.Repeat("x", maxFastPacket) + `"`} {
		if _, err := h.handle(&h.mu, []byte(bad), h.apply); err == nil {
			t.Errorf("accepted %.20q", bad)
		}
	}
}

// A packet full of slow requests must not keep cursor updates for other
// viewers waiting until it's done.
func TestSlowInputYields(t *testing.T) {
	h := &streamHarness{inputStream: inputStream{started: true}}
	const n, each = 40, 20 * time.Millisecond
	started := make(chan struct{})
	var once sync.Once
	applied := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		msg := `{"p":1,"s":1,"e":[` + strings.TrimSuffix(strings.Repeat(`{"t":"copy"},`, n), ",") + `]}`
		_, _ = h.handle(&h.mu, []byte(msg), func(input.Event) {
			once.Do(func() { close(started) })
			time.Sleep(each)
			applied++
		})
	}()
	<-started
	h.mu.Lock()
	if applied > n/2 {
		t.Errorf("waited for %d of %d requests", applied, n)
	}
	h.close() // as when the session ends
	at := applied
	h.mu.Unlock()
	<-done
	if applied != at {
		t.Error("applied input after closing")
	}
}

func TestAnnounceFastOnce(t *testing.T) {
	s := &session{}
	s.announceFast() // neither channel yet
	if s.announced {
		t.Error("announced without channels")
	}
	s.ctl, s.fast = &webrtc.DataChannel{}, &webrtc.DataChannel{}
	s.announceFast()
	if s.announced {
		t.Error("announced before the channels opened")
	}
}
