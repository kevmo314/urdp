package encoder

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"github.com/kevmo314/urdp/internal/capture"
)

// stripStartCodes makes every start code three bytes; x264 only shortens them
// when it assembles a whole frame.
func stripStartCodes(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte{0, 0, 0, 1}, []byte{0, 0, 1})
}

// motionFrame fills a frame with content that moves every index: a
// photographic-ish texture at full motion, or a small box on a flat screen.
func motionFrame(w, h, i int, full bool) *capture.Frame {
	f := &capture.Frame{Pix: make([]byte, w*h*4), Stride: w * 4, Width: w, Height: h}
	r := rand.New(rand.NewPCG(1, uint64(i)))
	for y := 0; y < h; y++ {
		row := f.Pix[y*w*4 : (y+1)*w*4]
		for x := 0; x < w; x++ {
			v := byte((x ^ y) >> 3)
			if full {
				v = byte((x+i*7)*(y+i*3)>>6) + byte(r.Uint32()&15)
			} else if x >= 100+i && x < 164+i && y >= 100 && y < 132 {
				v = byte(x * y)
			}
			row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = v, v/2+40, 255-v, 255
		}
	}
	return f
}

// Sliced output must be the same stream as whole-frame output, in order and
// with exactly one final part. The bitrate is high enough never to bind: when
// it does, x264's slice threads read each other's size estimates as they run,
// and even two whole-frame encoders differ.
func TestX264SlicesMatchWholeFrames(t *testing.T) {
	for _, size := range [][2]int{{64, 48}, {322, 242}, {1280, 720}} {
		whole, err := openX264(size[0], size[1], Options{FPS: 60, BitrateKbps: 500000}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer whole.Close()
		sliced, err := openX264(size[0], size[1], Options{FPS: 60, BitrateKbps: 500000}, true)
		if err != nil {
			t.Fatal(err)
		}
		defer sliced.Close()
		for i := range 40 {
			f := motionFrame(size[0], size[1], i, i%3 != 0)
			key := i == 0 || i == 17
			if i == 25 {
				if whole.SetBitrate(400000) != nil || sliced.SetBitrate(400000) != nil {
					t.Fatal("set bitrate")
				}
			}
			want, wantKey, err := whole.Encode(f, int64(i*17), key)
			if err != nil {
				t.Fatal(err)
			}
			var got []byte
			lasts, parts := 0, 0
			gotKey, err := sliced.EncodeSlices(f, int64(i*17), key, func(b []byte, last bool) {
				if lasts > 0 {
					t.Errorf("frame %d: data after the last slice", i)
				}
				if last {
					lasts++
				}
				parts++
				got = append(got, b...)
			})
			if err != nil {
				t.Fatal(err)
			}
			if lasts != 1 || gotKey != wantKey || gotKey != key {
				t.Fatalf("frame %d: %d final parts, key %v/%v", i, lasts, gotKey, wantKey)
			}
			if parts != len(nalTypes(got)) {
				t.Fatalf("frame %d: %d parts for %v", i, parts, nalTypes(got))
			}
			if !bytes.Equal(stripStartCodes(got), stripStartCodes(want)) {
				t.Fatalf("%v frame %d: sliced stream differs (%d vs %d bytes)", size, i, len(got), len(want))
			}
		}
	}
}

// With the rate cap binding, check the stream itself: headers first, slices
// in order and one final part per frame.
func TestX264SlicesRateLimited(t *testing.T) {
	const w, h = 640, 480
	e, err := newX264(w, h, Options{FPS: 60, BitrateKbps: 2000})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for i := range 120 {
		if i == 60 {
			if err := e.SetBitrate(800); err != nil {
				t.Fatal(err)
			}
		}
		next, lasts := -1, 0
		_, err := e.EncodeSlices(motionFrame(w, h, i, i%4 != 0), int64(i*17), i%50 == 0, func(b []byte, last bool) {
			b = stripStartCodes(b)
			if typ := b[3] & 0x1f; typ == 1 || typ == 5 {
				mb := firstMB(b[4:])
				if mb <= next || (next < 0 && mb != 0) {
					t.Errorf("frame %d: slice at macroblock %d after %d", i, mb, next)
				}
				next = mb
			} else if next >= 0 {
				t.Errorf("frame %d: NAL type %d after a slice", i, typ)
			}
			if last {
				lasts++
			}
		})
		if err != nil || lasts != 1 {
			t.Fatalf("frame %d: %v, %d final parts", i, err, lasts)
		}
	}
}

// A panic in emit must not leave x264 encoding into memory that the caller's
// deferred Close then frees.
func TestX264SlicesEmitPanic(t *testing.T) {
	for range 20 {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("panic was swallowed")
				}
			}()
			e, err := newX264(1280, 720, Options{FPS: 60})
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			e.EncodeSlices(motionFrame(1280, 720, 1, true), 0, true, func([]byte, bool) { panic("emit") })
		}()
	}
}

// firstMB reads first_mb_in_slice, the exp-Golomb code opening a slice header.
func firstMB(b []byte) int {
	bit := func(i int) int { return int(b[i/8]>>(7-i%8)) & 1 }
	zeros := 0
	for bit(zeros) == 0 {
		zeros++
	}
	v := 0
	for i := range zeros + 1 {
		v = v<<1 | bit(zeros+i)
	}
	return v - 1
}
