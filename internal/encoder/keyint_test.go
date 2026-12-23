package encoder

import (
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
)

// With no interval set, keyframes come only when asked for, well past the
// 250-frame default of x264 and the 8-bit H.264 frame_num.
func TestNoPeriodicKeyframes(t *testing.T) {
	for _, c := range []Codec{H264, VP8, VP9, AV1} {
		for _, b := range Backends(c) {
			if b.Hardware {
				continue
			}
			t.Run(b.Name, func(t *testing.T) {
				t.Parallel()
				e, err := b.New(160, 96, Options{FPS: 60})
				if err != nil {
					t.Fatal(err)
				}
				defer e.Close()
				src := capture.NewTestSource(160, 96)
				for i := range 700 {
					f, _, _ := src.Capture(time.Second)
					want := i == 0 || i == 650
					if _, key, err := e.Encode(f, int64(i)*16, i == 650); err != nil {
						t.Fatal(err)
					} else if key != want {
						t.Fatalf("frame %d: keyframe=%v, want %v", i, key, want)
					}
				}
			})
		}
	}
}
