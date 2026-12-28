package server

import (
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// wire collects the headers of what an interceptor chain sends.
type wire chan rtp.Header

func (w wire) Write(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
	w <- h.Clone()
	return len(p), nil
}

// In newAPI's order, a frame is spread out and stays in sequence with the
// probe behind it. FEC and transport sequence numbers follow what really
// leaves, and a retransmission doesn't wait for the rest of the frame.
func TestPacedChain(t *testing.T) {
	const media, rtx, fec, twccID, frame = 1, 2, 3, 5, 80
	nacks, err := nack.NewResponderInterceptor()
	if err != nil {
		t.Fatal(err)
	}
	ir := &interceptor.Registry{}
	delivery := &deliveryMonitor{}
	delivery.link = linkQuality{measured: true, loss: 0.05, burst: 1, rtt: 40 * time.Millisecond, capBps: 5_000_000}
	ir.Add(frameFECFactory{delivery})
	ir.Add(nacks)
	ir.Add(newVideoPacer(1_000_000)) // sends at 2.5 Mbit/s
	chain, err := ir.Build("viewer")
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Close()
	w := make(wire, 2*frame)
	video := chain.BindLocalStream(&interceptor.StreamInfo{
		MimeType: "video/H264", SSRC: media,
		SSRCRetransmission: rtx, PayloadTypeRetransmission: 97,
		SSRCForwardErrorCorrection: fec, PayloadTypeForwardErrorCorrection: 98,
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01", ID: twccID}},
		RTCPFeedback:        []interceptor.RTCPFeedback{{Type: "nack"}},
	}, w)

	start := time.Now()
	for seq := range uint16(frame + 1) {
		h, payload := &rtp.Header{Version: 2, SSRC: media, SequenceNumber: seq, Marker: seq == frame-1}, make([]byte, 1000)
		if seq == frame { // a tail probe
			h.Padding, h.PaddingSize, payload = true, 1, nil
		}
		if _, err := video.Write(h, payload, nil); err != nil {
			t.Fatal(err)
		}
		if seq == 4 {
			request, _ := (&rtcp.TransportLayerNack{MediaSSRC: media, Nacks: rtcp.NackPairsFromSequenceNumbers([]uint16{0})}).Marshal()
			_, _, err := chain.BindRTCPReader(interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
				return copy(b, request), a, nil
			})).Read(make([]byte, 1500), interceptor.Attributes{})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	var sent []rtp.Header
	for len(w) > 0 {
		sent = append(sent, <-w)
	}
	if d := time.Since(start); d < 150*time.Millisecond { // 640 kbit
		t.Errorf("frame sent in %v, want about 250ms", d)
	}

	next, repair, numbers := uint16(0), 0, map[uint16]bool{}
	var retransmitted bool
	for i, h := range sent {
		var ext rtp.TransportCCExtension
		if err := ext.Unmarshal(h.GetExtension(twccID)); err != nil {
			t.Error(err)
		}
		numbers[ext.TransportSequence] = true
		switch h.SSRC {
		case media:
			if h.SequenceNumber != next {
				t.Fatalf("media %d sent when %d was due", h.SequenceNumber, next)
			}
			next++
		case rtx:
			retransmitted = true
			if i > frame*3/4 {
				t.Errorf("retransmission after %d packets", i)
			}
		case fec:
			repair++
			if next == 0 {
				t.Error("FEC sent before its media")
			}
		}
	}
	// The retransmission can overtake a packet numbered before it, so the
	// order here isn't fixed, but no number is skipped or repeated.
	for i := range sent {
		if !numbers[uint16(i)] {
			t.Errorf("transport sequence number %d missing", i)
		}
	}
	if !retransmitted {
		t.Error("missing retransmission")
	}
	if last := sent[len(sent)-1]; next != frame+1 || repair == 0 || last.PaddingSize != 1 {
		t.Errorf("%d repair packets, last packet %+v; want some, and the probe", repair, last)
	}
}

func TestPacerLeavesAudioAlone(t *testing.T) {
	i, err := newVideoPacer(1000).NewInterceptor("viewer")
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	w := make(wire, 100)
	audio := i.BindLocalStream(&interceptor.StreamInfo{MimeType: "audio/opus"}, w)
	for range 100 {
		_, _ = audio.Write(&rtp.Header{}, make([]byte, 100), nil)
	}
	if n := len(w); n != 100 {
		t.Errorf("%d of 100 audio packets sent at once", n)
	}
}

// A rate change must reach the packet budget even if the encoder overshoots.
func TestPacerKeepsUpWithEncoder(t *testing.T) {
	const encoder = 8_000_000
	pacer := newVideoPacer(minBitrate)
	defer pacer.Close()
	p := &pipeline{viewers: map[*session]*viewerRate{}}
	p.opts.BitrateKbps = minBitrate / 1000
	p.addViewer(nil, &repairBWE{BandwidthEstimator: &fixedBWE{bps: minBitrate}, delivery: &deliveryMonitor{}, pacer: pacer})
	p.targetKbps(encoder)

	if got := pacer.Limit(); got != packetRate(encoder) {
		t.Errorf("packet rate %v, want %v", got, packetRate(encoder))
	}
}
