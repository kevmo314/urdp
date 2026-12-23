package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
)

func TestKeyframeRequests(t *testing.T) {
	const rtt = 50 * time.Millisecond
	const ssrc = 7
	at := time.Now()
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	// Ten keyframe packets cross the 16-bit wrap.
	first := uint16(65530)
	setup := func() (*keyframes, *viewerKeyframes) {
		k, v := &keyframes{}, &viewerKeyframes{rtt: rtt}
		k.add(v)
		k.request(keyJoin)
		if c := k.take(at); c != keyJoin {
			t.Fatalf("join gave %q", c)
		}
		k.sending(at, first, first+4, 5000, true)
		k.sending(at, first+5, first+9, 5000, false)
		k.sent(keyJoin, 10000)
		return k, v
	}
	// feedback reports packets first..first+n-1, all arrived but missing.
	feedback := func(k *keyframes, v *viewerKeyframes, n, missing int) {
		var r rtpfb.Report
		for i := range n {
			r.PacketReports = append(r.PacketReports, rtpfb.PacketReport{SSRC: ssrc, IsTWCC: true, RTPSequenceNumber: first + uint16(i),
				TWCCSequenceNumber: uint16(i), Arrived: i != missing, Departure: at})
		}
		k.feedback(v, ssrc, r, []rtcp.Packet{&rtcp.TransportLayerCC{PacketStatusCount: uint16(n)}})
	}
	check := func(t *testing.T, k *keyframes, now time.Time, want string) {
		t.Helper()
		if got := k.due(now); got != want {
			t.Errorf("due after %v = %q, want %q", now.Sub(at), got, want)
		}
	}

	t.Run("crossed a keyframe that arrived", func(t *testing.T) {
		k, v := setup()
		k.pli(v, ms(10))
		k.pli(v, ms(20))
		feedback(k, v, 10, -1)
		check(t, k, ms(60), "")
		check(t, k, ms(1000), "")
		if v.plis != 2 || v.coalesced != 2 {
			t.Errorf("counted %d requests, %d coalesced", v.plis, v.coalesced)
		}
	})
	t.Run("keyframe lost", func(t *testing.T) {
		k, v := setup()
		k.pli(v, ms(10))
		feedback(k, v, 10, 3)
		check(t, k, ms(40), "") // may have been repaired; not before a round trip
		check(t, k, ms(51), keyLoss)
		if k.take(ms(51)) != keyLoss || k.due(ms(52)) != "" {
			t.Error("request not consumed once")
		}
	})
	t.Run("later frame lost", func(t *testing.T) {
		k, v := setup()
		k.pli(v, ms(45))
		feedback(k, v, 12, 11)
		check(t, k, ms(51), keyLoss)
	})
	t.Run("no feedback", func(t *testing.T) {
		k, v := setup()
		k.pli(v, ms(10))
		check(t, k, ms(149), "")
		check(t, k, ms(151), keyLoss)
	})
	t.Run("after a round trip", func(t *testing.T) {
		k, v := setup()
		feedback(k, v, 10, -1)
		k.pli(v, ms(51))
		check(t, k, ms(51), keyLoss)
	})
	t.Run("slow link widens the window", func(t *testing.T) {
		k, v := setup()
		v.bps = func() int { return 800_000 } // 100ms for 10 kB
		k.pli(v, ms(120))
		check(t, k, ms(120), "")
		k.pli(v, ms(151))
		check(t, k, ms(151), keyLoss)
	})
	t.Run("joins are immediate", func(t *testing.T) {
		k, _ := setup()
		k.request(keyJoin)
		check(t, k, ms(1), keyJoin)
	})
	t.Run("asked while encoding", func(t *testing.T) {
		k, v := setup()
		k.pli(v, ms(200))
		if k.take(ms(200)) != keyLoss {
			t.Fatal("no keyframe")
		}
		k.pli(v, ms(202))
		k.sending(ms(205), 20, 25, 1000, true)
		check(t, k, ms(206), "")
	})
	t.Run("a viewer that left", func(t *testing.T) {
		k, v := setup()
		k.pli(v, ms(10))
		k.remove(v)
		check(t, k, ms(1000), "")
	})
}

