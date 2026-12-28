package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
)

// offerLink connects a viewer that wants video in a data channel.
func offerLink(t *testing.T, base string, onVideo func(*webrtc.DataChannel, []byte)) (*webrtc.PeerConnection, *linkAnswer) {
	t.Helper()
	return offerLinkCodecs(t, base, "codec=h264&decodes=H264", onVideo)
}

func offerLinkCodecs(t *testing.T, base, query string, onVideo func(*webrtc.DataChannel, []byte)) (*webrtc.PeerConnection, *linkAnswer) {
	t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	unordered, none := false, uint16(0)
	dc, err := pc.CreateDataChannel(videoChannelLabel, &webrtc.DataChannelInit{Ordered: &unordered, MaxRetransmits: &none})
	if err != nil {
		t.Fatal(err)
	}
	dc.OnMessage(func(m webrtc.DataChannelMessage) { onVideo(dc, m.Data) })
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
	res, err := http.Post(base+"/api/offer?"+query+"&transport=dc", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var answer struct {
		webrtc.SessionDescription
		Link *linkAnswer
	}
	if err := json.Unmarshal(b, &answer); err != nil || answer.Link == nil {
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	if err := pc.SetRemoteDescription(answer.SessionDescription); err != nil {
		t.Fatal(err)
	}
	return pc, answer.Link
}

func TestLinkDataChannel(t *testing.T) {
	_, ts := newTestServer(t, &fakeInjector{})
	got := make(chan []byte, 1)
	_, answer := offerLink(t, ts.URL, func(_ *webrtc.DataChannel, b []byte) {
		select {
		case got <- b:
		default:
		}
	})
	if answer.Codec != "H264" {
		t.Errorf("answer %+v", answer)
	}
	select {
	case b := <-got:
		if len(b) <= linkHeader || b[0] != msgFrame || b[1] != 1 {
			t.Errorf("first datagram % x", b[:min(len(b), linkHeader)])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no video")
	}
}

// Whatever a viewer sends on its channels, the host and other viewers go on.
func TestLinkHostileViewer(t *testing.T) {
	s, ts := newTestServer(t, &fakeInjector{})
	got := make(chan struct{}, 100)
	pc, _ := offerLink(t, ts.URL, func(dc *webrtc.DataChannel, _ []byte) {
		for _, n := range []int{0, 1, feedbackHeader, 2000} {
			b := make([]byte, n)
			if n > 0 {
				b[0] = msgFeedback
			}
			_ = dc.Send(b)
		}
		select {
		case got <- struct{}{}:
		default:
		}
	})
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("no video")
	}
	// Another channel of the same name must not end the first one.
	second, err := pc.CreateDataChannel(videoChannelLabel, nil)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	second.OnClose(func() { close(closed) })
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("second video channel accepted")
	}
	for len(got) > 0 {
		<-got
	}
	s.mu.Lock()
	for _, p := range s.pipelines {
		p.link.mu.Lock()
		p.link.needKey = true
		p.link.mu.Unlock()
	}
	s.mu.Unlock()
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("video stopped")
	}
	// Leaving ends the stream and its pipeline.
	_ = pc.Close()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.pipelines) + len(s.streams)
		s.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stream outlived its viewer")
		}
	}
}

// A viewer that stops reading mid-frame leaves a bounded amount queued in
// the real data channel, and the frame is given up.
func TestLinkStalledReader(t *testing.T) {
	s, ts := newTestServer(t, &fakeInjector{})
	started, block := make(chan struct{}, 1), make(chan struct{})
	defer close(block)
	offerLink(t, ts.URL, func(*webrtc.DataChannel, []byte) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-block
	})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("no video")
	}
	var l *frameLink
	s.mu.Lock()
	for _, p := range s.pipelines {
		l = p.link
	}
	s.mu.Unlock()
	peak := 0
	for range 5 {
		l.plan(false, true)
		if err := l.send(make([]byte, 4<<20), true, false, time.Now()); err != nil {
			t.Fatal(err)
		}
		peak = max(peak, l.conn.Backlog())
	}
	if peak < maxBacklog/2 || peak > maxBacklog+maxDatagram {
		t.Errorf("up to %d bytes queued", peak)
	}
	if l.ready() {
		t.Error("still capturing")
	}
}

func TestLinkRequestErrors(t *testing.T) {
	s, _ := newTestServer(t, &fakeInjector{})
	if s.selectVideo("", []string{"H265x"}, true, true).codec != "" {
		t.Error("chose a codec the viewer can't decode")
	}
	r, _ := http.NewRequest("POST", "/api/offer?transport=tcp", strings.NewReader("{}"))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/json")
	w := &statusRecorder{header: http.Header{}}
	s.ServeHTTP(w, r)
	if w.status != http.StatusBadRequest {
		t.Errorf("unknown transport: status %d", w.status)
	}
}

type statusRecorder struct {
	header http.Header
	status int
}

func (r *statusRecorder) Header() http.Header         { return r.header }
func (r *statusRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *statusRecorder) WriteHeader(s int)           { r.status = s }

func TestLinkTenBitAV1(t *testing.T) {
	if !slices.Contains(encoder.Codecs(encoder.Options{Backend: "software", TenBit: true}), encoder.AV1) {
		t.Skip("no 10-bit AV1")
	}
	for _, want := range []string{"AV1-10", "AV1"} {
		t.Run(want, func(t *testing.T) {
			first := true
			_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
				c.Encoder.Backend = "software"
				c.OpenSource = func(string) (capture.Source, error) {
					// Simulate a failed hardware probe with a size below the encoder minimum.
					if want == "AV1" && first {
						first = false
						return capture.NewTestSource(8, 8), nil
					}
					return capture.NewTestSource(320, 180), nil
				}
			})
			got := make(chan struct{}, 1)
			_, answer := offerLinkCodecs(t, ts.URL, "codec=av1&decodes=AV1,AV1-10", func(_ *webrtc.DataChannel, b []byte) {
				if len(b) > linkHeader && b[0] == msgFrame && b[1] == 1 {
					select {
					case got <- struct{}{}:
					default:
					}
				}
			})
			if answer.Codec != want {
				t.Fatal(answer.Codec)
			}
			select {
			case <-got:
			case <-time.After(5 * time.Second):
				t.Fatal("no AV1 keyframe")
			}
		})
	}
}
