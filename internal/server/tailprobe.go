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
// A viewer that already has the packet drops the copy as an SRTP replay.
// Transport-cc would report that as a loss, so the copy goes around it.
//
// One interceptor remembers the writer closest to the network, and another, on
// the far side of everything that numbers or counts packets, sends probes to it.
type tailProbe struct {
	interceptor.NoOp
	network *sync.Map // interceptor.RTPWriter by SSRC, shared by the two
	outer   bool
}

func (t tailProbe) NewInterceptor(string) (interceptor.Interceptor, error) { return &t, nil }

func (t *tailProbe) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !t.outer {
		t.network.Store(info.SSRC, w)
		return w
	}
	network, ok := t.network.Load(info.SSRC)
	if !ok || !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	var last uint16
	started := false
	// Only the pipeline writes here, through the pacer, which keeps probes behind
	// their frame. Retransmissions start further in.
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		if started && h.SequenceNumber == last {
			return network.(interceptor.RTPWriter).Write(h, payload, a)
		}
		last, started = h.SequenceNumber, true
		return w.Write(h, payload, a)
	})
}
