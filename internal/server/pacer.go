package server

import (
	"strings"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/pacing"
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
	id string
	i  interceptor.Interceptor
}

func newVideoPacer(bps int) *videoPacer {
	return &videoPacer{InterceptorFactory: pacing.NewInterceptor(
		pacing.Interval(time.Millisecond), pacing.InitialRate(int(paceGain*float64(bps))))}
}

func (p *videoPacer) NewInterceptor(id string) (interceptor.Interceptor, error) {
	i, err := p.InterceptorFactory.NewInterceptor(id)
	p.id, p.i = id, i
	return videoOnly{i}, err
}

type videoOnly struct{ interceptor.Interceptor }

func (v videoOnly) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	return v.Interceptor.BindLocalStream(info, w)
}

// setPace paces for video of the given bitrate.
func (b *repairBWE) setPace(bps int) {
	if b.pacer != nil {
		b.pacer.SetRate(b.pacer.id, int(paceGain*float64(bps)))
	}
}