func TestRoundTrip(t *testing.T) {
	k, v := &keyframes{}, &viewerKeyframes{}
	sent := time.Now()
	r := rtcp.ReceptionReport{LastSenderReport: ntpMiddle(sent), Delay: 65536 / 2} // held 500ms
	k.roundTrip(v, sent.Add(580*time.Millisecond), r)
	if v.rtt < 79*time.Millisecond || v.rtt > 81*time.Millisecond {
		t.Errorf("rtt = %v, want 80ms", v.rtt)
	}
	before := v.rtt
	k.roundTrip(v, sent.Add(400*time.Millisecond), r) // negative
	k.roundTrip(v, sent, rtcp.ReceptionReport{})      // no sender report yet
	if v.rtt != before {
		t.Errorf("bad report changed rtt to %v", v.rtt)
	}
}

// stillSource changes for its first frames, then never again.
type stillSource struct {
	*capture.TestSource
	left int
	last capture.Frame
}

func (s *stillSource) Capture(wait time.Duration) (*capture.Frame, bool, error) {
	if s.left > 0 {
		s.left--
		return s.TestSource.Capture(wait)
	}
	time.Sleep(wait)
	return &s.last, false, nil
}

// The last frame before the screen goes still is followed by probes, so a
// viewer that missed it finds out, and then by nothing.
func TestTailProbe(t *testing.T) {
	src := &stillSource{TestSource: capture.NewTestSource(320, 240)}
	f, _, _ := src.TestSource.Capture(0)
	src.last = *f
	_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
		c.OpenSource = func(string) (capture.Source, error) { return src, nil }
	})
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	pkts := make(chan rtp.Header, 1000)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			pkts <- p.Header
		}
	})
	negotiateTest(t, ts.URL, pc)
	var media rtp.Header
	probes := 0
	timeout := time.After(10 * time.Second)
	for quiet := (<-chan time.Time)(nil); ; {
		select {
		case h := <-pkts:
			if !h.Padding {
				media, probes = h, 0
			} else if probes++; h.SequenceNumber != media.SequenceNumber+uint16(probes) || h.Timestamp != media.Timestamp || h.Marker {
				t.Fatalf("probe %d %+v after %+v", probes, h, media)
			}
			quiet = time.After(500 * time.Millisecond)
		case <-quiet:
			if probes != len(tailProbes) {
				t.Fatalf("%d probes, want %d", probes, len(tailProbes))
			}
			return
		case <-timeout:
			t.Fatal("no video")
		}
	}
}

func negotiateTest(t *testing.T, url string, pc *webrtc.PeerConnection) {
	t.Helper()
	offer, _ := pc.CreateOffer(nil)
	done := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-done
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(url+"/api/offer?source=test", "application/json", bytes.NewReader(body))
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
}

// Slices are sent one at a time, starting with parameter sets that wait for
// the next packet. The recorded keyframe must still cover all of its packets.
func TestSlicedKeyframeRange(t *testing.T) {
	src := capture.NewTestSource(320, 240)
	p, err := newPipeline("test", encoder.H264, src, encoder.Options{FPS: 30, BitrateKbps: 1000, Backend: "x264"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	sink := &rtpSink{packets: make(chan rtp.Header, 1000)}
	if _, err := p.track.Bind(sink); err != nil {
		t.Fatal(err)
	}
	p.keys.request(keyJoin)
	deadline := time.Now().Add(5 * time.Second)
	for p.keys.snapshot().Sent[keyJoin] == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no keyframe")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.keys.mu.Lock()
	first, last, bytes, sent := p.keys.first, p.keys.last, p.keys.bytes, p.keys.stats.LastBytes
	p.keys.mu.Unlock()
	if bytes == 0 || bytes > sent {
		t.Errorf("recorded %d bytes of a %d byte keyframe", bytes, sent)
	}
	frames := map[uint32][]uint16{}
	for len(sink.packets) > 0 {
		h := <-sink.packets
		frames[h.Timestamp] = append(frames[h.Timestamp], h.SequenceNumber)
	}
	for _, seqs := range frames {
		if seqs[0] == first {
			if got := seqs[len(seqs)-1]; got != last {
				t.Errorf("recorded packets %d-%d, frame has %d-%d", first, last, first, got)
			}
			return
		}
	}
	t.Errorf("no frame starts at packet %d", first)
}
