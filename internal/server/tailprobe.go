package server

import (
	"strings"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// tailProbe sends the pipeline's tail probes, which repeat the last video
// packet, straight to the network.
//
// They repeat it because a probe must not take a sequence number of its own:
// if Chrome receives an empty packet while the ones before it are missing, it
// may have forgotten it by the time they are retransmitted. That leaves a gap
// nothing can fill, and H.264 stops for the 3 seconds until Chrome asks for a
// keyframe. RTX won't do either, as receivers don't look for gaps before
// retransmitted packets.
//
// The copy is identical to the original, header extensions included. It reuses
// the original's SRTP nonce, which is only safe for the same bytes, and FlexFEC
// repairs other packets with whichever copy arrives. A viewer that already has
// the packet drops the copy as a replay. Transport-cc counted the original, so
// the copy goes around it.
//
// One interceptor, closest to the network, remembers the last packet's final
// header. Another, on the far side of everything that numbers or counts
// packets, recognizes probes and has the first one repeat it.
type tailProbe struct {
	interceptor.NoOp
	network *sync.Map // *lastSent by SSRC, shared by the two
	outer   bool
}

// lastSent repeats the newest packet of a stream.
type lastSent struct {
	interceptor.RTPWriter
	ssrc   uint32
	mu     sync.Mutex
	header *rtp.Header
}

func (l *lastSent) Write(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
	l.mu.Lock()
	// RTX and FlexFEC packets come through here too, numbered separately, and
	// without RTX so do retransmissions of older packets.
	if h.SSRC == l.ssrc && (l.header == nil || seqBefore(l.header.SequenceNumber, h.SequenceNumber)) {
		c := h.Clone()
		l.header = &c
	}
	l.mu.Unlock()
	return l.RTPWriter.Write(h, payload, a)
}

func (l *lastSent) repeat(seq uint16, payload []byte, a interceptor.Attributes) (int, error) {
	l.mu.Lock()
	h := l.header
	l.mu.Unlock()
	if h == nil || h.SequenceNumber != seq {
		return 0, nil // the original never got this far
	}
	c := h.Clone()
	return l.RTPWriter.Write(&c, payload, a)
}

func (t tailProbe) NewInterceptor(string) (interceptor.Interceptor, error) { return &t, nil }

func (t *tailProbe) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	if !t.outer {
		l := &lastSent{RTPWriter: w, ssrc: info.SSRC}
		t.network.Store(info.SSRC, l)
		return l
	}
	v, ok := t.network.Load(info.SSRC)
	if !ok {
		return w
	}
	network := v.(*lastSent)
	var last uint16
	started := false
	// Only the pipeline writes here, through the pacer, which keeps probes behind
	// their frame. Retransmissions start further in.
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		if started && h.SequenceNumber == last {
			return network.repeat(last, payload, a)
		}
		last, started = h.SequenceNumber, true
		return w.Write(h, payload, a)
	})
}
