//go:build libav && nvgl

package encoder

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
)

// Run against a window presenting continuously. Compare the same window
// with and without the layer, setting URDP_TEST_VK_LAYER=1 for the former. Optionally save HEVC for decoding,
// or set URDP_TEST_TEN_BIT=1 for Main 10.
func TestVulkanHEVC(t *testing.T) {
	window := os.Getenv("URDP_TEST_VK_WINDOW")
	if window == "" {
		t.Skip("set URDP_TEST_VK_WINDOW")
	}
	src, err := capture.Open(window)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	gs := src.(interface {
		GPUDevice() any
		SetGPUOutput(bool) error
		SetFrameInterval(time.Duration) bool
	})
	r := src.Bounds()
	enc, err := New(H265, r.Dx(), r.Dy(), Options{Backend: "libav-hevc_nvenc", FPS: 60, BitrateKbps: 20000, GPUDevice: gs.GPUDevice(),
		TenBit: os.Getenv("URDP_TEST_TEN_BIT") != ""})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if !enc.(interface{ AcceptsGPUFrames() bool }).AcceptsGPUFrames() {
		t.Fatal("unexpected CPU fallback")
	}
	if err := gs.SetGPUOutput(true); err != nil {
		t.Fatal(err)
	}
	const interval = time.Second / 60
	gs.SetFrameInterval(interval)
	var out *os.File
	if path := os.Getenv("URDP_TEST_HEVC_OUTPUT"); path != "" {
		out, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
	}
	var copies, encodes, totals, ready, gaps []time.Duration
	start := time.Now()
	var last time.Time
	for n := 0; n < 180; {
		if time.Since(start) > 12*time.Second {
			t.Fatal("too few frames", n)
		}
		f, changed, err := src.Capture(interval)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			continue
		}
		vk, ok := f.GPU.(capture.VulkanBuffer)
		if os.Getenv("URDP_TEST_VK_LAYER") != "" && !ok {
			if n > 0 || time.Since(start) > time.Second {
				t.Fatal("unexpected X11 fallback")
			}
			continue
		}
		before := time.Now()
		data, _, err := enc.Encode(f, time.Since(start).Milliseconds(), n == 0)
		end := time.Now()
		if err != nil || len(data) == 0 {
			t.Fatalf("encode %v bytes=%d", err, len(data))
		}
		if n >= 10 {
			encodes = append(encodes, end.Sub(before))
			gaps = append(gaps, end.Sub(last))
			if ok {
				copies = append(copies, f.Time.Sub(vk.Submitted))
				totals = append(totals, end.Sub(vk.Submitted))
				ready = append(ready, end.Sub(f.Time))
			}
		}
		last = end
		if out != nil {
			if _, err = out.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		n++
	}
	for label, values := range map[string][]time.Duration{"submit-to-ready": copies, "encoder": encodes, "submit-to-bitstream": totals, "ready-to-bitstream": ready, "packet-gap": gaps} {
		if len(values) > 0 {
			slices.Sort(values)
			t.Log(label, "median", values[len(values)/2], "p95", values[len(values)*95/100])
		}
	}
	t.Log("fps", 180/time.Since(start).Seconds())
}
