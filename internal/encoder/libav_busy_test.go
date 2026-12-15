//go:build libav

package encoder

import (
	"errors"
	"testing"
)

// Switching codecs can start the next pipeline before the old one closes.
// Exercise the real session guard without requiring hardware or a driver.
func TestBusySessionDoesNotDisableBackend(t *testing.T) {
	const name = "test-busy-hevc"
	mu.Lock()
	n := len(backends)
	mu.Unlock()
	defer func() {
		mu.Lock()
		backends = backends[:n]
		delete(broken, name+"@1920x1200")
		mu.Unlock()
	}()
	retried := errors.New("reached backend again")
	calls := 0
	Register(Backend{Name: name, Codec: H265, Hardware: true, New: func(w, h int, o Options) (Encoder, error) {
		calls++
		if calls == 1 {
			hwSession.Lock()
			hwBusy = true
			hwSession.Unlock()
			defer func() {
				hwSession.Lock()
				hwBusy = false
				hwSession.Unlock()
			}()
			return newLibav(name, H265, nil, w, h, o)
		}
		return nil, retried
	}})
	opts := Options{Backend: name}
	if _, err := New(H265, 1920, 1200, opts); err == nil {
		t.Fatal("expected first open to fail while busy")
	}
	if _, err := New(H265, 1920, 1200, opts); !errors.Is(err, retried) {
		t.Fatalf("backend not retried after session closed: %v", err)
	}
}
