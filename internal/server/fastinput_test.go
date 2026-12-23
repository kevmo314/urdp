package server

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/kevmo314/urdp/internal/input"
)

type orderHarness struct {
	*inputOrder
	log []string
}

func newOrderHarness() *orderHarness {
	h := &orderHarness{}
	h.inputOrder = &inputOrder{
		apply:   func(e input.Event) { h.log = append(h.log, e.Type+e.Code) },
		release: func() { h.log = append(h.log, "release") },
	}
	return h
}

func (h *orderHarness) packet(t *testing.T, msg string) uint64 {
	t.Helper()
	ack, err := h.fast([]byte(msg))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Seq
}

func (h *orderHarness) expect(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(h.log, want) {
		t.Fatalf("applied %q, want %q", h.log, want)
	}
}

func TestFastInputLossReorderDuplicate(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	h := newOrderHarness()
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
		var list []string
		for i := acked + 1; i <= sent; i++ {
			list = append(list, fmt.Sprintf(`{"t":"kd","c":"%d"}`, i))
		}
		flight = append(flight, fmt.Sprintf(`{"p":%d,"s":%d,"e":[%s]}`, step, acked+1, strings.Join(list, ",")))
		for len(flight) > 5 {
			i := rng.IntN(len(flight))
			msg := flight[i]
			if rng.IntN(4) != 0 { // else arrives again later
				flight = slices.Delete(flight, i, i+1)
			}
			if rng.IntN(3) == 0 {
				continue // lost
			}
			if ack := h.packet(t, msg); rng.IntN(3) != 0 {
				acked = max(acked, ack)
			}
		}
	}
	h.expect(t, want...)
}

func TestInputOrderAcrossChannels(t *testing.T) {
	h := newOrderHarness()
	rel := func(msg string) {
		t.Helper()
		var e orderedEvent
		if err := json.Unmarshal([]byte(msg), &e); err != nil {
			t.Fatal(err)
		}
		h.reliable(e)
	}
	// Ctrl down is still in flight when the paste arrives, and the key after
	// the paste overtakes both.
	rel(`{"t":"paste","n":1,"f":1}`)
	rel(`{"t":"caret","f":3}`)
	h.expect(t)
	if ack := h.packet(t, `{"p":2,"s":1,"e":[{"t":"kd","c":"Ctrl"},{"t":"kd","c":"V","n":1},{"t":"ku","c":"V"}]}`); ack != 3 {
		t.Fatalf("ack %d", ack)
	}
	h.expect(t, "kdCtrl", "paste", "kdV", "kuV", "caret")

	// The other way around: the fast event waits for the reliable message,
	// without being acknowledged, then doesn't need another copy.
	h.log = nil
	if ack := h.packet(t, `{"p":3,"s":4,"e":[{"t":"ku","c":"Ctrl"},{"t":"text","c":"x","n":2}]}`); ack != 4 {
		t.Fatalf("ack %d", ack)
	}
	h.expect(t, "kuCtrl")
	rel(`{"t":"copy","n":2}`)
	h.expect(t, "kuCtrl", "copy", "textx")
	// Viewers without the fast channel number nothing.
	rel(`{"t":"kd","c":"A"}`)
	h.expect(t, "kuCtrl", "copy", "textx", "kdA")
}

func TestFastInputGapAndClose(t *testing.T) {
	h := newOrderHarness()
	h.packet(t, `{"p":1,"s":1,"e":[{"t":"kd","c":"A"}]}`)
	// The viewer overflowed and dropped events 2 to 9.
	if ack := h.packet(t, `{"p":2,"s":10,"e":[{"t":"kd","c":"B"}]}`); ack != 10 {
		t.Fatalf("ack %d", ack)
	}
	h.packet(t, `{"p":1,"s":2,"e":[{"t":"ku","c":"A"}]}`) // a late copy
	h.expect(t, "kdA", "release", "kdB")
	h.reliable(orderedEvent{Event: input.Event{Type: "paste"}, F: 11})
	h.closeFast()
	h.expect(t, "kdA", "release", "kdB", "release", "paste")

	for _, bad := range []string{`{`, `{}`, `{"s":0,"e":[{"t":"kd"}]}`, `{"s":1,"e":[]}`, `"` + strings.Repeat("x", maxFastPacket) + `"`} {
		if _, err := h.fast([]byte(bad)); err == nil {
			t.Errorf("accepted %.20q", bad)
		}
	}
}
