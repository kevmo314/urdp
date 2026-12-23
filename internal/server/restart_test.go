package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestICERestart(t *testing.T) {
	inj := &fakeInjector{}
	s, ts := newTestServer(t, inj)
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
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
	open := make(chan struct{})
	dc.OnOpen(func() { close(open) })

	// post sends a new local offer and returns the status and answer.
	post := func(path, token string, restart bool) (int, viewerAnswer) {
		t.Helper()
		offer, err := pc.CreateOffer(&webrtc.OfferOptions{ICERestart: restart})
		if err != nil {
			t.Fatal(err)
		}
		if err := pc.SetLocalDescription(offer); err != nil {
			t.Fatal(err)
		}
		<-webrtc.GatheringCompletePromise(pc)
		body, _ := json.Marshal(viewerAnswer{*pc.LocalDescription(), token, nil})
		res, err := http.Post(ts.URL+path, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var answer viewerAnswer
		if res.StatusCode == http.StatusOK {
			if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
				t.Fatal(err)
			}
		}
		return res.StatusCode, answer
	}
	keys := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			inj.mu.Lock()
			got := len(inj.keys)
			inj.mu.Unlock()
			if got == n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d key events, want %d", got, n)
			}
		}
	}

	status, answer := post("/api/offer?source=test", "", false)
	if status != http.StatusOK || answer.Restart == "" {
		t.Fatalf("offer: %d, token %q", status, answer.Restart)
	}
	token := answer.Restart
	if err := pc.SetRemoteDescription(answer.SessionDescription); err != nil {
		t.Fatal(err)
	}
	select {
	case <-open:
	case <-time.After(10 * time.Second):
		t.Fatal("data channel did not open")
	}
	if err := dc.SendText(`{"t":"kd","c":"KeyB"}`); err != nil {
		t.Fatal(err)
	}
	keys(1)

	// Stream IDs are public, so they must not work as tokens.
	s.mu.Lock()
	var id string
	for id = range s.streams {
	}
	s.mu.Unlock()
	for _, bad := range []string{"", "nope", id} {
		body, _ := json.Marshal(viewerAnswer{*pc.LocalDescription(), bad, nil})
		res, err := http.Post(ts.URL+"/api/restart", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("token %q: %s", bad, res.Status)
		}
	}
	res, err := http.Post(ts.URL+"/api/restart", "text/plain", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: %s", res.Status)
	}
	keys(1)

	// Twice: the network may change again before the first one connects.
	for range 2 {
		if status, answer = post("/api/restart", token, true); status != http.StatusOK {
			t.Fatalf("restart: %d", status)
		}
		if err := pc.SetRemoteDescription(answer.SessionDescription); err != nil {
			t.Fatal(err)
		}
	}
	keys(2) // released
	if err := dc.SendText(`{"t":"kd","c":"KeyC"}`); err != nil {
		t.Fatal(err)
	}
	keys(3)
	s.mu.Lock()
	streams, pipelines := len(s.streams), len(s.pipelines)
	s.mu.Unlock()
	if streams != 1 || pipelines != 1 {
		t.Errorf("%d streams and %d pipelines, want the original one", streams, pipelines)
	}
}
