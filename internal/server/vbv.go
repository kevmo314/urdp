package server

import "github.com/kevmo314/urdp/internal/encoder"

// The encoder's rate buffer bounds how much one frame may overshoot the
// average, and so how long it occupies the link. The default keeps
// keyframes and scene changes sharp; on a congested path that becomes delay.
const (
	vbvFrames = 2.5
	vbvMin    = 25 // ms
)

// bufferSize picks the rate buffer in ms.
func bufferSize(congested bool, fps int) int {
	if !congested {
		return encoder.DefaultBufferMs
	}
	return min(encoder.DefaultBufferMs, max(vbvMin, int(vbvFrames*1000/float64(fps))))
}
