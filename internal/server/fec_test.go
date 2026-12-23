package server

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/flexfec"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

type packetLog struct{ pkts []rtp.Header }

func (c *packetLog) Write(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
	c.pkts = append(c.pkts, h.Clone())
	return 0, nil
}

func TestFrameFEC(t *testing.T) {
	const media, repair = 1111, 2222
	// A nearby viewer whose link was recently congested gets the minimum of 10%.
	d := &deliveryMonitor{link: linkQuality{capBps: 20_000_000, rtt: time.Millisecond, unstable: true}}
	f, _ := frameFECFactory{d}.NewInterceptor("")
	out := &packetLog{}
	w := f.BindLocalStream(&interceptor.StreamInfo{
		SSRC: media, MimeType: "video/VP9", PayloadTypeForwardErrorCorrection: FlexFECPayloadType, SSRCForwardErrorCorrection: repair,
	}, out)
	seq := uint16(65530) // exercise wraparound
	send := func(n int, ts uint32) {
		for i := range n {
			w.Write(&rtp.Header{Version: 2, SSRC: media, SequenceNumber: seq, Timestamp: ts, Marker: i == n-1, PayloadType: 102}, make([]byte, 1000), nil)
			seq++
		}
	}
	count := func() (m, r int) {
		for _, h := range out.pkts {
			if h.SSRC == repair {
				r++
			} else {
				m++
			}
		}
		out.pkts = nil
		return
	}

	// A small frame gets its repair packet as soon as the frame ends.
	send(3, 100)
	if m, r := count(); m != 3 || r != 1 {
		t.Fatalf("3-packet frame: %d media, %d repair; want 3, 1", m, r)
	}
	// 20 packets at 10% overhead -> 2 repair packets, after the marker.
	send(20, 200)
	if m, r := count(); m != 20 || r != 2 {
		t.Fatalf("20-packet frame: %d media, %d repair; want 20, 2", m, r)
	}
	// A 100-packet keyframe is protected in groups of at most 48, so repair
	// starts flowing before the frame ends: 48 + 48 + 4 -> 5 + 5 + 1.
	send(100, 300)
	if m, r := count(); m != 100 || r != 11 {
		t.Fatalf("100-packet frame: %d media, %d repair; want 100, 11", m, r)
	}
	// An empty tail probe isn't protected, and the next frame still is.
	w.Write(&rtp.Header{Version: 2, SSRC: media, SequenceNumber: seq, Timestamp: 300, Padding: true, PaddingSize: 1, PayloadType: 102}, nil, nil)
	seq++
	if m, r := count(); m != 1 || r != 0 {
		t.Fatalf("tail probe: %d media, %d repair; want 1, 0", m, r)
	}
	send(3, 400)
	if m, r := count(); m != 3 || r != 1 {
		t.Fatalf("frame after a probe: %d media, %d repair; want 3, 1", m, r)
	}
	// A retransmission of an old packet passes through but isn't protected
	// again.
	w.Write(&rtp.Header{Version: 2, SSRC: media, SequenceNumber: seq - 5, Marker: true, PayloadType: 102}, make([]byte, 1000), nil)
	if m, r := count(); m != 1 || r != 0 {
		t.Fatalf("retransmission: %d media, %d repair; want 1, 0", m, r)
	}
	// Without transport-cc, loss in receiver reports raises the overhead.
	f.(*frameFEC).loss[media].loss = 0.10
	send(20, 400)
	if _, r := count(); r <= 2 {
		t.Fatalf("at 10%% loss: %d repair packets, want more than 2", r)
	}
	send(10, 450)
	_, alone := count()
	// A frame abandoned partway has no marker. The next frame's repair
	// packets must not cover it, so it gets as many as it would alone.
	for range 10 {
		w.Write(&rtp.Header{Version: 2, SSRC: media, SequenceNumber: seq, Timestamp: 500, PayloadType: 102}, make([]byte, 1000), nil)
		seq++
	}
	send(10, 600)
	if m, r := count(); m != 20 || r != alone {
		t.Fatalf("after a partial frame: %d media, %d repair; want 20, %d", m, r, alone)
	}
}

func TestFECLayout(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		name     string
		n        int
		link     linkQuality
		min, max int
	}{
		{"clean and near", 40, linkQuality{rtt: 2 * ms}, 0, 1},
		{"clean and far", 40, linkQuality{rtt: 100 * ms}, 1, 3},
		{"lossy and near", 40, linkQuality{rtt: 2 * ms, loss: 0.01}, 1, 3},
		{"lossy and far", 40, linkQuality{rtt: 100 * ms, loss: 0.01}, 10, 20},
		{"one packet", 1, linkQuality{rtt: 100 * ms, loss: 0.01}, 1, 1},
		{"recently congested", 40, linkQuality{rtt: 2 * ms, unstable: true}, 4, 4},
		{"congested", 40, linkQuality{rtt: 100 * ms, loss: 0.2, overuse: true}, 4, 4},
		{"queue since the last rate update", 40, linkQuality{rtt: 100 * ms, loss: 0.2, queue: 30 * ms}, 4, 4},
	} {
		c.link.capBps = 20_000_000
		if got := fecLayout(c.n, 1200, c.link).packets(); got < c.min || got > c.max {
			t.Errorf("%s: %d repair packets for %d, want %d to %d", c.name, got, c.n, c.min, c.max)
		}
	}
}

