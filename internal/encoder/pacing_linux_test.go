//go:build (libav && nvgl) || vadri3

package encoder

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
)

// URDP_TEST_PRESENT is separate from URDP_TEST_X11_GPU because this test
// draws on the root window. Only enable it on a disposable Xorg display.
func TestX11PresentPacing(t *testing.T) {
	backend := os.Getenv("URDP_TEST_PRESENT")
	if backend == "" {
		t.Skip("requires a dedicated Xorg display and H.264 GPU backend")
	}
	exe := t.TempDir() + "/xpresent"
	if out, err := exec.Command("cc", "testdata/xpresent.c", "-o", exe, "-lXpresent", "-lX11").CombinedOutput(); err != nil {
		t.Fatalf("build XPresent producer: %v: %s", err, out)
	}
	src, err := capture.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	gs := src.(interface {
		GPUDevice() any
		SetGPUOutput(bool) error
		SetFrameInterval(time.Duration) bool
	})
	const interval = time.Second / 60
	if !gs.SetFrameInterval(interval) {
		t.Fatal("no X11 event pacing")
	}
	r := src.Bounds()
	enc, err := New(H264, r.Dx(), r.Dy(), Options{Backend: backend, FPS: 60, BitrateKbps: 20000, GPUDevice: gs.GPUDevice()})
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
	// Warm up without including context initialization in the measurement.
	f, _, err := src.Capture(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := enc.Encode(f, 0, true); err != nil {
		t.Fatal(err)
	}
	epoch := time.Now()
	for _, hz := range []int{60, 120} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, exe)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		const duration = 3 * time.Second
		go func() {
			defer in.Close()
			tick := time.NewTicker(time.Second / time.Duration(hz))
			defer tick.Stop()
			for range 3 * hz {
				<-tick.C
				if _, err := in.Write([]byte{1}); err != nil {
					return
				}
			}
		}()
		var times []time.Duration
		for time.Since(start) < duration+3*interval {
			f, changed, err := src.Capture(interval)
			if err != nil {
				t.Fatal(err)
			}
			if !changed {
				continue
			}
			data, _, err := enc.Encode(f, time.Since(epoch).Milliseconds(), false)
			if err != nil || len(data) == 0 {
				t.Fatalf("encode: bytes=%d err=%v", len(data), err)
			}
			if !f.Time.IsZero() {
				times = append(times, time.Since(f.Time))
			}
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		if len(times) < 60 || len(times) > int((duration+3*interval)/interval)+2 {
			t.Fatalf("unexpected frame count %d at %d Hz", len(times), hz)
		}
		slices.Sort(times)
		t.Logf("%d Hz producer, 60 fps cap: %d frames, present to packet p50 %v p95 %v", hz, len(times), times[len(times)/2], times[len(times)*95/100])
	}
}
