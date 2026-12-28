package encoder

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/capture"
)

// Lose frames, then predict from a slot the receiver holds. A decoder that
// never sees the lost frames must reproduce the same pictures from there on:
// any hidden dependency on them would show up as a mismatch.
func TestVP9ReferenceRecovery(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	const w, h, frames, lost, recovery = 640, 360, 40, 20, 26
	enc, err := newVPX(VP9, w, h, Options{FPS: 60, BitrateKbps: 4000, KeyintSeconds: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	src := capture.NewTestSource(w, h)
	var all [][]byte
	for i := range frames {
		f, _, _ := src.Capture(time.Second)
		refs := References{Use: 1, Update: 1}
		switch {
		case i < 15 && i%2 == 1:
			refs.Update = 0 // disposable temporal enhancement
		case i == 15:
			refs.Update = 1 | 2 // golden now holds frame 15, which arrives
		case i > lost && i < recovery:
			refs.Update = 1 | 4 // the lost frames also overwrite altref
		case i == recovery:
			refs = References{Use: 2, Update: 1}
		}
		data, key, err := enc.EncodeReferences(f, 0, i == 0, refs)
		if err != nil || len(data) == 0 || key != (i == 0) {
			t.Fatalf("frame %d: %d bytes, key %v, %v", i, len(data), key, err)
		}
		all = append(all, bytes.Clone(data))
	}
	full := decodeVP9(t, all, w, h)
	lossy := decodeVP9(t, append(append([][]byte{}, all[:lost]...), all[recovery:]...), w, h)
	size := w * h * 3 / 2
	if len(full) != frames*size || len(lossy) != (frames-recovery+lost)*size {
		t.Fatalf("decoded %d and %d bytes", len(full), len(lossy))
	}
	var base [][]byte
	for i := 0; i < 15; i += 2 {
		base = append(base, all[i])
	}
	decoded := decodeVP9(t, base, w, h)
	for i := range base {
		if len(decoded) != len(base)*size || !bytes.Equal(decoded[i*size:(i+1)*size], full[2*i*size:(2*i+1)*size]) {
			t.Fatalf("base picture %d depends on a discarded enhancement", 2*i)
		}
	}
	if !bytes.Equal(full[recovery*size:], lossy[lost*size:]) {
		t.Fatal("pictures after recovery depend on the lost frames")
	}
}

func decodeVP9(t *testing.T, frames [][]byte, w, h int) []byte {
	t.Helper()
	b := []byte("DKIF\x00\x00\x20\x00VP90")
	b = binary.LittleEndian.AppendUint16(b, uint16(w))
	b = binary.LittleEndian.AppendUint16(b, uint16(h))
	for _, v := range []uint32{60, 1, uint32(len(frames)), 0} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	for i, f := range frames {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(f)))
		b = binary.LittleEndian.AppendUint64(b, uint64(i))
		b = append(b, f...)
	}
	path := filepath.Join(t.TempDir(), "in.ivf")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffmpeg", "-v", "error", "-i", path, "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Fatalf("ffmpeg: %v\n%s", err, stderr.Bytes())
	}
	return out
}