// Losses while a queue stands are overflow, not a reason to send more.
func TestLinkLoss(t *testing.T) {
	d := deliveryMonitor{video: 1}
	sent, arrived, seq := time.Unix(1800000000, 0), time.Time{}.Add(time.Hour), uint16(0)
	feed := func(n int, queue time.Duration, lossEvery int) linkQuality {
		for i := range n {
			sent, arrived = sent.Add(time.Millisecond), arrived.Add(time.Millisecond)
			p := rtpfb.PacketReport{IsTWCC: true, SSRC: 1, TWCCSequenceNumber: seq, Departure: sent}
			if i%lossEvery != lossEvery-1 {
				p.Arrived, p.Arrival = true, arrived.Add(queue)
			}
			d.observe(rtpfb.Report{Arrival: time.Now(), PacketReports: []rtpfb.PacketReport{p}}, []rtcp.Packet{&rtcp.TransportLayerCC{BaseSequenceNumber: seq, PacketStatusCount: 1}})
			seq++
		}
		return d.linkQuality()
	}
	feed(500, 0, 1000)
	if l := feed(500, 80*time.Millisecond, 5); l.loss != 0 {
		t.Fatalf("overflow counted as %v loss", l.loss)
	}
	if l := feed(1000, 0, 20); l.loss < 0.03 || l.loss > 0.07 {
		t.Fatalf("5%% loss after the queue drained: %v", l.loss)
	}
	if l := feed(1, 80*time.Millisecond, 1000); l.queue == 0 {
		t.Error("forgot a current queue")
	}
	d.queueAt = time.Now().Add(-2 * time.Second)
	if l := d.linkQuality(); l.queue != 0 {
		t.Errorf("queue of %v outlived an idle gap", l.queue)
	}
	first := deliveryMonitor{}
	for range 9 {
		first.countLoss(1)
	}
	first.countLoss(0)
	if got := first.link.burst; got != 2 {
		t.Errorf("mean burst %v after a first one of 9, want 2", got)
	}
	d.link.media, d.link.repair = 5000, 5000 // small frames, one repair packet each
	if got := d.budget(2_000_000, 20_000_000, false, false); got != 1_000_000 {
		t.Errorf("%d of a 2M cap left for video, want half", got)
	}
	d.link.media, d.link.repair = 8000, 2000
	if got := d.budget(10_000_000, 20_000_000, false, false); got != 8_000_000 {
		t.Errorf("%d of a 10M cap left for video, want 8M", got)
	}
}

// Video that fills what repair leaves of the cap isn't application limited.
func TestRepairBudgetNotApplicationLimited(t *testing.T) {
	const mtu = 1200
	enc := flexfec.NewFlexEncoder03(FlexFECPayloadType, 2)
	for _, n := range []int{1, 2, 3} { // packets per frame
		d := &deliveryMonitor{link: linkQuality{measured: true, loss: 0.03, burst: 1, rtt: 100 * time.Millisecond}}
		est := &fixedBWE{bps: 1_200_000}
		v := &viewerRate{bwe: &repairBWE{BandwidthEstimator: est, delivery: d}, rc: newRateControl(minBitrate, 20_000_000)}
		p := &pipeline{viewers: map[*session]*viewerRate{{}: v}}
		p.opts.BitrateKbps = 20_000
		video := p.targetKbps(20_000_000) * 1000
		for range 20 {
			for range 15 {
				group := make([]rtp.Packet, n)
				for i := range group {
					group[i] = rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 1, SequenceNumber: uint16(i)}, Payload: make([]byte, mtu)}
				}
				protect(enc, group, d, 0)
			}
			video = p.targetKbps(video*95/100) * 1000
		}
		t.Logf("%d packets per frame: %d of %d left for video", n, video, v.rc.cap)
		est.bps = 900_000
		if p.targetKbps(video * 95 / 100); v.rc.cap != est.bps {
			t.Fatalf("%d packets per frame: cap stayed at %d when the estimate fell to %d", n, v.rc.cap, est.bps)
		}
		est.bps = 600_000
		if p.targetKbps(video / 10); v.rc.cap != 900_000 {
			t.Errorf("%d packets per frame: an idle screen lowered the cap to %d", n, v.rc.cap)
		}
	}
}

func TestH26xFEC(t *testing.T) {
	for _, mime := range []string{"video/H264", "video/H265"} {
		t.Run(mime, func(t *testing.T) {
			f, _ := frameFECFactory{&deliveryMonitor{link: linkQuality{unstable: true}}}.NewInterceptor("")
			info := &interceptor.StreamInfo{SSRC: 1, MimeType: mime}
			out := &packetLog{}
			if f.BindLocalStream(info, out) != out {
				t.Fatal("enabled repair without negotiation")
			}
			info.PayloadTypeForwardErrorCorrection = 118
			info.SSRCForwardErrorCorrection = 2
			var parity []byte
			w := f.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
				if h.SSRC == 2 && h.PayloadType == 118 {
					parity = bytes.Clone(payload)
				}
				return len(payload), nil
			}))
			// Recover a missing middle packet using the two surviving payloads.
			frame := [][]byte{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}}
			for i, payload := range frame {
				w.Write(&rtp.Header{Version: 2, SSRC: 1, SequenceNumber: uint16(i), Marker: i == 2}, payload, nil)
			}
			if len(parity) != flexfec.BaseFec03HeaderSize+len(frame[1]) {
				t.Fatalf("unexpected repair length %d", len(parity))
			}
			recovered := parity[flexfec.BaseFec03HeaderSize:]
			for i := range recovered {
				recovered[i] ^= frame[0][i] ^ frame[2][i]
			}
			if !bytes.Equal(recovered, frame[1]) {
				t.Fatalf("recovered %v, want %v", recovered, frame[1])
			}
		})
	}
}
