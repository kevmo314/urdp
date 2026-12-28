package server

import (
	"strings"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/pacing"
	"github.com/pion/rtp"
)

// Video leaves at paceGain times its bitrate cap, so a large frame doesn't
// overflow a short router queue, yet frames rarely wait for each other here.
const paceGain = 2.5

// videoPacer applies Pion's pacer to one viewer's video. Audio doesn't wait.
// Added outside the interceptors that generate FEC, answer NACKs and stamp
// transport-wide sequence numbers, it lets those see real send times and
// retransmissions skip the queue.
type videoPacer struct {
	*pacing.InterceptorFactory
	id      string
	i       interceptor.Interceptor
	pending atomic.Int64
	drained chan struct{}
}

func newVideoPacer(bps int) *videoPacer {
	return &videoPacer{drained: make(chan struct{}, 1), InterceptorFactory: pacing.NewInterceptor(
		pacing.Interval(time.Millisecond), pacing.InitialRate(int(paceGain*float64(bps))))}
}

func (p *videoPacer) NewInterceptor(id string) (interceptor.Interceptor, error) {
	i, err := p.InterceptorFactory.NewInterceptor(id)
	p.id, p.i = id, i
	return videoOnly{i, p}, err
}

type videoOnly struct {
	interceptor.Interceptor
	p *videoPacer
}

func (v videoOnly) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	// Track complete frames across Pion's asynchronous packet queue. The
	// marker leaves last, including for encoders that emit individual slices.
	queued := v.Interceptor.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, a interceptor.Attributes) (int, error) {
		marker := h.Marker
		n, err := w.Write(h, b, a)
		if marker {
			v.p.finishFrame()
		}
		return n, err
	}))
	return interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, a interceptor.Attributes) (int, error) {
		if !h.Marker {
			return queued.Write(h, b, a)
		}
		v.p.pending.Add(1)
		n, err := queued.Write(h, b, a)
		if err != nil {
			v.p.finishFrame()
		}
		return n, err
	})
}

func (p *videoPacer) finishFrame() {
	if p.pending.Add(-1) == 0 {
		select {
		case p.drained <- struct{}{}:
		default:
		}
	}
}

// The encoder is shared. Leave the newest picture in the native capture
// queue until the previous frame has drained for every connected viewer.
// Never discard a reference frame after it has entered the packet queue.
func (p *pipeline) networkBusy() <-chan struct{} {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	for _, v := range p.viewers {
		if b, ok := v.bwe.(*repairBWE); ok && b.pacer != nil && b.pacer.pending.Load() > 0 {
			return b.pacer.drained
		}
	}
	return nil
}

// setPace paces for video of the given bitrate.
func (b *repairBWE) setPace(bps int) {
	if b.pacer != nil {
		b.pacer.SetRate(b.pacer.id, int(paceGain*float64(bps)))
	}
}
