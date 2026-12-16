//go:build (libav && nvgl) || vadri3

package encoder

import (
	"os"
	"testing"

	"github.com/kevmo314/urdp/internal/capture"
)

// Use a dedicated Xorg display. Exercise the pipeline's initial CPU frame,
// GPU handoff and recovery even when the desktop has stopped changing.
func TestX11GPU(t *testing.T) {
	backend := os.Getenv("URDP_TEST_X11_GPU")
	if backend == "" {
		t.Skip("set URDP_TEST_X11_GPU to the requested H.264 backend")
	}
	// An explicit window ID or displayN exercises the same GPU handoff
	// with a redirected window or a monitor crop.
	src, err := capture.Open(os.Getenv("URDP_TEST_X11_SOURCE"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	gs := src.(interface {
		GPUDevice() any
		SetGPUOutput(bool) error
	})
	f, _, err := src.Capture(0)
	if err != nil {
		t.Fatal(err)
	}
	device := gs.GPUDevice()
	opts := Options{Backend: backend, FPS: 60, BitrateKbps: 20000, GPUDevice: device}
	enc, err := New(H264, f.Width, f.Height, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	g, ok := enc.(interface{ AcceptsGPUFrames() bool })
	if !ok || !g.AcceptsGPUFrames() {
		t.Fatal("unexpected CPU fallback")
	}
	if err := gs.SetGPUOutput(true); err != nil {
		t.Fatal(err)
	}
	check := func(i int, gpu bool) {
		t.Helper()
		if (f.GPU != nil) != gpu || (f.Pix == nil) != gpu {
			t.Fatalf("unexpected capture format on frame %d", i)
		}
		data, key, err := enc.Encode(f, int64(i*17), i == 0)
		if err != nil || len(data) == 0 || (i == 0 && !key) {
			t.Fatalf("frame %d: bytes=%d key=%v err=%v", i, len(data), key, err)
		}
	}
	check(0, false)
	for i := 1; i <= 4; i++ {
		f, _, err = src.Capture(0)
		if err != nil {
			t.Fatal(err)
		}
		check(i, true)
		if backend == "nvenc-slices" && i == 2 {
			if err := enc.SetBitrate(16000); err != nil {
				t.Fatal(err)
			}
		}
	}
	if backend == "nvenc-slices" {
		sliced, ok := enc.(interface {
			EncodeSlices(*capture.Frame, int64, bool, func([]byte, bool)) (bool, error)
		})
		if !ok {
			t.Fatal("sliced encoding unavailable")
		}
		for i := 5; i < 205; i++ {
			f, _, err = src.Capture(0)
			if err != nil {
				t.Fatal(err)
			}
			done := false
			key, err := sliced.EncodeSlices(f, int64(i*17), i == 5, func(part []byte, last bool) {
				if done || len(part) < 4 || part[0] != 0 || part[1] != 0 || (part[2] != 1 && (part[2] != 0 || part[3] != 1)) {
					t.Fatalf("frame %d: invalid slice boundary", i)
				}
				done = last
			})
			if err != nil || !done || (i == 5 && !key) {
				t.Fatalf("frame %d: done=%v key=%v err=%v", i, done, key, err)
			}
		}
	}
	device.(capture.X11Desktop).Disable()
	if gs.GPUDevice() != nil {
		t.Fatal("failed device still offered")
	}
	f, changed, err := src.Capture(0)
	if err != nil || !changed || f.Dirty != nil {
		t.Fatalf("expected a full refresh: changed=%v err=%v", changed, err)
	}
	check(205, false)
}
