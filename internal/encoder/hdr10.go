package encoder

import (
	"bytes"
	"encoding/binary"
)

// withHDR10Metadata describes the shader's fixed BT.2020/D65, 0–1000 nit
// output volume. Do not invent MaxCLL or MaxFALL for a live desktop.
func withHDR10Metadata(data []byte) []byte {
	// HEVC mastering_display_colour_volume prefix SEI, before the first slice.
	start := []byte{0, 0, 1}
	for off := 0; off < len(data); {
		i := bytes.Index(data[off:], start)
		if i < 0 || off+i+3 >= len(data) {
			break
		}
		i += off
		if (data[i+3]>>1)&63 < 32 {
			if i > 0 && data[i-1] == 0 {
				i--
			}
			rbsp := []byte{137, 24}
			// Green, blue, red and white in units of 1/50000.
			for _, v := range []uint16{8500, 39850, 6550, 2300, 35400, 14600, 15635, 16450} {
				rbsp = binary.BigEndian.AppendUint16(rbsp, v)
			}
			rbsp = binary.BigEndian.AppendUint32(rbsp, 1000*10000)
			rbsp = binary.BigEndian.AppendUint32(rbsp, 0)
			out := make([]byte, 0, len(data)+40)
			out = append(out, data[:i]...)
			out = append(out, 0, 0, 0, 1, 39<<1, 1)
			zeros := 0
			for _, b := range rbsp {
				if zeros == 2 && b <= 3 {
					out = append(out, 3)
					zeros = 0
				}
				out = append(out, b)
				if b == 0 {
					zeros++
				} else {
					zeros = 0
				}
			}
			out = append(out, 0x80)
			return append(out, data[i:]...)
		}
		off = i + 3
	}
	return data
}
