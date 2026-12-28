package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/kevmo314/urdp/internal/audio"
	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
	"github.com/kevmo314/urdp/internal/input"
	"github.com/kevmo314/urdp/internal/vdev"
)

type fakeInjector struct {
	mu    sync.Mutex
	moves []image.Point
	keys  []input.Key
}

func (f *fakeInjector) MouseMove(x, y int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, image.Pt(x, y))
	return nil
}
func (f *fakeInjector) MouseButton(int, bool) error { return nil }
func (f *fakeInjector) Wheel(int, int) error        { return nil }
func (f *fakeInjector) Key(k input.Key, down bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, k)
	return nil
}
func (f *fakeInjector) Focus(uint64) error { return nil }
func (f *fakeInjector) Close() error       { return nil }

// toneSource yields a real-time paced 440Hz tone.
type toneSource struct{ n int }

func (s *toneSource) Read(buf []int16) error {
	time.Sleep(audio.FrameMs * time.Millisecond)
	for i := 0; i < len(buf); i += audio.Channels {
		v := int16(8000 * math.Sin(2*math.Pi*440*float64(s.n)/audio.SampleRate))
		buf[i], buf[i+1] = v, v
		s.n++
	}
	return nil
}
func (s *toneSource) Close() error { return nil }

func newTestServer(t *testing.T, inj *fakeInjector, opts ...func(*Config)) (*Server, *httptest.Server) {
	t.Helper()
	cfg := Config{
		Encoder:     encoder.Options{FPS: 30},
		WatchCursor: func(context.Context, func(capture.Cursor)) error { return nil },
		OpenSource:  func(string) (capture.Source, error) { return capture.NewTestSource(320, 240), nil },
		ListWindows: func() ([]capture.Window, error) {
			return []capture.Window{{ID: 0x1234, Title: "x", Width: 1, Height: 1}}, nil
		},
		NewInjector: func() (input.Injector, error) { return inj, nil },
		OpenAudio:   func() (audio.Source, error) { return nil, errors.New("no audio in tests") },
	}
	for _, o := range opts {
		o(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, ts
}

func TestStreamAndInput(t *testing.T) {
	inj := &fakeInjector{}
	s, ts := newTestServer(t, inj)

	// Mirror Chrome, which offers the playout-delay extension.
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	dc, err := pc.CreateDataChannel("input", nil)
	if err != nil {
		t.Fatal(err)
	}

	gotIDR := make(chan struct{})
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var h264 codecs.H264Packet
		var frame []byte
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			b, err := h264.Unmarshal(pkt.Payload)
			if err != nil {
				continue
			}
			frame = append(frame, b...)
			if pkt.Marker {
				// nal_ref_idc varies by encoder; IDR is NAL type 5.
				for _, nal := range bytes.Split(frame, []byte{0, 0, 1})[1:] {
					if len(nal) > 0 && nal[0]&31 == 5 {
						close(gotIDR)
						return
					}
				}
				frame = frame[:0]
			}
		}
	})
	dcOpen := make(chan struct{})
	dc.OnOpen(func() { close(dcOpen) })
	zero, unordered := uint16(0), false
	fast, err := pc.CreateDataChannel(fastInputLabel, &webrtc.DataChannelInit{Ordered: &unordered, MaxRetransmits: &zero})
	if err != nil {
		t.Fatal(err)
	}
	fastReady, acks := make(chan struct{}), make(chan string, 4)
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if string(m.Data) == fastInputReady {
			close(fastReady)
		}
	})
	fast.OnMessage(func(m webrtc.DataChannelMessage) { acks <- string(m.Data) })

	offer, _ := pc.CreateOffer(nil)
	done := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-done
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(ts.URL+"/api/offer?source=test", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("offer: %s", res.Status)
	}
	var answer webrtc.SessionDescription
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains([]byte(answer.SDP), []byte(PlayoutDelayURI)) {
		t.Error("answer does not negotiate playout-delay extension")
	}
	if err := pc.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}

	select {
	case <-gotIDR:
	case <-time.After(10 * time.Second):
		t.Fatal("no IDR frame received")
	}
	select {
	case <-dcOpen:
	case <-time.After(5 * time.Second):
		t.Fatal("data channel did not open")
	}
	dc.SendText(`{"t":"m","x":1,"y":1}`)
	dc.SendText(`{"t":"kd","c":"KeyB"}`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		inj.mu.Lock()
		n, k := len(inj.moves), len(inj.keys)
		var last image.Point
		if n > 0 {
			last = inj.moves[n-1]
		}
		inj.mu.Unlock()
		if n > 0 && k > 0 {
			if last != image.Pt(319, 239) {
				t.Errorf("move = %v, want (319,239)", last)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input not delivered")
		}
		time.Sleep(10 * time.Millisecond)
	}

	select {
	case <-fastReady:
	case <-time.After(5 * time.Second):
		t.Fatal("fast input not offered")
	}
	dc.SendText(`{"t":"input-start"}`)
	for i := range 2 {
		fast.SendText(`{"p":7,"s":1,"e":[{"t":"kd","c":"KeyC"}]}`)
		select {
		case ack := <-acks:
			// The first can overtake input-start.
			if ack != `{"p":7,"ack":1}` && (i > 0 || ack != `{"p":7,"ack":0}`) {
				t.Errorf("ack %s", ack)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("fast input not acknowledged")
		}
	}
	inj.mu.Lock()
	if n := len(inj.keys); n != 2 { // KeyB above and one KeyC
		t.Errorf("%d key events, want 2", n)
	}
	inj.mu.Unlock()

	s.mu.Lock()
	viewers := s.pipelines["test@H264"].refs
	s.mu.Unlock()
	if viewers != 1 {
		t.Errorf("viewers = %d, want 1", viewers)
	}
	pc.Close()
	deadline = time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		n := len(s.pipelines)
		s.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pipeline not released after viewer left")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestWindowsAPI(t *testing.T) {
	_, ts := newTestServer(t, &fakeInjector{})
	res, err := http.Get(ts.URL + "/api/windows")
	if err != nil {
		t.Fatal(err)
	}
	var wins []struct {
		ID   uint64 `json:"id"`
		Path string `json:"path"`
	}
	if err := json.NewDecoder(res.Body).Decode(&wins); err != nil {
		t.Fatal(err)
	}
	if len(wins) != 1 || wins[0].Path != "/0x1234" {
		t.Fatalf("windows = %+v", wins)
	}
}

func TestAudio(t *testing.T) {
	for _, red := range []bool{false, true} {
		t.Run(fmt.Sprintf("red=%v", red), func(t *testing.T) { testAudio(t, red) })
	}
}

// testAudio receives the host's audio as plain Opus, or as RED when the
// client offers it (with the previous frames riding along).
func testAudio(t *testing.T, red bool) {
	_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
		c.AudioKbps = 64
		c.OpenAudio = func() (audio.Source, error) { return &toneSource{}, nil }
	})
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if red {
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: redCapability, PayloadType: redPayloadType}, webrtc.RTPCodecTypeAudio); err != nil {
			t.Fatal(err)
		}
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	for _, k := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		if _, err := pc.AddTransceiverFromKind(k, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
	}
	got := make(chan string, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() != webrtc.RTPCodecTypeAudio {
			return
		}
		n, redundant := 0, 0
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			payload := pkt.Payload
			if strings.EqualFold(tr.Codec().MimeType, "audio/red") {
				if len(payload) > 0 && payload[0]&0x80 != 0 {
					redundant++
				}
				if payload, err = redPrimary(payload); err != nil {
					got <- "bad RED payload: " + err.Error()
					return
				}
			}
			// A 440Hz tone needs real payload, not Opus DTX/silence frames.
			if len(payload) > 20 {
				n++
			}
			if n == 50 {
				got <- fmt.Sprintf("%s redundant=%v", strings.ToLower(tr.Codec().MimeType), redundant > 40)
				return
			}
		}
	})
	offer, _ := pc.CreateOffer(nil)
	done := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-done
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(ts.URL+"/api/offer", "application/json", bytes.NewReader(body))
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("offer: %v %v", err, res.Status)
	}
	var answer webrtc.SessionDescription
	json.NewDecoder(res.Body).Decode(&answer)
	if err := pc.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	want := "audio/opus redundant=false"
	if red {
		want = "audio/red redundant=true"
	}
	select {
	case g := <-got:
		if g != want {
			t.Errorf("got %s, want %s", g, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no audio received")
	}
}

func TestRequestFiltering(t *testing.T) {
	s, _ := newTestServer(t, &fakeInjector{}, func(c *Config) { c.AllowedHosts = []string{"desk.example.com"} })
	cases := []struct {
		host, fetchSite string
		want            bool
	}{
		{"localhost:8000", "", true},
		{"127.0.0.1:8000", "same-origin", true},
		{"[::1]:8000", "none", true},
		{"192.168.1.5:8000", "", true},
		{"desk.example.com:8000", "", true},
		{"evil.example.com:8000", "", false}, // DNS rebinding
		{"localhost:8000", "cross-site", false},
		{"localhost:8000", "same-site", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/api/windows", nil)
		r.Host = c.host
		if c.fetchSite != "" {
			r.Header.Set("Sec-Fetch-Site", c.fetchSite)
		}
		if got := s.allowedRequest(r); got != c.want {
			t.Errorf("host %q site %q: allowed=%v, want %v", c.host, c.fetchSite, got, c.want)
		}
	}
	// Offers must be JSON, which cross-origin pages can't send without a preflight.
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/offer", strings.NewReader("{}"))
	r.Host = "localhost"
	s.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain offer: status %d, want 415", w.Code)
	}
}

func TestListingAPIs(t *testing.T) {
	_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
		c.ListDisplays = func() ([]capture.Display, error) {
			return []capture.Display{{Index: 1, Width: 1920, Height: 1080, Primary: true}, {Index: 2, X: 1920, Width: 1280, Height: 1024}}, nil
		}
		c.WindowIcon = func(id uint64, size int) (image.Image, error) {
			if id != 0x1234 {
				return nil, capture.ErrNotFound
			}
			return image.NewNRGBA(image.Rect(0, 0, size, size)), nil
		}
	})
	var ds []struct{ Path string }
	res, err := http.Get(ts.URL + "/api/displays")
	if err != nil {
		t.Fatal(err)
	}
	json.NewDecoder(res.Body).Decode(&ds)
	if len(ds) != 2 || ds[1].Path != "/display2" {
		t.Errorf("displays = %+v", ds)
	}
	res, err = http.Get(ts.URL + "/api/windows/0x1234/icon?size=48")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(res.Body)
	if err != nil || img.Bounds().Dx() != 48 {
		t.Errorf("icon: %v %v", img, err)
	}
	if res, _ := http.Get(ts.URL + "/api/windows/0x99/icon"); res.StatusCode != 404 {
		t.Errorf("missing icon status %d", res.StatusCode)
	}
}

