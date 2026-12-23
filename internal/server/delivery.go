package server

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// A single delayed feedback batch on a variable-latency path can knock GCC
// back to the minimum. Check whether the forward path actually stayed queued
// over several frames. Only count original video bytes toward the encoder.
type deliverySample struct {
	at      time.Time
	bps     int
	packets int
	loss    float64
	queue   time.Duration
}

type deliveryMonitor struct {
	mu                                 sync.Mutex
	video                              uint32
	sample                             deliverySample
	loss                               lossWindow
	start, firstArrival, latestArrival time.Time
	baseSend, baseArrival              time.Time
	low                                time.Duration
	packets, lost, bytes               int
	link                               linkQuality
	queueAt                            time.Time // when link.queue was reported
	run                                int       // packets lost in a row so far
}

func (b *repairBWE) WriteRTCP(pkts []rtcp.Packet, a interceptor.Attributes) error {
	if report, ok := a.Get(rtpfb.CCFBAttributesKey).(rtpfb.Report); ok {
		b.delivery.observe(report, pkts)
	}
	return b.BandwidthEstimator.WriteRTCP(pkts, a)
}

func (d *deliveryMonitor) snapshot() deliverySample {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sample
}

// lastLoss is when feedback last showed congestion loss.
func (d *deliveryMonitor) lastLoss() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.loss.seen
}

// TWCC can skip packets when an entire feedback message is lost. Count
// missing packets only if they were explicitly covered by this feedback.
func coveredByFeedback(seq uint16, pkts []rtcp.Packet) bool {
	for _, pkt := range pkts {
		if fb, ok := pkt.(*rtcp.TransportLayerCC); ok && seq-fb.BaseSequenceNumber < fb.PacketStatusCount {
			return true
		}
	}
	return false
}

func (d *deliveryMonitor) observe(report rtpfb.Report, pkts []rtcp.Packet) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loss.observe(report, pkts, d.video)
	if r := report.RTT; r > 0 {
		// Feedback is batched, so samples err high: rise slowly.
		if d.link.rtt == 0 || r < d.link.rtt {
			d.link.rtt = r
		}
		d.link.rtt += (r - d.link.rtt) / 16
	}
	d.expireQueue(report.Arrival)
	for _, p := range report.PacketReports {
		if !p.IsTWCC || p.SSRC != d.video {
			continue
		}
		if !p.Arrived {
			if !d.start.IsZero() && coveredByFeedback(p.TWCCSequenceNumber, pkts) {
				d.lost++
				d.countLoss(1)
			}
			continue
		}
		if p.Arrival.IsZero() {
			continue
		}
		// Compare elapsed times, not absolute sender and receiver clocks.
		// Rebase after idle gaps or a TWCC reference time wrap.
		if d.start.IsZero() || p.Departure.Sub(d.start) > 2*time.Second ||
			p.Arrival.Sub(d.latestArrival).Abs() > 2*time.Second {
			d.baseSend, d.baseArrival = p.Departure, p.Arrival
			d.start, d.firstArrival, d.latestArrival = p.Departure, p.Arrival, p.Arrival
			d.packets, d.bytes, d.lost, d.low = 0, 0, 0, 0
			d.sample = deliverySample{}
		}
		transit := p.Arrival.Sub(d.baseArrival) - p.Departure.Sub(d.baseSend)
		if transit < 0 {
			d.baseSend, d.baseArrival = p.Departure, p.Arrival
			transit = 0
		}
		d.link.queue, d.queueAt = transit, report.Arrival
		d.countLoss(0)
		if d.packets == 0 || transit < d.low {
			d.low = transit
		}
		if p.Arrival.After(d.latestArrival) {
			d.latestArrival = p.Arrival
		}
		if elapsed := p.Departure.Sub(d.start); elapsed >= 500*time.Millisecond {
			// Use the longer interval so a batch that arrives all at once
			// cannot manufacture bandwidth. Exclude the new frame's bytes.
			span := max(elapsed, d.latestArrival.Sub(d.firstArrival))
			d.sample = deliverySample{
				at: report.Arrival, queue: d.low, packets: d.packets + d.lost,
				bps:  int(float64(d.bytes*8) / span.Seconds()),
				loss: float64(d.lost) / float64(d.lost+d.packets),
			}
			// Allow slow clock drift and changes to the path baseline.
			d.baseArrival = d.baseArrival.Add(min(d.low, elapsed/200))
			d.start, d.firstArrival = p.Departure, d.latestArrival
			d.packets, d.bytes, d.lost, d.low = 0, 0, 0, transit
		}
		d.packets++
		d.bytes += p.Size
	}
}

// countLoss averages loss over a few hundred packets, not over time, so an
// idle screen doesn't forget what the link is like. Losses while a queue
// stands are overflow: answering them with repair packets causes more.
func (d *deliveryMonitor) countLoss(lost float64) {
	l := &d.link
	l.measured = true
	if l.queue > standingQueue {
		d.run = 0
		return
	}
	l.loss += (lost - l.loss) / 300
	if lost > 0 {
		d.run++
	} else if d.run > 0 {
		l.burst = max(1, l.burst)
		l.burst += (float64(d.run) - l.burst) / 8
		d.run = 0
	}
}

// expireQueue forgets a queue that feedback stopped describing, as when the
// screen goes still: it has drained since.
func (d *deliveryMonitor) expireQueue(now time.Time) {
	if now.Sub(d.queueAt) > time.Second {
		d.link.queue = 0
	}
}

// rtpfb retains packets until acknowledged. Track only negotiated TWCC video
// and stop adding history if the peer never sends feedback.
type videoFeedbackFactory struct{ interceptor.Factory }

func (f videoFeedbackFactory) NewInterceptor(id string) (interceptor.Interceptor, error) {
	i, err := f.Factory.NewInterceptor(id)
	if err != nil {
		return nil, err
	}
	return &videoFeedback{Interceptor: i}, nil
}

type videoFeedback struct {
	interceptor.Interceptor
	sent, acked atomic.Uint64
}

func (v *videoFeedback) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return w
	}
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI != "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01" {
			continue
		}
		tracked := v.Interceptor.BindLocalStream(info, w)
		return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
			if len(h.GetExtension(uint8(ext.ID))) < 2 || v.sent.Load() >= v.acked.Load()+32768 {
				return w.Write(h, p, a)
			}
			v.sent.Add(1)
			return tracked.Write(h, p, a)
		})
	}
	return w
}

func (v *videoFeedback) BindRTCPReader(r interceptor.RTCPReader) interceptor.RTCPReader {
	reader := v.Interceptor.BindRTCPReader(r)
	return interceptor.RTCPReaderFunc(func(buf []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attr, err := reader.Read(buf, a)
		if report, ok := attr.Get(rtpfb.CCFBAttributesKey).(rtpfb.Report); ok && len(report.PacketReports) > 0 {
			v.acked.Store(report.PacketReports[len(report.PacketReports)-1].SequenceNumber + 1)
		}
		return n, attr, err
	})
}
