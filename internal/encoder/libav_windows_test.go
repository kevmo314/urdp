//go:build libav

package encoder

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder/d3dtest"
)

// bars draws four vertical bars: red, green, blue, white (BGRA).
func bars(w, h int) []byte {
	colors := [4][4]byte{{0, 0, 255, 255}, {0, 255, 0, 255}, {255, 0, 0, 255}, {255, 255, 255, 255}}
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			copy(pix[(y*w+x)*4:], colors[x*4/w][:])
		}
	}
	return pix
}

// TestLibavD3D11 encodes a texture on the GPU with the first available
// hardware encoder (or URDP_TEST_ENCODER), checks it is taken without a
// CPU copy and that every frame comes straight back, and writes the stream
// to URDP_TEST_DUMP for checking the colors with a decoder.
func TestLibavD3D11(t *testing.T) {
	name := os.Getenv("URDP_TEST_ENCODER")
	if name == "" {
		t.Skip("set URDP_TEST_ENCODER (e.g. h264_amf); this uses the GPU's hardware encoder")
	}
	const w, h = 1920, 1080
	pix := bars(w, h)
	tex, err := d3dtest.New(w, h, pix)
	if err != nil {
		t.Skip(err)
	}
	defer tex.Close()
	var codec Codec
	var opts []string
	for _, e := range libavEncoders {
		if e.name == name {
			codec, opts = e.codec, e.opts
		}
	}
	for _, mode := range []string{"gpu", "cpu"} {
		t.Run(mode, func(t *testing.T) {
			o := Options{FPS: 60, BitrateKbps: 8000}
			if mode == "gpu" {
				o.GPUDevice = capture.D3D11Device(tex.Device)
			}
			enc, err := newLibav(name, codec, opts, w, h, o)
			if err != nil {
				t.Fatal(err)
			}
			defer enc.Close()
			if got := enc.(*libavEncoder).AcceptsGPUFrames(); got != (mode == "gpu") {
				t.Fatalf("AcceptsGPUFrames = %v", got)
			}
			var out *os.File
			if dump := os.Getenv("URDP_TEST_DUMP"); dump != "" {
				out, _ = os.Create(dump + "." + mode)
				defer out.Close()
			}
			var times []time.Duration
			for i := 0; i < 120; i++ {
				f := &capture.Frame{Width: w, Height: h}
				if mode == "gpu" {
					f.GPU = capture.D3D11Texture{Device: tex.Device, Texture: tex.Texture}
				} else {
					f.Pix, f.Stride = pix, w*4
				}
				t0 := time.Now()
				data, key, err := enc.Encode(f, int64(i*16), i%60 == 0)
				times = append(times, time.Since(t0))
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if len(data) == 0 {
					t.Fatalf("frame %d: no output", i)
				}
				if i%60 == 0 && !key {
					t.Errorf("frame %d: keyframe requested, got none", i)
				}
				if out != nil {
					out.Write(data)
				}
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			t.Logf("%s %s: encode p50 %v p95 %v max %v", name, mode, times[len(times)/2], times[len(times)*95/100], times[len(times)-1])
		})
	}
}

// moving draws frame n: gray levels that change with the row (16-row
// bands) and column, shifting every frame, so swapped or misplaced rows and
// blocks show up when decoded.
func moving(w, h, n int) []byte {
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := byte(32 + ((y/16)*37+(x/64)*11+n*13)%192)
			o := (y*w + x) * 4
			pix[o], pix[o+1], pix[o+2], pix[o+3] = v, v, v, 255
		}
	}
	return pix
}

// TestLibavD3D11Moving updates one texture in place every frame, as the
// capture does, and dumps the stream (URDP_TEST_DUMP) so each decoded frame
// can be checked against moving(n).
func TestLibavD3D11Moving(t *testing.T) {
	name := os.Getenv("URDP_TEST_ENCODER")
	if name == "" {
		t.Skip("set URDP_TEST_ENCODER")
	}
	w, h := 1920, 1080
	if s := os.Getenv("URDP_TEST_SIZE"); s != "" {
		fmt.Sscanf(s, "%dx%d", &w, &h)
	}
	// URDP_TEST_MIP encodes from that mip level (capture's scaling).
	mip := 0
	fmt.Sscan(os.Getenv("URDP_TEST_MIP"), &mip)
	tex, err := d3dtest.NewMips(w, h, mip+1, moving(w, h, 0))
	if err != nil {
		t.Skip(err)
	}
	defer tex.Close()
	var codec Codec
	var opts []string
	for _, e := range libavEncoders {
		if e.name == name {
			codec, opts = e.codec, e.opts
		}
	}
	frames := make([][]byte, 60)
	for i := range frames {
		frames[i] = moving(w, h, i)
	}
	for _, mode := range []string{"gpu", "cpu"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "cpu" && mip > 0 {
				t.Skip("mip levels are GPU-only")
			}
			o := Options{FPS: 60, BitrateKbps: 50000}
			if mode == "gpu" {
				o.GPUDevice = capture.D3D11Device(tex.Device)
			}
			enc, err := newLibav(name, codec, opts, w>>mip, h>>mip, o)
			if err != nil {
				t.Fatal(err)
			}
			defer enc.Close()
			var out *os.File
			if dump := os.Getenv("URDP_TEST_DUMP"); dump != "" {
				out, _ = os.Create(dump + ".moving." + mode)
				defer out.Close()
			}
			for i, pix := range frames {
				f := &capture.Frame{Width: w, Height: h}
				if mode == "gpu" {
					tex.Update(w, pix)
					f.Width, f.Height = w>>mip, h>>mip
					f.GPU = capture.D3D11Texture{Device: tex.Device, Texture: tex.Texture, Mip: mip}
				} else {
					f.Pix, f.Stride = pix, w*4
				}
				data, _, err := enc.Encode(f, int64(i*16), i == 0)
				if err != nil || len(data) == 0 {
					t.Fatalf("frame %d: %v (%d bytes)", i, err, len(data))
				}
				if out != nil {
					out.Write(data)
				}
			}
		})
	}
}

