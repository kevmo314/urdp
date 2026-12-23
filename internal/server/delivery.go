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

// deliveryWindow is the least time a sample covers.
const deliveryWindow = 500 * time.Millisecond

type deliveryMonitor struct {
	mu                                 sync.Mutex
	video                              uint32
	sample                             deliverySample
	lossAt                             time.Time // when feedback last showed congestion loss
	start, firstArrival, latestArrival time.Time
	baseSend, baseArrival              time.Time
	low                                time.Duration
	packets, lost, bytes               int
	// Losses sent after the current window. They open the next one, but only
	// a packet that arrived can close a window.
	nextLost  int
	nextStart time.Time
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

// lastLoss is when feedback last showed congestion loss. Unlike a sample, it
// doesn't take a later update of the screen to learn of it.
func (d *deliveryMonitor) lastLoss() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lossAt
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
	// Loss is evidence only when this report adds to it.
	changed, nextChanged := false, false
	check := func() {
		if n := d.packets + d.lost; changed && lossy(n, float64(d.lost)/float64(n)) {
			d.lossAt = report.Arrival
		}
		changed = false
	}
	defer func() {
		check()
		if nextChanged && lossy(d.nextLost, 1) { // nothing sent since arrived
			d.lossAt = report.Arrival
		}
	}()
	for _, p := range report.PacketReports {
		if !p.IsTWCC || p.SSRC != d.video {
			continue
		}
		if !p.Arrived {
			if !d.start.IsZero() && coveredByFeedback(p.TWCCSequenceNumber, pkts) {
				if p.Departure.Sub(d.start) < deliveryWindow {
					d.lost++
					changed = true
				} else {
					if d.nextLost == 0 || p.Departure.Sub(d.nextStart) > 2*time.Second {
						d.nextLost, d.nextStart = 0, p.Departure
					}
					d.nextLost++
					nextChanged = true
				}
			}
			continue
		}
		if p.Arrival.IsZero() {
			continue
		}
		if d.nextLost > 0 && p.Departure.Sub(d.nextStart) >= deliveryWindow {
			// Too long ago to share a window with this packet.
			d.lost += d.nextLost
			d.nextLost, nextChanged = 0, false
		}
		// Compare elapsed times, not absolute sender and receiver clocks.
		// Rebase after idle gaps or a TWCC reference time wrap.
		if d.start.IsZero() || p.Departure.Sub(d.start) > 2*time.Second ||
			p.Arrival.Sub(d.latestArrival).Abs() > 2*time.Second {
			check() // the end of the last burst, if this report covers it
			d.baseSend, d.baseArrival = p.Departure, p.Arrival
			d.start, d.firstArrival, d.latestArrival = p.Departure, p.Arrival, p.Arrival
			d.packets, d.bytes, d.lost, d.low = 0, 0, d.nextLost, 0
			d.nextLost, nextChanged = 0, false
			d.sample = deliverySample{}
		}
		transit := p.Arrival.Sub(d.baseArrival) - p.Departure.Sub(d.baseSend)
		if transit < 0 {
			d.baseSend, d.baseArrival = p.Departure, p.Arrival
			transit = 0
		}
		if d.packets == 0 || transit < d.low {
			d.low = transit
		}
		if p.Arrival.After(d.latestArrival) {
			d.latestArrival = p.Arrival
		}
		if elapsed := p.Departure.Sub(d.start); elapsed >= deliveryWindow {
			check()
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
			d.packets, d.bytes, d.lost, d.low = 0, 0, d.nextLost, transit
			d.nextLost, nextChanged = 0, false
		}
		changed = true
		d.packets++
		d.bytes += p.Size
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
