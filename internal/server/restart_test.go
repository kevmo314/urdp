package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/input"
	"github.com/kevmo314/urdp/internal/vdev"
)

// restartViewer is a connected viewer with an input and a gamepad channel.
type restartViewer struct {
	t       *testing.T
	s       *Server
	url     string
	inj     *fakeInjector
	pc      *webrtc.PeerConnection
	dc, pad *webrtc.DataChannel
	token   string
}

func newRestartViewer(t *testing.T, opts ...func(*Config)) *restartViewer {
	t.Helper()
	v := &restartViewer{t: t, inj: &fakeInjector{}}
	var ts *httptest.Server
	v.s, ts = newTestServer(t, v.inj, opts...)
	v.url = ts.URL
	var err error
	check := func() {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	v.pc, err = webrtc.NewPeerConnection(webrtc.Configuration{})
	check()
	t.Cleanup(func() { v.pc.Close() })
	_, err = v.pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	check()
	v.dc, err = v.pc.CreateDataChannel("input", nil)
	check()
	v.pad, err = v.pc.CreateDataChannel("gamepad", nil)
	check()
	open := make(chan struct{}, 2)
	v.dc.OnOpen(func() { open <- struct{}{} })
	v.pad.OnOpen(func() { open <- struct{}{} })
	status, answer := v.post("/api/offer?source=test", v.offer(false), nil)
	if status != http.StatusOK || answer.Restart == "" {
		t.Fatalf("offer: %d, token %q", status, answer.Restart)
	}
	v.token = answer.Restart
	v.answer(answer)
	for range 2 {
		select {
		case <-open:
		case <-time.After(10 * time.Second):
			t.Fatal("data channels did not open")
		}
	}
	return v
}

func (v *restartViewer) offer(restart bool) string {
	v.t.Helper()
	offer, err := v.pc.CreateOffer(&webrtc.OfferOptions{ICERestart: restart})
	if err != nil {
		v.t.Fatal(err)
	}
	if err := v.pc.SetLocalDescription(offer); err != nil {
		v.t.Fatal(err)
	}
	<-webrtc.GatheringCompletePromise(v.pc)
	return v.pc.LocalDescription().SDP
}

func (v *restartViewer) answer(a viewerAnswer) {
	v.t.Helper()
	if err := v.pc.SetRemoteDescription(a.SessionDescription); err != nil {
		v.t.Fatal(err)
	}
}

func (v *restartViewer) post(path, sdp string, fields map[string]any) (int, viewerAnswer) {
	v.t.Helper()
	msg := map[string]any{"type": "offer", "sdp": sdp}
	maps.Copy(msg, fields)
	body, _ := json.Marshal(msg)
	res, err := http.Post(v.url+path, "application/json", bytes.NewReader(body))
	if err != nil {
		v.t.Fatal(err)
	}
	defer res.Body.Close()
	var answer viewerAnswer
	if res.StatusCode == http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
			v.t.Fatal(err)
		}
	}
	return res.StatusCode, answer
}

func (v *restartViewer) restart(sdp string, attempt int) (int, viewerAnswer) {
	v.t.Helper()
	fields := map[string]any{"restart": v.token}
	if attempt != 0 {
		fields["attempt"] = attempt
	}
	return v.post("/api/restart", sdp, fields)
}

func (v *restartViewer) send(dc *webrtc.DataChannel, msg string) {
	v.t.Helper()
	if err := dc.SendText(msg); err != nil {
		v.t.Fatal(err)
	}
}

