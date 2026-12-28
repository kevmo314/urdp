package encoder

import (
	"bytes"
	"testing"
)

func TestHDR10Metadata(t *testing.T) {
	for _, prefix := range [][]byte{{0, 0, 1}, {0, 0, 0, 1}} {
		params := []byte{0, 0, 1, 32 << 1, 1, 2}
		slice := append(prefix, 19<<1, 1, 0x80)
		data := append(bytes.Clone(params), slice...)
		got := withHDR10Metadata(data)
		if !bytes.HasPrefix(got, params) || !bytes.HasSuffix(got, slice) {
			t.Fatal("parameter set or IDR modified")
		}
		sei := got[len(params) : len(got)-len(slice)]
		if !bytes.HasPrefix(sei, []byte{0, 0, 0, 1, 78, 1, 137, 24}) || bytes.Contains(sei[4:], []byte{0, 0, 0}) {
			t.Fatalf("bad prefix SEI: %x", sei)
		}
		payload := bytes.ReplaceAll(sei[8:], []byte{0, 0, 3}, []byte{0, 0})
		if len(payload) != 25 || !bytes.Equal(payload[16:], []byte{0, 0x98, 0x96, 0x80, 0, 0, 0, 0, 0x80}) {
			t.Fatalf("bad luminance: %x", payload)
		}
	}
}
