package server

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// wire collects the headers of what an interceptor chain sends.
type wire struct {
	mu   sync.Mutex
	sent []rtp.Header
}

func (w *wire) Write(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, h.Clone())
	return len(p), nil
}

// waitFor returns what was sent once n packets of ssrc have been.
func (w *wire) waitFor(t *testing.T, ssrc uint32, n int) []rtp.Header {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		w.mu.Lock()
		sent, got := append([]rtp.Header(nil), w.sent...), 0
		w.mu.Unlock()
		for _, h := range sent {
			if h.SSRC == ssrc {
				got++
			}
		}
		if got >= n {
			return sent
		}
	}
	t.Fatalf("ssrc %d: fewer than %d packets", ssrc, n)
	return nil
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
	ir.Add(frameFECFactory{})
	ir.Add(nacks)
	ir.Add(newVideoPacer(1_000_000)) // sends at 2.5 Mbit/s
	chain, err := ir.Build("viewer")
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Close()
	w := &wire{}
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
	}
	w.waitFor(t, media, 5)
	request, _ := (&rtcp.TransportLayerNack{MediaSSRC: media, Nacks: rtcp.NackPairsFromSequenceNumbers([]uint16{0})}).Marshal()
	_, _, err = chain.BindRTCPReader(interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		return copy(b, request), a, nil
	})).Read(make([]byte, 1500), interceptor.Attributes{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(w.waitFor(t, rtx, 1)); n > frame*3/4 {
		t.Errorf("retransmission sent after %d packets", n)
	}
	sent := w.waitFor(t, media, frame+1)
	if d := time.Since(start); d < 150*time.Millisecond { // 640 kbit
		t.Errorf("frame sent in %v, want about 250ms", d)
	}

	next, repair := uint16(0), 0
	for i, h := range sent {
		var ext rtp.TransportCCExtension
		if err := ext.Unmarshal(h.GetExtension(twccID)); err != nil || ext.TransportSequence != uint16(i) {
			t.Errorf("packet %d has transport sequence number %d (%v)", i, ext.TransportSequence, err)
		}
		switch h.SSRC {
		case media:
			if h.SequenceNumber != next {
				t.Fatalf("media %d sent when %d was due", h.SequenceNumber, next)
			}
			next++
		case fec:
			repair++
			if next == 0 {
				t.Error("FEC sent before its media")
			}
		}
	}
	if last := sent[len(sent)-1]; repair == 0 || last.PaddingSize != 1 {
		t.Errorf("%d repair packets, last packet %+v; want some, and the probe", repair, last)
	}
}

func TestPacerLeavesAudioAlone(t *testing.T) {
	i, err := newVideoPacer(1000).NewInterceptor("viewer")
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	w := &wire{}
	audio := i.BindLocalStream(&interceptor.StreamInfo{MimeType: "audio/opus"}, w)
	for range 100 {
		_, _ = audio.Write(&rtp.Header{}, make([]byte, 100), nil)
	}
	if n := len(w.sent); n != 100 {
		t.Errorf("%d of 100 audio packets sent at once", n)
	}
}
