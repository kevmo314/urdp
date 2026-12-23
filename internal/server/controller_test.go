package server

import (
	"bytes"
	"encoding/json"
	"image"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/audio"
	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/input"
	"github.com/kevmo314/urdp/internal/vdev"
)

type companionInjector struct {
	*fakeInjector
	events chan string
}

func (f *companionInjector) Key(k input.Key, down bool) error {
	if k == input.Keys["ControlLeft"] {
		if down {
			f.events <- "ctrl down"
		} else {
			f.events <- "ctrl up"
		}
	}
	return nil
}
func (f *companionInjector) MouseButton(b int, down bool) error {
	if b == input.ButtonRight {
		if down {
			f.events <- "right down"
		} else {
			f.events <- "right up"
		}
	}
	return nil
}
func (f *companionInjector) Wheel(x, y int) error {
	if x == 0 && y == 1 {
		f.events <- "scroll"
	}
	return nil
}

func TestControllerOnly(t *testing.T) {
	pad := &rumblePad{&fakePad{states: make(chan vdev.GamepadState, 4)}, make(chan vdev.Rumble, 2)}
	inj := &companionInjector{&fakeInjector{}, make(chan string, 12)}
	s, ts := newTestServer(t, inj.fakeInjector, func(c *Config) {
		c.NewInjector = func() (input.Injector, error) { return inj, nil }
		c.OpenGamepad = func() (vdev.Gamepad, error) { return pad, nil }
		c.OpenSource = func(string) (capture.Source, error) { t.Error("opened capture"); return nil, capture.ErrNotFound }
		c.AudioKbps = 128
		c.OpenAudio = func() (audio.Source, error) { t.Error("opened audio"); return nil, capture.ErrNotFound }
	})
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	buttons, err := pc.CreateDataChannel("gamepad-buttons", nil)
	if err != nil {
		t.Fatal(err)
	}
	motion, err := pc.CreateDataChannel("gamepad", nil)
	if err != nil {
		t.Fatal(err)
	}
	control, err := pc.CreateDataChannel("input", nil)
	if err != nil {
		t.Fatal(err)
	}
	feedback := make(chan map[string]any, 2)
	buttons.OnMessage(func(m webrtc.DataChannelMessage) {
		var msg map[string]any
		if json.Unmarshal(m.Data, &msg) == nil {
			feedback <- msg
		}
	})
	messages := make(chan map[string]any, 16)
	control.OnMessage(func(m webrtc.DataChannelMessage) {
		var msg map[string]any
		if json.Unmarshal(m.Data, &msg) == nil {
			messages <- msg
		}
	})
	ready := make(chan struct{}, 3)
	for _, ch := range []*webrtc.DataChannel{motion, buttons, control} {
		ch.OnOpen(func() { ready <- struct{}{} })
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-done
	post := func(desc *webrtc.SessionDescription) *http.Response {
		body, _ := json.Marshal(desc)
		res, err := http.Post(ts.URL+"/api/offer?mode=controller", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	res := post(pc.LocalDescription())
	var answer webrtc.SessionDescription
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		t.Fatalf("answer: %s: %v", res.Status, err)
	}
	if strings.Contains(answer.SDP, "m=video") || strings.Contains(answer.SDP, "m=audio") {
		t.Fatal("controller received media")
	}
	if err := pc.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Fatal("channels did not open")
		}
	}
	s.mu.Lock()
	n := len(s.pipelines)
	s.mu.Unlock()
	if n != 0 {
		t.Fatalf("created %d pipelines", n)
	}
	for i, ch := range []*webrtc.DataChannel{buttons, motion} {
		msg := []string{`{"i":0,"seq":1,"edge":1,"b":[1]}`, `{"i":0,"seq":2,"edge":1,"b":[1],"a":[0.75]}`}[i]
		if err := ch.SendText(msg); err != nil {
			t.Fatal(err)
		}
		select {
		case st := <-pad.states:
			if st.Buttons[0] != 1 || st.Axes[0] != float64(i)*.75 {
				t.Fatal(st)
			}
		case <-time.After(time.Second):
			t.Fatal("gamepad input missing")
		}
	}
	pad.feedback <- vdev.Rumble{Strong: 123, Weak: 456}
	expectCursor(t, feedback, `{"t":"rumble","i":0,"strong":123,"weak":456}`)
	expectCursor(t, messages, `{"t":"targets","ids":[]}`)
	send := func(msg string) {
		t.Helper()
		if err := control.SendText(msg); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-inj.events:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing %s", want)
		}
	}
	// A data-only peer must never start a capture, even with a target request.
	send(`{"t":"target","c":"missing"}`)
	expectCursor(t, messages, `{"t":"notice","msg":"Host input or stream unavailable."}`)
	send(`{"t":"kd","c":"ControlLeft"}`)
	// Register an existing viewer without creating any media tracks.
	viewer := &session{p: &pipeline{id: "", src: capture.NewTestSource(320, 240)}}
	s.addCursorSession(viewer)
	expectCursor(t, messages, `{"t":"targets","ids":[""]}`)
	send(`{"t":"target","c":""}`)
	send(`{"t":"w","dy":100}`)
	expect("scroll")
	send(`{"t":"kd","c":"ControlLeft"}`)
	expect("ctrl down")
	send(`{"t":"reset"}`)
	expect("ctrl up")
	// The fast channel controls the same target.
	fast, err := pc.CreateDataChannel(fastInputLabel, nil)
	if err != nil {
		t.Fatal(err)
	}
	expectCursor(t, messages, fastInputReady)
	send(`{"t":"input-start"}`)
	if err := fast.SendText(`{"p":1,"s":1,"e":[{"t":"target","c":""},{"t":"kd","c":"ControlLeft"},{"t":"reset"}]}`); err != nil {
		t.Fatal(err)
	}
	expect("ctrl down")
	expect("ctrl up")
	send(`{"t":"target","c":""}`)
	send(`{"t":"d","x":0.75,"y":0.25,"b":2}`)
	expect("right down")
	inj.mu.Lock()
	last := inj.moves[len(inj.moves)-1]
	inj.mu.Unlock()
	if last != image.Pt(240, 60) {
		t.Fatalf("bad position %v", last)
	}
	s.removeCursorSession(viewer)
	expect("right up")
	expectCursor(t, messages, `{"t":"targets","ids":[]}`)
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	withVideo, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if res := post(&withVideo); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("accepted media offer: %s", res.Status)
	}
	pc.Close()
	select {
	case _, ok := <-pad.states:
		if ok {
			t.Fatal("unexpected state")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gamepad was not released")
	}
}
