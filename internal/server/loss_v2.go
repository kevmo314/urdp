package server

import (
	"slices"
	"sync"
	"time"

	bwe "github.com/pion/bwe/gcc"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
)

// lossV2 adapts Pion BWE's packet API to the interceptor CC interface.
// rtpfb correlates feedback with original packet sizes and departure times.
type lossV2 struct {
	pacer         *gcc.NoOpPacer
	mu            sync.Mutex
	controller    *bwe.SendSideController
	onChange      func(int)
	latestArrival time.Time
}

func newLossV2(maxBps int) (*lossV2, error) {
	c, err := bwe.NewSendSideController(maxBps, min(minBitrate, maxBps), maxBps, bwe.WithLossBasedBWEV2())
	if err != nil {
		return nil, err
	}
	return &lossV2{controller: c, pacer: gcc.NewNoOpPacer()}, nil
}

func (v *lossV2) AddStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	v.pacer.AddStream(info.SSRC, w)
	return v.pacer
}

func (v *lossV2) Close() error { return v.pacer.Close() }

func (v *lossV2) OnTargetBitrateChange(f func(int)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.onChange = f
}

func (v *lossV2) GetTargetBitrate() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.controller.TargetRate()
}

func (v *lossV2) setApplicationLimited(limited bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.controller.SetApplicationLimited(limited)
}

func (v *lossV2) GetStats() map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	loss := v.controller.LossEstimate()
	delay, usage := v.controller.DelayEstimate()
	return map[string]any{
		"cc": "loss-v2", "lossReady": loss.Ready, "lossState": loss.State,
		"averageLoss": loss.AverageLoss, "inherentLoss": loss.InherentLoss,
		"lossTargetBitrate": loss.Rate, "delayTargetBitrate": delay, "usage": usage,
	}
}

// TWCC reference time wraps every 2^24 ticks of 64 ms. Keep the receiver
// clock continuous across wraps, including out-of-order feedback.
func (v *lossV2) unwrap(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	const period = (1 << 24) * 64 * time.Millisecond
	if !v.latestArrival.IsZero() {
		t = t.Add(v.latestArrival.Sub(t).Round(period))
	}
	if t.After(v.latestArrival) {
		v.latestArrival = t
	}
	return t
}

func (v *lossV2) WriteRTCP(pkts []rtcp.Packet, a interceptor.Attributes) error {
	report, ok := a.Get(rtpfb.CCFBAttributesKey).(rtpfb.Report)
	if !ok {
		return nil
	}
	v.mu.Lock()
	c := v.controller
	before := c.TargetRate()
	// rtpfb reports departure order, while GCC expects arrival order.
	acks := make([]rtpfb.PacketReport, 0, len(report.PacketReports))
	for _, p := range report.PacketReports {
		if !p.IsTWCC {
			continue
		}
		if !p.Arrived {
			// rtpfb includes unacknowledged packets before the report's
			// base sequence. Missing feedback is not evidence of loss.
			if coveredByFeedback(p.TWCCSequenceNumber, pkts) {
				c.OnLossPacket(p.Size, p.Departure)
			}
			continue
		}
		p.Arrival = v.unwrap(p.Arrival)
		acks = append(acks, p)
	}
	slices.SortStableFunc(acks, func(a, b rtpfb.PacketReport) int { return a.Arrival.Compare(b.Arrival) })
	for _, p := range acks {
		c.OnAck(p.SequenceNumber, p.Size, p.Departure, p.Arrival)
	}
	after := c.OnFeedback(report.Arrival, report.RTT)
	notify := v.onChange
	v.mu.Unlock()
	if notify != nil && after != before {
		notify(after)
	}
	return nil
}