func (v *restartViewer) session() *session {
	v.s.mu.Lock()
	defer v.s.mu.Unlock()
	for _, m := range v.s.streams {
		return m.viewer
	}
	v.t.Fatal("no session")
	return nil
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func (v *restartViewer) keys(want ...string) {
	v.t.Helper()
	got := func() []input.Key {
		v.inj.mu.Lock()
		defer v.inj.mu.Unlock()
		return slices.Clone(v.inj.keys)
	}
	waitFor(v.t, "keys", func() bool { return len(got()) >= len(want) })
	var keys []input.Key
	for _, k := range want {
		keys = append(keys, input.Keys[k])
	}
	if !slices.Equal(got(), keys) {
		v.t.Fatalf("key events %v, want %v", got(), keys)
	}
}

func TestICERestart(t *testing.T) {
	v := newRestartViewer(t)
	v.send(v.dc, `{"t":"kd","c":"KeyB"}`)
	v.keys("KeyB")

	// Stream IDs are public, so they must not work as tokens.
	v.s.mu.Lock()
	var id string
	for id = range v.s.streams {
	}
	v.s.mu.Unlock()
	for _, bad := range []string{"", "nope", id} {
		if status, _ := v.post("/api/restart", v.pc.LocalDescription().SDP, map[string]any{"restart": bad}); status != http.StatusNotFound {
			t.Errorf("token %q: %d", bad, status)
		}
	}
	res, err := http.Post(v.url+"/api/restart", "text/plain", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: %s", res.Status)
	}
	v.keys("KeyB")

	// Twice: the network may change again before the first one connects.
	for range 2 {
		status, answer := v.restart(v.offer(true), 0)
		if status != http.StatusOK {
			t.Fatalf("restart: %d", status)
		}
		v.answer(answer)
		time.Sleep(500 * time.Millisecond) // the host's minimum interval
	}
	v.keys("KeyB", "KeyB") // released
	v.send(v.dc, `{"t":"kd","c":"KeyC"}`)
	v.keys("KeyB", "KeyB", "KeyC")
	v.s.mu.Lock()
	defer v.s.mu.Unlock()
	if len(v.s.streams) != 1 || len(v.s.pipelines) != 1 {
		t.Errorf("%d streams and %d pipelines, want the original one", len(v.s.streams), len(v.s.pipelines))
	}
}

// Only ICE may change, or repeated offers could grow the session forever.
func TestRestartOnlyChangesICE(t *testing.T) {
	v := newRestartViewer(t)
	pc := v.session().pc
	before := len(pc.GetTransceivers())
	v.send(v.dc, `{"t":"kd","c":"KeyB"}`)
	v.keys("KeyB")
	candidate := func(i int) string {
		return fmt.Sprintf("a=candidate:%d 1 udp 2130706431 192.0.2.%d %d typ host\r\n", i, i%250+1, 1024+i)
	}
	same := v.pc.LocalDescription().SDP
	if status, _ := v.restart(same+candidate(1), 1); status != http.StatusConflict {
		t.Errorf("unchanged credentials: %d", status)
	}

	refuse := func(what, sdp string) {
		t.Helper()
		if status, _ := v.restart(sdp, 1); status != http.StatusConflict {
			t.Errorf("%s: %d", what, status)
		}
	}
	sdp := v.offer(true)
	// Pion reads the first section in the bundle. Changing another one isn't
	// a restart, and would add these candidates to the current path.
	i := strings.LastIndex(same, "a=ice-pwd:")
	refuse("only unused credentials changed", same[:i]+"a=ice-pwd:0123456789012345678901234\r\n"+candidate(1)+same[i+strings.Index(same[i:], "\r\n")+2:])
	refuse("no credentials", regexp.MustCompile(`a=ice-(ufrag|pwd):\S+\r\n`).ReplaceAllString(sdp, ""))
	refuse("no password", regexp.MustCompile(`a=ice-pwd:\S+\r\n`).ReplaceAllString(sdp, ""))
	for what, bad := range map[string]string{
		"short ufrag":     "a=ice-ufrag:abc\r\n",
		"long ufrag":      "a=ice-ufrag:" + strings.Repeat("a", 257) + "\r\n",
		"bad ufrag":       "a=ice-ufrag:abcd:efgh\r\n",
		"short password":  "a=ice-pwd:" + strings.Repeat("a", 21) + "\r\n",
		"long password":   "a=ice-pwd:" + strings.Repeat("a", 257) + "\r\n",
		"spaced password": "a=ice-pwd:" + strings.Repeat("a ", 20) + "\r\n",
	} {
		name, _, _ := strings.Cut(bad, ":")
		refuse(what, regexp.MustCompile(name+`:\S+\r\n`).ReplaceAllString(sdp, bad))
	}
	video := sdp[strings.Index(sdp, "m=video"):]
	if end := strings.Index(video[1:], "m="); end >= 0 {
		video = video[:end+1]
	}
	extra := sdp + regexp.MustCompile(`a=mid:\S+`).ReplaceAllString(video, "a=mid:extra")
	refuse("added media", extra)
	// None of that touched the session.
	v.keys("KeyB")
	sess := v.session()
	v.s.cursorMu.Lock()
	if sess.cursorPaused {
		t.Error("a refused restart paused companions")
	}
	v.s.cursorMu.Unlock()
	if st := pc.ConnectionState(); st != webrtc.PeerConnectionStateConnected {
		t.Errorf("connection is %s after refused restarts", st)
	}

	// Renaming a section would add one too, so its name is ignored. Extra
	// and invalid candidates are left out.
	var many strings.Builder
	many.WriteString("a=candidate:nonsense\r\n")
	for i := range 500 {
		many.WriteString(candidate(i))
	}
	renamed := strings.Replace(sdp, "a=mid:0\r\n", "a=mid:0\r\n"+many.String(), 1)
	renamed = strings.Replace(renamed, "a=mid:1\r\n", "a=mid:other\r\n", 1)
	status, answer := v.restart(renamed, 3)
	if status != http.StatusOK {
		t.Fatalf("restart: %d", status)
	}
	if n := strings.Count(pc.CurrentRemoteDescription().SDP, "a=candidate:"); n > 64 {
		t.Errorf("%d candidates", n)
	}
	// A repeat, as when the reply is slow, gets the same answer.
	if status, again := v.restart(renamed, 3); status != http.StatusOK || again.SDP != answer.SDP {
		t.Errorf("repeat: %d, same answer %v", status, again.SDP == answer.SDP)
	}
	v.answer(answer)
	next := v.offer(true)
	sess.restartMu.Lock()
	sess.lastRestart = time.Now()
	sess.restartMu.Unlock()
	if status, _ := v.restart(next, 4); status != http.StatusTooManyRequests {
		t.Errorf("immediate second restart: %d", status)
	}
	ready := func() {
		sess.restartMu.Lock()
		sess.lastRestart = time.Time{}
		sess.restartMu.Unlock()
	}
	ready()
	status, answer = v.restart(next, 4)
	if status != http.StatusOK {
		t.Fatalf("restart after waiting: %d", status)
	}
	v.answer(answer)
	waitFor(t, "connection", func() bool { return sess.restartingSince.Load() == 0 })
	ready()
	sess.restartingSince.Store(time.Now().Add(-time.Minute).UnixMilli())
	if status, _ := v.restart(v.offer(true), 5); status != http.StatusConflict {
		t.Errorf("restart of a session that can't connect: %d", status)
	}
	if n := len(pc.GetTransceivers()); n != before {
		t.Errorf("%d transceivers, had %d", n, before)
	}
}

// The host may not have noticed the silence that made the viewer restart.
// See TestInputStream* for events on the ordered stream.
func TestRestartLetsGo(t *testing.T) {
	pad := &fakePad{states: make(chan vdev.GamepadState, 16)}
	v := newRestartViewer(t, func(c *Config) { c.OpenGamepad = func() (vdev.Gamepad, error) { return pad, nil } })
	held := func(want float64) {
		t.Helper()
		select {
		case st := <-pad.states:
			if st.Buttons[0] != want {
				t.Fatalf("pad button %v, want %v", st.Buttons[0], want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no pad update to %v", want)
		}
	}
	v.send(v.dc, `{"t":"kd","c":"KeyA"}`)
	v.keys("KeyA")
	v.send(v.pad, `{"i":0,"seq":1,"b":[1]}`)
	held(1)

	status, answer := v.restart(v.offer(true), 1)
	if status != http.StatusOK {
		t.Fatalf("restart: %d", status)
	}
	v.keys("KeyA", "KeyA")
	held(0)
	// The old path's last report comes late.
	v.s.pathChanged(v.session())
	if v.session().restartingSince.Load() == 0 {
		t.Error("the old path ended the restart")
	}
	v.s.cursorMu.Lock()
	paused := v.session().cursorPaused
	v.s.cursorMu.Unlock()
	if !paused {
		t.Error("companions still control a desktop nobody sees")
	}

	v.answer(answer)
	v.send(v.pad, `{"i":0,"seq":2,"b":[1]}`) // from before the restart
	v.send(v.pad, `{"i":0,"seq":3,"restart":1,"b":[0.25]}`)
	held(0.25)
	waitFor(t, "companions to resume", func() bool {
		v.s.cursorMu.Lock()
		defer v.s.cursorMu.Unlock()
		return !v.session().cursorPaused
	})
}

// A STUN server that stops answering must not cost the viewer its session.
func TestRestartWithDeadSTUN(t *testing.T) {
	stun, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stun.Close()
	v := newRestartViewer(t, func(c *Config) {
		c.ICEServers = []webrtc.ICEServer{{URLs: []string{"stun:" + stun.LocalAddr().String()}}}
	})
	start := time.Now()
	status, answer := v.restart(v.offer(true), 1)
	if status != http.StatusOK {
		t.Fatalf("restart: %d", status)
	}
	if d := time.Since(start); d > gatherTimeout+time.Second {
		t.Errorf("answered after %v", d)
	}
	v.answer(answer)
	sess := v.session()
	waitFor(t, "connection", func() bool { return sess.restartingSince.Load() == 0 })
	v.send(v.dc, `{"t":"kd","c":"KeyA"}`)
	v.keys("KeyA")
}