// TestAMFBitrate changes the rate on one running hardware encoder. Checking
// AVCodecContext fields alone misses drivers still using the opening rate.
func TestAMFBitrate(t *testing.T) {
	name := os.Getenv("URDP_TEST_ENCODER")
	if name != "hevc_amf" && name != "h264_amf" && name != "av1_amf" {
		t.Skip("set URDP_TEST_ENCODER to an AMF encoder")
	}
	t.Run("single", func(t *testing.T) { testAMFBitrate(t, name, false) })
	t.Run("temporal", func(t *testing.T) { testAMFBitrate(t, name, true) })
}

func testAMFBitrate(t *testing.T, name string, layered bool) {
	const w, h = 960, 600
	initial := 500
	// AVC saturates around 900 kbps at maximum quantization on this pattern.
	if name == "h264_amf" {
		initial = 1000
	}
	var enc Encoder
	for _, e := range libavEncoders {
		if e.name == name {
			var err error
			enc, err = newLibav(name, e.codec, e.opts, w, h, Options{FPS: 60, BitrateKbps: initial, TemporalLayers: layered})
			if err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if enc == nil {
		t.Fatal("AMF encoder unavailable")
	}
	defer enc.Close()
	pix := make([]byte, w*h*4)
	f := &capture.Frame{Width: w, Height: h, Pix: pix, Stride: w * 4}
	for phase, k := range []int{initial, 4000, 1000} {
		// Measure the opening configuration before any live rate updates.
		if phase > 0 {
			if err := enc.SetBitrate(k); err != nil {
				t.Fatal(err)
			}
		}
		total, enhancement := 0, 0
		for i := range 120 {
			// Repeat the same motion at each rate and allow one second to settle.
			for j := 0; j < len(pix); j += 4 {
				x, y := (j/4)%w, j/4/w
				pix[j], pix[j+1], pix[j+2] = byte(x*y+i), byte((x+i*7)/4), byte((y+i*5)/4)
			}
			data, _, err := enc.Encode(f, int64((phase*120+i)*1000/60), i == 0)
			if err != nil {
				t.Fatal(err)
			}
			if i >= 60 {
				total += len(data)
				if enc.(*libavEncoder).Disposable() {
					enhancement += len(data)
				}
			}
		}
		if layered && (enhancement == 0 || enhancement == total) {
			t.Fatal("expected both temporal layers")
		}
		got := total * 8 / 1000
		t.Logf("requested %d kbps, got %d kbps", k, got)
		if got < k/2 || got > k*3/2 {
			t.Errorf("AMF output %d kbps did not track %d kbps", got, k)
		}
	}
}

// Set URDP_TEST_ENCODER=amf to exercise all three AMF codecs on D3D11.
// URDP_TEST_DUMP saves the full and base-only streams for decoder checks.
func TestAMFTemporal(t *testing.T) {
	if os.Getenv("URDP_TEST_ENCODER") != "amf" {
		t.Skip("requires an AMD GPU with temporal layers")
	}
	const w, h = 1280, 720
	tex, err := d3dtest.New(w, h, moving(w, h, 0))
	if err != nil {
		t.Fatal(err)
	}
	defer tex.Close()
	for _, cfg := range libavEncoders {
		if cfg.name != "h264_amf" && cfg.name != "hevc_amf" && cfg.name != "av1_amf" {
			continue
		}
		t.Run(cfg.name, func(t *testing.T) {
			o := Options{TemporalLayers: true, FPS: 60, BitrateKbps: 6000, KeyintSeconds: 30, GPUDevice: capture.D3D11Device(tex.Device)}
			enc, err := newLibav(cfg.name, cfg.codec, cfg.opts, w, h, o)
			if err != nil {
				t.Fatal(err)
			}
			defer enc.Close()
			e := enc.(*libavEncoder)
			if !e.AcceptsGPUFrames() {
				t.Fatal("fell back to CPU")
			}
			var full, base []byte
			f := &capture.Frame{Width: w, Height: h, GPU: capture.D3D11Texture{Device: tex.Device, Texture: tex.Texture}}
			for i := 0; i < 48; i++ {
				tex.Update(w, moving(w, h, i))
				if i == 16 {
					if err := e.SetBitrate(4000); err != nil {
						t.Fatal(err)
					}
				}
				data, key, err := enc.Encode(f, int64(i*17), i%24 == 0)
				if err != nil || len(data) == 0 {
					t.Fatalf("frame %d: %v (%d bytes)", i, err, len(data))
				}
				if key != (i%24 == 0) || e.Disposable() != (i%2 == 1) {
					t.Fatalf("frame %d: key=%v disposable=%v", i, key, e.Disposable())
				}
				full = append(full, data...)
				if !e.Disposable() {
					base = append(base, data...)
				}
			}
			if dump := os.Getenv("URDP_TEST_DUMP"); dump != "" {
				for suffix, b := range map[string][]byte{"full": full, "base": base} {
					if err := os.WriteFile(dump+"."+cfg.name+"."+suffix, b, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
