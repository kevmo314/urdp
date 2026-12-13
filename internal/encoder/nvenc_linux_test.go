//go:build libav

package encoder

import (
	"os"
	"testing"

	"github.com/kevmo314/urdp/internal/capture"
)

// Opt in on a host with a working NVIDIA driver. An explicit backend
// prevents this check from silently exercising a software encoder.
func TestLinuxNVENC(t *testing.T) {
	if os.Getenv("URDP_TEST_NVENC") != "1" {
		t.Skip("set URDP_TEST_NVENC=1 to test the NVIDIA encoder")
	}
	const w, h = 1920, 1080
	enc, err := New(H264, w, h, Options{Backend: "libav-h264_nvenc", FPS: 60, BitrateKbps: 20000})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	src := capture.NewTestSource(w, h)
	for i := range 60 {
		frame, _, err := src.Capture(0)
		if err != nil {
			t.Fatal(err)
		}
		data, key, err := enc.Encode(frame, int64(i*1000/60), i == 0)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if len(data) == 0 || (i == 0 && !key) {
			t.Fatalf("frame %d: %d bytes, key=%v", i, len(data), key)
		}
	}
}
