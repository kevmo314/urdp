//go:build libav

package encoder

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
)

// Opt in on an active desktop. Retain only timings, never the video.
func TestWindowsPresentPacing(t *testing.T) {
	backend := os.Getenv("URDP_TEST_WINDOWS_PACING")
	if backend == "" {
		t.Skip("set URDP_TEST_WINDOWS_PACING to a hardware backend")
	}
	src, err := capture.Open(os.Getenv("URDP_TEST_SOURCE"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	gs := src.(interface {
		GPUDevice() any
		SetGPUOutput(bool) error
	})
	r := src.Bounds()
	codec := H264
	if strings.Contains(backend, "hevc") {
		codec = H265
	}
	enc, err := New(codec, r.Dx(), r.Dy(), Options{Backend: backend, FPS: 60, BitrateKbps: 20000, GPUDevice: gs.GPUDevice()})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if g, ok := enc.(interface{ AcceptsGPUFrames() bool }); !ok || !g.AcceptsGPUFrames() {
		t.Fatal("unexpected CPU fallback")
	}
	if err := gs.SetGPUOutput(true); err != nil {
		t.Fatal(err)
	}
	const interval = time.Second / 60
	paced := false
	if s, ok := src.(interface{ SetFrameInterval(time.Duration) bool }); ok {
		paced = s.SetFrameInterval(interval)
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	var age, encode, total []time.Duration
	start := time.Now()
	count := 0
	for time.Since(start) < 4*time.Second {
		<-timer.C
		a := time.Now()
		f, changed, err := src.Capture(interval)
		b := time.Now()
		if err != nil {
			t.Fatal(err)
		}
		if !changed || f.GPU == nil {
			timer.Reset(0)
			continue
		}
		if paced {
			timer.Reset(0)
		} else {
			grabbed := a
			if g := b.Add(-interval / 4); g.After(grabbed) {
				grabbed = g
			}
			timer.Reset(interval - time.Since(grabbed))
		}
		data, _, err := enc.Encode(f, b.Sub(start).Milliseconds(), count == 0)
		end := time.Now()
		if err != nil || len(data) == 0 {
			t.Fatalf("encode: %d bytes err=%v", len(data), err)
		}
		count++
		if count <= 5 || f.Time.IsZero() {
			continue
		}
		age = append(age, b.Sub(f.Time))
		encode = append(encode, end.Sub(b))
		total = append(total, end.Sub(f.Time))
	}
	t.Logf("%v, source paced %v, %d frames in %v", r, paced, count, time.Since(start))
	if len(total) == 0 {
		t.Skip("no timestamped motion")
	}
	for name, values := range map[string][]time.Duration{"capture age": age, "encode": encode, "present to packet": total} {
		slices.Sort(values)
		t.Logf("%s median %v p95 %v", name, values[len(values)/2], values[len(values)*95/100])
	}
}
