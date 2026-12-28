package server

import (
	"context"
	"strings"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"golang.org/x/time/rate"
)

// Video leaves at paceGain times its bitrate cap, so a large frame doesn't
// overflow a short router queue, yet frames rarely wait for each other here.
const paceGain = 2.5

// Shape video packets inline, before FEC, NACK and TWCC. While a write
// blocks, capture coalesces updates. No worker or packet queue runs ahead.
type videoPacer struct {
	interceptor.NoOp
	*rate.Limiter
	ctx    context.Context
	cancel context.CancelFunc
}

func packetRate(bps int) rate.Limit { return rate.Limit(paceGain * float64(bps) / 8) }
func burst(r rate.Limit) int        { return max(1500, int(r)/500) } // two milliseconds or one MTU

func newVideoPacer(bps int) *videoPacer {
	ctx, cancel := context.WithCancel(context.Background())
	r := packetRate(bps)
	return &videoPacer{Limiter: rate.NewLimiter(r, burst(r)), ctx: ctx, cancel: cancel}
}

func (p *videoPacer) NewInterceptor(string) (interceptor.Interceptor, error) { return p, nil }
func (p *videoPacer) Close() error                                           { p.cancel(); return nil }

func (p *videoPacer) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, a interceptor.Attributes) (int, error) {
		if err := p.WaitN(p.ctx, h.MarshalSize()+len(b)+int(h.PaddingSize)); err != nil {
			return 0, err
		}
		return w.Write(h, b, a)
	})
}

func (b *repairBWE) setPace(bps int) {
	if p := b.pacer; p != nil {
		r := packetRate(bps)
		p.SetLimit(r)
		p.SetBurst(burst(r))
	}
}
