package server

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/capture"
)

// stepSource changes on every capture until it is told to hold still, and
// then once per value sent to step.
type stepSource struct {
	*capture.TestSource
	still atomic.Bool
	step  chan struct{}
	last  *capture.Frame
}

func (s *stepSource) Capture(wait time.Duration) (*capture.Frame, bool, error) {
	if s.still.Load() && s.last != nil {
		select {
		case <-s.step:
		case <-time.After(wait):
			return s.last, false, nil
		}
	}
	f, changed, err := s.TestSource.Capture(wait)
	s.last = f
	return f, changed, err
}

// frameDropper loses the first copy of every video packet while armed, and
// notes which of them are retransmitted. It watches the network side because
// TrackRemote only returns retransmissions once another packet arrives.
type frameDropper struct {
	interceptor.NoOp
	mu              sync.Mutex
	armed           bool
	seen, missing   map[uint16]bool
	dropped         int
	last            uint16 // the last sequence number lost
	copies, padding int    // repeats of last outside RTX, and packets without video
	recovered       chan struct{}
}

func (d *frameDropper) NewInterceptor(string) (interceptor.Interceptor, error) { return d, nil }

func (d *frameDropper) BindRemoteStream(info *interceptor.StreamInfo, r interceptor.RTPReader) interceptor.RTPReader {
	if !strings.HasPrefix(info.MimeType, "video/") {
		return r
	}
	return interceptor.RTPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		for {
			n, attr, err := r.Read(b, a)
			var p rtp.Packet
			if err != nil || p.Unmarshal(b[:n]) != nil || !d.lose(&p, info.MimeType == webrtc.MimeTypeRTX) {
				return n, attr, err
			}
		}
	})
}

func (d *frameDropper) lose(p *rtp.Packet, rtx bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	seq := p.SequenceNumber
	if rtx && len(p.Payload) > 2 {
		seq = binary.BigEndian.Uint16(p.Payload) // the original one
	}
	switch {
	case !d.armed || rtx && len(p.Payload) <= 2:
	case len(p.Payload) == 0:
		d.padding++
	case !rtx && !d.seen[seq]:
		d.dropped++
		d.seen[seq], d.missing[seq], d.last = true, true, seq
		return true
	default:
		if !rtx && seq == d.last {
			d.copies++
		}
		if d.missing[seq] {
			delete(d.missing, seq)
			if len(d.missing) == 0 {
				close(d.recovered)
			}
		}
	}
	return false
}

// If every packet of the last frame before the screen goes still is lost, the
// viewer must still find out and get it retransmitted.
func TestLostLastFrameIsRecovered(t *testing.T) {
	src := &stepSource{TestSource: capture.NewTestSource(320, 240), step: make(chan struct{})}
	_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
		c.OpenSource = func(string) (capture.Source, error) { return src, nil }
	})

	drop := &frameDropper{seen: map[uint16]bool{}, missing: map[uint16]bool{}, recovered: make(chan struct{})}
	m, reg := &webrtc.MediaEngine{}, &interceptor.Registry{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	reg.Add(drop) // first, so it sits between the network and the NACK generator
	if err := webrtc.RegisterDefaultInterceptors(m, reg); err != nil {
		t.Fatal(err)
	}
	se := webrtc.SettingEngine{}
	se.DisableSRTPReplayProtection(true) // packets are lost after decryption here, before it in life
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(reg), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	video := make(chan struct{}, 10000)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if len(p.Payload) > 0 {
				video <- struct{}{}
			}
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(ts.URL+"/api/offer?source=test&codec=h264", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var answer webrtc.SessionDescription
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if err := pc.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}

	select {
	case <-video:
	case <-time.After(10 * time.Second):
		t.Fatal("no video")
	}
	src.still.Store(true)
	for quiet := false; !quiet; {
		select {
		case <-video:
		case <-time.After(500 * time.Millisecond):
			quiet = true
		}
	}

	drop.mu.Lock()
	drop.armed = true
	drop.mu.Unlock()
	select {
	case src.step <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("frame not captured")
	}
	recovered := false
	select {
	case <-drop.recovered:
		recovered = true
	case <-time.After(3 * time.Second):
	}
	time.Sleep(300 * time.Millisecond) // any more probes would be here by now
	drop.mu.Lock()
	defer drop.mu.Unlock()
	if !recovered {
		t.Fatalf("%d of the last frame's %d packets never arrived, after %d probes", len(drop.missing), drop.dropped, drop.copies)
	}
	// Empty packets take sequence numbers that Chrome loses track of.
	if drop.copies != len(tailProbes) || drop.padding != 0 {
		t.Errorf("%d copies of the last packet and %d empty ones, want %d and none", drop.copies, drop.padding, len(tailProbes))
	}
}

// A probe reuses its packet's SRTP nonce and may stand in for it in FlexFEC
// recovery, so it must be the same packet to the byte.
func TestTailProbeIsIdentical(t *testing.T) {
	var sent [][]byte
	wire := interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		b, err := (&rtp.Packet{Header: *h, Payload: p}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, b)
		return len(p), nil
	})
	info := &interceptor.StreamInfo{SSRC: 7, MimeType: webrtc.MimeTypeH264}
	network := &sync.Map{}
	inner := (&tailProbe{network: network}).BindLocalStream(info, wire)
	var n uint8 // stamps every packet it sees, as transport-cc does
	stamp := interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
		n++
		if err := h.SetExtension(3, []byte{0, n}); err != nil {
			t.Fatal(err)
		}
		return inner.Write(h, p, a)
	})
	outer := (&tailProbe{network: network, outer: true}).BindLocalStream(info, stamp)

	write := func(w interceptor.RTPWriter, ssrc uint32, seq uint16, payload string) {
		h := rtp.Header{Version: 2, SSRC: ssrc, SequenceNumber: seq, Timestamp: 90, Marker: true}
		if _, err := w.Write(&h, []byte(payload), nil); err != nil {
			t.Fatal(err)
		}
	}
	write(outer, 7, 65535, "a")
	write(outer, 7, 0, "b")
	write(stamp, 7, 65535, "a") // retransmitted without RTX
	write(stamp, 8, 100, "c")   // RTX or FlexFEC
	write(outer, 7, 0, "b")     // the probe
	if len(sent) != 5 || !bytes.Equal(sent[4], sent[1]) {
		t.Fatalf("probe differs from its packet: %x", sent)
	}
	if n != 4 {
		t.Fatalf("%d packets numbered, want 4", n)
	}
}