type fakeMic struct{ samples chan int }

func (m *fakeMic) Write(pcm []int16) error {
	select {
	case m.samples <- len(pcm):
	default:
	}
	return nil
}
func (m *fakeMic) Close() error { return nil }

type fakePad struct{ states chan vdev.GamepadState }

func (p *fakePad) Update(s vdev.GamepadState) error { p.states <- s; return nil }
func (p *fakePad) Close() error                     { close(p.states); return nil }

func TestViewerDevices(t *testing.T) {
	mic := &fakeMic{samples: make(chan int, 1)}
	pad := &rumblePad{&fakePad{states: make(chan vdev.GamepadState, 4)}, make(chan vdev.Rumble, 2)}
	_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
		c.OpenMicrophone = func() (vdev.Microphone, error) { return mic, nil }
		c.OpenGamepad = func() (vdev.Gamepad, error) { return pad, nil }
	})
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	micTrack, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus}, "mic", "viewer")
	if _, err := pc.AddTrack(micTrack); err != nil {
		t.Fatal(err)
	}
	control, err := pc.CreateDataChannel("input", nil)
	if err != nil {
		t.Fatal(err)
	}
	motors := make(chan vdev.Rumble, 2)
	control.OnMessage(func(msg webrtc.DataChannelMessage) {
		var m struct {
			T            string
			I            int
			Strong, Weak uint16
		}
		if json.Unmarshal(msg.Data, &m) == nil && m.T == "rumble" && m.I == 2 {
			motors <- vdev.Rumble{Strong: m.Strong, Weak: m.Weak}
		}
	})
	ready := make(chan struct{})
	control.OnOpen(func() { close(ready) })
	dc, _ := pc.CreateDataChannel("gamepad", nil)
	buttons, err := pc.CreateDataChannel("gamepad-buttons", nil)
	if err != nil {
		t.Fatal(err)
	}
	buttonsOpen := make(chan struct{})
	buttons.OnOpen(func() { close(buttonsOpen) })
	opened := make(chan struct{})
	dc.OnOpen(func() { close(opened) })

	offer, _ := pc.CreateOffer(nil)
	done := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-done
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(ts.URL+"/api/offer", "application/json", bytes.NewReader(body))
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("offer: %v %v", err, res.Status)
	}
	var answer webrtc.SessionDescription
	json.NewDecoder(res.Body).Decode(&answer)
	if err := pc.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}

	enc, _ := audio.NewOpusEncoder(64000)
	defer enc.Close()
	pcm := make([]int16, audio.FrameSamples*audio.Channels)
	pkt := make([]byte, 1500)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			n, _ := enc.Encode(pcm, pkt)
			micTrack.WriteSample(media.Sample{Data: pkt[:n], Duration: 10 * time.Millisecond})
		}
	}()
	select {
	case n := <-mic.samples:
		if n != audio.FrameSamples*audio.Channels {
			t.Errorf("mic got %d samples per write, want %d", n, audio.FrameSamples*audio.Channels)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("viewer microphone audio never reached the virtual mic")
	}

	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("gamepad channel did not open")
	}
	ack := make(chan string, 1)
	dc.OnMessage(func(m webrtc.DataChannelMessage) { ack <- string(m.Data) })
	dc.SendText(`{"i":2,"probe":44,"b":[1,0,0,0,0,0,0,0.5],"a":[0.25,-1,0,0]}`)
	select {
	case st := <-pad.states:
		if st.Buttons[0] != 1 || st.Buttons[7] != 0.5 || st.Axes[0] != 0.25 || st.Axes[1] != -1 {
			t.Errorf("gamepad state %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gamepad state not delivered")
	}
	select {
	case got := <-ack:
		if got != `{"padAck":44}` {
			t.Errorf("unexpected gamepad ack %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("applied gamepad update not acknowledged")
	}
	select {
	case <-buttonsOpen:
	case <-time.After(5 * time.Second):
		t.Fatal("reliable gamepad channel did not open")
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("control channel did not open")
	}
	for _, want := range []vdev.Rumble{{Strong: 512, Weak: 65535}, {}} {
		pad.feedback <- want
		select {
		case got := <-motors:
			if got != want {
				t.Fatalf("rumble %v, want %v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing rumble")
		}
	}
	buttons.SendText(`{"i":2,"seq":1,"edge":1,"gone":true}`)
	select {
	case _, ok := <-pad.states:
		if ok {
			t.Error("unexpected update after unplug")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gamepad not closed on unplug")
	}
}

func TestChooseCodec(t *testing.T) {
	s, _ := newTestServer(t, &fakeInjector{})
	offer := "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\n" +
		"m=video 9 UDP/TLS/RTP/SAVPF 96 102 45\r\na=rtpmap:96 VP8/90000\r\na=rtpmap:102 H264/90000\r\na=rtpmap:45 AV1/90000\r\n" +
		"m=video 9 UDP/TLS/RTP/SAVPF 98\r\na=rtpmap:98 VP9/90000\r\n"
	if got := offeredVideoCodecs(offer); !slices.Equal(got, []string{"VP8", "H264", "AV1"}) {
		t.Fatalf("offered = %v", got)
	}
	if c := s.selectVideo("", offeredVideoCodecs(offer), false, true).codec; c != encoder.H264 {
		t.Errorf("default = %s, want H264", c)
	}
	// Requests for codecs the host can't encode (or the browser didn't
	// offer) fall back to the preference order.
	if c := s.selectVideo("vp9", offeredVideoCodecs(offer), false, true).codec; c != encoder.H264 {
		t.Errorf("unavailable request = %s, want H264", c)
	}
}

// The full route set (web UI included) must register without conflicts.
func TestRoutesWithWebUI(t *testing.T) {
	_, ts := newTestServer(t, &fakeInjector{}, func(c *Config) {
		c.WebFS = fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
	})
	res, err := http.Get(ts.URL + "/0x1234")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("index for a window path: %v %v", err, res.Status)
	}
	res, err = http.Post(ts.URL+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil || res.StatusCode == 404 {
		t.Fatalf("mcp endpoint missing: %v %v", err, res.Status)
	}
}

func TestVideoProfiles(t *testing.T) {
	offer := "m=video 9 UDP/TLS/RTP/SAVPF 96 97 98 99 100\r\n" +
		"a=fmtp:96 level-id=120;profile-id=2\r\na=rtpmap:96 H265/90000\r\n" +
		"a=rtpmap:97 VP9/90000\r\na=fmtp:97 profile-id=0\r\n" +
		"a=rtpmap:98 VP9/90000\r\na=fmtp:98 profile-id=2\r\n" +
		"a=rtpmap:99 AV1/90000\r\na=fmtp:99 profile=0\r\n" +
		"a=rtpmap:100 VP9/90000\r\na=fmtp:100 profile-id=3\r\n" +
		"a=rtpmap:101 H265/90000\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=fmtp:96 profile-id=1\r\n"
	offered := offeredVideoCodecs(offer)
	if !slices.Equal(offered, []string{"H265-10", "VP9", "VP9-10", "AV1"}) {
		t.Fatal(offered)
	}
	s, _ := newTestServer(t, &fakeInjector{})
	for _, c := range encoder.Codecs(encoder.Options{TenBit: true}) {
		if c == encoder.AV1 {
			if s.selectVideo("av1", offered, false, true).ten || !s.selectVideo("av1", []string{"AV1", "AV1-10"}, true, true).ten {
				t.Fatal("AV1 requires explicit depth support")
			}
			continue
		}
		if got := s.selectVideo(string(c), offered, false, true); !got.ten || got.rtp().fmtp != "profile-id=2" {
			t.Fatal(got)
		}
		if got := s.selectVideo(string(c), offered, false, false); got.ten || got.codec == encoder.H265 {
			t.Fatal(got)
		}
	}
}

func TestTenBitWebRTC(t *testing.T) {
	opts := encoder.Options{Backend: "software", TenBit: true}
	if !slices.Contains(encoder.Codecs(opts), encoder.VP9) {
		t.Skip("no VP9 profile 2")
	}
	s, _ := newTestServer(t, &fakeInjector{}, func(c *Config) { c.Encoder.Backend = "software" })
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	_, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { received <- tr.Codec().SDPFmtpLine })
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	answer, err := s.negotiate(false, "", *pc.LocalDescription(), "VP9", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetRemoteDescription(answer.SessionDescription); err != nil {
		t.Fatal(err)
	}
	select {
	case fmtp := <-received:
		if !strings.Contains(fmtp, "profile-id=2") {
			t.Fatal(fmtp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no profile 2 video")
	}
}

func TestHEVCMain10Probe(t *testing.T) {
	for _, tc := range []struct {
		data []byte
		want bool
	}{
		{[]byte{0, 0, 0, 1, 64, 1, 0, 0, 0, 1, 66, 1, 1, 2}, true},
		{[]byte{0, 0, 1, 66, 1, 1, 1}, false},
		{[]byte{0, 0, 1, 66, 1}, false},
	} {
		if hevcMain10(tc.data) != tc.want {
			t.Errorf("SPS %x", tc.data)
		}
	}
}

func TestFullChromaNegotiation(t *testing.T) {
	s := &Server{}
	offered := []string{"AV1-444", "AV1"}
	if s.selectVideo("AV1", offered, false, true).full {
		t.Fatal("WebRTC must not select High profile")
	}
	if !slices.Contains(encoder.Codecs(encoder.Options{FullChroma: true}), encoder.AV1) {
		t.Skip("no 444 backend")
	}
	if got := s.selectVideo("AV1", offered, true, true).name(); got != "AV1-444" {
		t.Fatal(got)
	}
	s.cfg.Encoder.Backend = "hardware"
	if got := s.selectVideo("AV1", offered, true, true); got.full {
		t.Fatal("software-only profile selected in hardware mode")
	}
}
