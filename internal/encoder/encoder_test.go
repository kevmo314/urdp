package encoder

import (
	"bytes"
	"encoding/binary"
	"image"
	"slices"
	"testing"

	"github.com/kevmo314/urdp/internal/capture"
)

// nalTypes splits an Annex B stream and returns its NAL unit types.
func nalTypes(b []byte) []int {
	var out []int
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			out = append(out, int(b[i+3]&0x1f))
			i += 3
		}
	}
	return out
}

func TestEncodeKeyframes(t *testing.T) {
	src := capture.NewTestSource(320, 240)
	enc, err := newX264(320, 240, Options{FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	for i := range 10 {
		f, _, _ := src.Capture(0)
		data, idr, err := enc.Encode(f, int64(i*33), i == 0 || i == 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 {
			t.Fatalf("frame %d: no output; zerolatency should not delay frames", i)
		}
		types := nalTypes(data)
		hasIDR := contains(types, 5)
		if want := i == 0 || i == 5; idr != want || hasIDR != want {
			t.Errorf("frame %d: idr=%v hasIDR=%v nals=%v, want %v", i, idr, hasIDR, types, want)
		}
		if i == 0 && (!contains(types, 7) || !contains(types, 8)) {
			t.Errorf("first frame missing SPS/PPS: %v", types)
		}
	}
}

func TestOddDimensions(t *testing.T) {
	enc, err := newX264(321, 241, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if w, h := enc.Size(); w != 320 || h != 240 {
		t.Fatalf("size = %dx%d, want 320x240", w, h)
	}
	f, _, _ := capture.NewTestSource(321, 241).Capture(0)
	if _, _, err := enc.Encode(f, 0, true); err != nil {
		t.Fatal(err)
	}
}

func contains(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestConvertColors(t *testing.T) {
	enc, err := newX264(64, 64, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	// Top half white, bottom half black, as BGRA.
	f := &capture.Frame{Pix: make([]byte, 64*64*4), Stride: 64 * 4, Width: 64, Height: 64}
	for i := 0; i < 32*64*4; i++ {
		f.Pix[i] = 255
	}
	enc.convert(f)
	y, ys := enc.plane(0)
	u, us := enc.plane(1)
	if y[0] != 235 || y[63*ys] != 16 {
		t.Errorf("luma white=%d black=%d, want 235/16", y[0], y[63*ys])
	}
	if u[0] != 128 || u[31*us] != 128 {
		t.Errorf("chroma white=%d black=%d, want 128", u[0], u[31*int(us)])
	}
}

// Converting only the dirty rectangles must give the same picture as
// converting the whole frame.
func TestDirtyConversion(t *testing.T) {
	const w, h = 64, 48
	frame := func(fill func(x, y int) byte) *capture.Frame {
		f := &capture.Frame{Pix: make([]byte, w*h*4), Stride: w * 4, Width: w, Height: h}
		for y := range h {
			for x := range w {
				v := fill(x, y)
				copy(f.Pix[(y*w+x)*4:], []byte{v, v / 2, 255 - v, 255})
			}
		}
		return f
	}
	before := frame(func(x, y int) byte { return byte(x * 4) })
	after := frame(func(x, y int) byte {
		if x >= 13 && x < 29 && y >= 7 && y < 20 { // odd-aligned change
			return 200
		}
		return byte(x * 4)
	})
	after.Dirty = []image.Rectangle{image.Rect(13, 7, 29, 20)}

	partial, _ := newX264(w, h, Options{})
	defer partial.Close()
	partial.Encode(before, 0, true)
	partial.Encode(after, 33, false)

	full, _ := newX264(w, h, Options{})
	defer full.Close()
	after.Dirty = nil
	full.Encode(after, 0, true)

	for i := range 3 {
		a, _ := partial.plane(i)
		b, _ := full.plane(i)
		if !bytes.Equal(a, b) {
			t.Fatalf("plane %d differs between dirty and full conversion", i)
		}
	}
}

// NV12 must match the I420 conversion: same luma, chroma interleaved.
func TestNV12MatchesI420(t *testing.T) {
	src := capture.NewTestSource(64, 48)
	f, _, _ := src.Capture(0)
	x, err := newX264(64, 48, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	x.convert(f)
	n := NewNV12(64, 48)
	n.Convert(f)
	y, ys := x.plane(0)
	u, us := x.plane(1)
	v, vs := x.plane(2)
	for j := 0; j < 48; j++ {
		if !bytes.Equal(y[j*ys:j*ys+64], n.Y[j*n.YStride:j*n.YStride+64]) {
			t.Fatalf("luma row %d differs", j)
		}
	}
	for j := 0; j < 24; j++ {
		for i := 0; i < 32; i++ {
			if n.UV[j*n.UVStride+2*i] != u[j*us+i] || n.UV[j*n.UVStride+2*i+1] != v[j*vs+i] {
				t.Fatalf("chroma (%d,%d) differs", i, j)
			}
		}
	}
}

func TestBackendSelection(t *testing.T) {
	if cs := Codecs(Options{}); !slices.Contains(cs, H264) {
		t.Fatalf("codecs %v lack H264", cs)
	}
	e, err := New(H264, 320, 240, Options{Backend: "software"})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.Codec() != H264 {
		t.Errorf("codec %s", e.Codec())
	}
	if _, err := New(H264, 320, 240, Options{Backend: "nonexistent"}); err == nil {
		t.Error("expected an error for an unknown backend")
	}
}

func TestAutomaticHardwareSelection(t *testing.T) {
	for _, codec := range []Codec{H264, H265, AV1, VP8, VP9} {
		software := false
		for _, b := range Backends(codec) {
			if !b.Hardware {
				software = true
				continue
			}
			if software || !allowed(b, "") || !allowed(b, "hardware") || allowed(b, "software") {
				t.Errorf("%s must be available automatically before software", b.Name)
			}
		}
	}
}

func TestAutomaticFallback(t *testing.T) {
	const codec Codec = "test-auto"
	mu.Lock()
	original, cache := backends, broken
	backends, broken = nil, map[string]bool{}
	mu.Unlock()
	defer func() { mu.Lock(); backends, broken = original, cache; mu.Unlock() }()
	var tried []string
	for _, name := range []string{"cpu", "gpu1", "gpu2"} {
		Register(Backend{Name: name, Codec: codec, Hardware: name != "cpu", New: func(w, h int, o Options) (Encoder, error) {
			tried = append(tried, name)
			if name != "cpu" {
				return nil, ErrHardwareBusy
			}
			return newX264(w, h, o)
		}})
	}
	enc, err := New(codec, 320, 240, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if !slices.Equal(tried, []string{"gpu1", "gpu2", "cpu"}) {
		t.Fatalf("unexpected order %v", tried)
	}
}

func TestTenBitGradient(t *testing.T) {
	for _, w := range []int{256, 1024} {
		f := &capture.Frame{Width: w, Height: 4, Stride: 4 * w, Pix: make([]byte, 16*w), XR30: w == 1024}
		for i := range w * 4 {
			v := uint32(i % w)
			if f.XR30 {
				v *= 0x100401
			} else {
				v *= 0x010101
			}
			binary.LittleEndian.PutUint32(f.Pix[i*4:], v)
		}
		planar := newPlanar(w, 4, true)
		defer planar.Free()
		packed := newBiPlanar(w, 4, true)
		planar.Convert(f)
		packed.Convert(f)
		levels := map[uint16]bool{}
		for i := range w {
			y := binary.NativeEndian.Uint16(planar.Y[i*2:])
			if y < 64 || y > 940 || binary.NativeEndian.Uint16(packed.Y[i*2:]) != y<<6 {
				t.Fatalf("invalid Y at %d: %d", i, y)
			}
			levels[y] = true
		}
		if len(levels) != min(w, 877) {
			t.Fatalf("%d inputs produced %d levels", w, len(levels))
		}
		// Replace one chroma block with red and exercise odd damage alignment.
		for _, i := range []int{2*w + 2, 2*w + 3, 3*w + 2, 3*w + 3} {
			v := uint32(0xff0000)
			if f.XR30 {
				v = 0x3ff00000
			}
			binary.LittleEndian.PutUint32(f.Pix[4*i:], v)
		}
		f.Dirty = []image.Rectangle{image.Rect(3, 3, 4, 4)}
		planar.Convert(f)
		packed.Convert(f)
		for i, p := range [][]byte{planar.U, planar.V} {
			got := binary.NativeEndian.Uint16(p[planar.CStride+2:])
			if got != []uint16{409, 960}[i] || binary.NativeEndian.Uint16(packed.UV[packed.UVStride+4+i*2:]) != got<<6 {
				t.Errorf("chroma %d = %d", i, got)
			}
		}
	}
}
