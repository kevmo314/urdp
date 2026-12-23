package encoder

import (
	"math/rand/v2"
	"testing"

	"github.com/kevmo314/urdp/internal/capture"
)

// Resizing x264's rate buffer mid-stream must not cost a keyframe, must
// survive a bitrate change, and must bound how big a scene change gets.
func TestSetBufferMs(t *testing.T) {
	const w, h, fps, kbps = 640, 368, 60, 2000
	open := func() *x264Encoder {
		e, err := newX264(w, h, Options{FPS: fps, BitrateKbps: kbps, KeyintSeconds: 3600})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	defer func() { e.Close() }()
	f := &capture.Frame{Pix: make([]byte, w*h*4), Stride: w * 4, Width: w, Height: h}
	rng := rand.New(rand.NewPCG(1, 2))
	pts := int64(0)
	// peak encodes scenes of blocky noise and returns the biggest frame. The
	// first follows a change of buffer directly, so it counts too.
	peak := func() (peak int) {
		for range 6 {
			for y := range h {
				for x := range w {
					p := f.Pix[y*f.Stride+x*4:]
					if x%4 != 0 {
						copy(p[:4], f.Pix[y*f.Stride+(x-1)*4:])
					} else if y%4 != 0 {
						copy(p[:4], f.Pix[(y-1)*f.Stride+x*4:])
					} else {
						v := byte(rng.Uint32())
						p[0], p[1], p[2], p[3] = v, v, v, 255
					}
				}
			}
			for range 15 {
				data, key, err := e.Encode(f, pts*1000/fps, false)
				if err != nil {
					t.Fatal(err)
				}
				if key && pts > 0 {
					t.Fatalf("frame %d is a keyframe", pts)
				}
				pts++
				peak = max(peak, len(data))
			}
		}
		return peak
	}
	set := func(ms int) {
		if err := e.SetBufferMs(ms); err != nil {
			t.Fatal(err)
		}
	}
	limit := func(kbps, ms int) int { return kbps * ms / 8 * 11 / 10 }
	normal := peak()
	set(40)
	small := peak()
	if err := e.SetBitrate(kbps / 2); err != nil {
		t.Fatal(err)
	}
	half := peak()
	if err := e.SetBitrate(kbps); err != nil {
		t.Fatal(err)
	}
	set(100)
	restored := peak()
	t.Logf("largest frame: %d bytes at 100ms, %d at 40ms, %d at half the rate, %d restored", normal, small, half, restored)
	if small > limit(kbps, 40) || half > limit(kbps/2, 40) {
		t.Error("burst exceeds the smaller buffer")
	}
	if normal < limit(kbps, 40) || restored < limit(kbps, 40) {
		t.Error("full buffer isn't used")
	}

	// A reopened encoder resized before its first frame, a keyframe.
	first := func(ms int) int {
		e.Close()
		e, pts = open(), 0
		set(ms)
		return peak()
	}
	big, reopened := first(100), first(25)
	t.Logf("reopened: %d bytes at 100ms, %d at 25ms", big, reopened)
	if reopened > limit(kbps, 25) || big < limit(kbps, 25) {
		t.Error("reopened encoder ignores its buffer")
	}
}
