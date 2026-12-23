package server

import (
	"io"
	"sync"

	"github.com/pion/rtcp"
	"github.com/pion/transport/v5/packetio"
)

// RTCP is demultiplexed by SSRC. A browser may address transport-wide
// feedback to the final packet's SSRC (often FlexFEC), which has no
// RTPSender reader. Deliver TWCC to the single video sender for this peer.
type feedbackRouter struct {
	mu      sync.Mutex
	video   uint32
	buffers map[uint32]*packetio.Buffer
	pacer   *pacer
}

func (r *feedbackRouter) setVideo(ssrc uint32) {
	r.mu.Lock()
	r.video = ssrc
	r.mu.Unlock()
}

// Preserve Pion SRTP's default queue limits and packet attributes.
func (r *feedbackRouter) newBuffer(kind packetio.BufferPacketType, ssrc uint32) io.ReadWriteCloser {
	b := &feedbackBuffer{Buffer: packetio.NewBuffer()}
	if kind == packetio.RTCPBufferPacket {
		b.SetLimitSize(100_000)
		b.router = r
		r.mu.Lock()
		if r.buffers == nil {
			r.buffers = make(map[uint32]*packetio.Buffer)
		}
		r.buffers[ssrc] = b.Buffer
		r.mu.Unlock()
	} else {
		b.SetLimitSize(1_000_000)
	}
	return b
}

type feedbackBuffer struct {
	*packetio.Buffer
	router *feedbackRouter
}

func (b *feedbackBuffer) Read(p []byte) (int, error) {
	n, _, err := b.Buffer.Read(p, nil)
	return n, err
}

func (b *feedbackBuffer) ReadWithAttributes(p []byte, a packetio.Attributes) (int, packetio.Attributes, error) {
	return b.Buffer.Read(p, a)
}

func (b *feedbackBuffer) Write(p []byte) (int, error) { return b.WriteWithAttributes(p, nil) }

func (b *feedbackBuffer) WriteWithAttributes(p []byte, a packetio.Attributes) (int, error) {
	var h rtcp.Header
	if r := b.router; r != nil && h.Unmarshal(p) == nil && h.Type == rtcp.TypeTransportSpecificFeedback && h.Count == rtcp.FormatTCC {
		r.mu.Lock()
		dest := r.buffers[r.video]
		r.mu.Unlock()
		if dest != nil {
			return dest.Write(p, a)
		}
	}
	return b.Buffer.Write(p, a)
}
