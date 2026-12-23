package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/input"
)

type fakeChannel struct {
	state  webrtc.DataChannelState
	sent   []string
	closed int
	queued uint64
}

func (c *fakeChannel) BufferedAmount() uint64 { return c.queued }

func (c *fakeChannel) ReadyState() webrtc.DataChannelState { return c.state }
func (c *fakeChannel) SendText(m string) error {
	if c.state != webrtc.DataChannelStateOpen {
		return webrtc.ErrDataChannelNotOpen
	}
	c.sent = append(c.sent, m)
	return nil
}
func (c *fakeChannel) Close() error {
	c.closed++
	c.state = webrtc.DataChannelStateClosed
	return nil
}

type streamHarness struct {
	inputStream
	lock          sync.Mutex
	control, data *fakeChannel
	log           []string
}

// newStreamHarness returns a stream with both channels open, started or not.
func newStreamHarness(started bool) *streamHarness {
	h := &streamHarness{
		control: &fakeChannel{state: webrtc.DataChannelStateOpen},
		data:    &fakeChannel{state: webrtc.DataChannelStateOpen},
	}
	h.mu = &h.lock
	h.apply = func(e input.Event) { h.log = append(h.log, e.Type+e.Code) }
	h.release = func() { h.log = append(h.log, "release") }
	h.addReliable(h.control)
	h.addFast(h.data)
	if h.opened(); started {
		h.onReliable(reliableInput{Event: input.Event{Type: "input-start"}})
	}
	return h
}

// packet delivers a packet and returns the acknowledgement, if any.
func (h *streamHarness) packet(t *testing.T, msg string) string {
	t.Helper()
	n := len(h.data.sent)
	if err := h.onFast([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	if len(h.data.sent) == n {
		return ""
	}
	return h.data.sent[n]
}

func (h *streamHarness) expect(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(h.log, want) {
		t.Fatalf("applied %q, want %q", h.log, want)
	}
}

func TestFastInputLossReorderDuplicate(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	h := newStreamHarness(true)
	const events = 500
	var want []string
	acked, sent := uint64(0), uint64(0)
	var flight []string // delivered in random order, some never or twice
	for step := 0; acked < events; step++ {
		if step > 100_000 {
			t.Fatal("stuck")
		}
		if sent < events && sent-acked < 20 {
			sent++
			want = append(want, fmt.Sprintf("kd%d", sent))
		}
		// Any run of unacknowledged events, not only from the oldest.
		first := acked + 1 + uint64(rng.IntN(int(sent-acked)))
		var list []string
		for i := first; i <= sent; i++ {
			list = append(list, fmt.Sprintf(`{"t":"kd","c":"%d"}`, i))
		}
		flight = append(flight, fmt.Sprintf(`{"p":%d,"s":%d,"e":[%s]}`, step, first, strings.Join(list, ",")))
		for len(flight) > 5 {
			i := rng.IntN(len(flight))
			msg := flight[i]
			if rng.IntN(4) != 0 { // else arrives again later
				flight = slices.Delete(flight, i, i+1)
			}
			if rng.IntN(3) == 0 {
				continue // lost
			}
			if h.packet(t, msg); rng.IntN(3) != 0 {
				acked = h.seq
			}
		}
	}
	h.expect(t, want...)
	if len(h.pending) != 0 {
		t.Errorf("%d events left over", len(h.pending))
	}
}

func TestInputStreamOrder(t *testing.T) {
	h := newStreamHarness(false)
	// Input sent before the viewer switched channels is still on its way.
	if ack := h.packet(t, `{"p":1,"s":1,"e":[{"t":"ku","c":"A"}]}`); ack != `{"p":1,"ack":0}` {
		t.Fatal(ack)
	}
	h.onReliable(reliableInput{Event: input.Event{Type: "kd", Code: "A"}})
	h.expect(t, "kdA")
	h.onReliable(reliableInput{Event: input.Event{Type: "input-start"}})
	h.expect(t, "kdA", "kuA")

	// Text overtakes the click it must follow, which was lost.
	h.log = nil
	h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: 1, Code: "secret"}})
	h.packet(t, `{"p":2,"s":3,"e":[{"t":"paste","id":1},{"t":"kd","c":"Tab"}]}`)
	h.expect(t)
	h.packet(t, `{"p":3,"s":2,"e":[{"t":"d"},{"t":"paste","id":1}]}`)
	h.expect(t, "d", "pastesecret", "kdTab")

	// The paste event overtakes its text. What follows waits as well.
	h.log = nil
	if ack := h.packet(t, `{"p":4,"s":5,"e":[{"t":"caret"},{"t":"paste","id":2},{"t":"d"}]}`); ack != `{"p":4,"ack":5}` {
		t.Fatal(ack)
	}
	h.expect(t, "caret")
	h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: 2, Code: "x"}})
	h.expect(t, "caret", "pastex", "d")
}

// A paste must not run if the click that chose its target never arrived.
func TestInputStreamClose(t *testing.T) {
	h := newStreamHarness(true)
	h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: 1, Code: "secret"}})
	h.packet(t, `{"p":1,"s":2,"e":[{"t":"paste","id":1}]}`)
	h.end()
	h.packet(t, `{"p":2,"s":1,"e":[{"t":"d"},{"t":"paste","id":1}]}`)
	h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: 1, Code: "secret"}})
	h.expect(t, "release")
}

func TestInputStreamBounds(t *testing.T) {
	h := newStreamHarness(true)
	for i := range 50 {
		h.packet(t, fmt.Sprintf(`{"p":1,"s":%d,"e":[{"t":"kd"},{"t":"kd"}]}`, 2+i*1000))
		h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: uint32(i)}})
	}
	if len(h.pending) > maxFastAhead || len(h.pastes) > maxPastes {
		t.Errorf("holding %d events, %d pastes", len(h.pending), len(h.pastes))
	}
	for _, bad := range []string{`{`, `{}`, `{"s":0,"e":[{"t":"kd"}]}`, `{"s":1,"e":[]}`, `"` + strings.Repeat("x", maxFastPacket) + `"`} {
		if err := h.onFast([]byte(bad)); err == nil {
			t.Errorf("accepted %.20q", bad)
		}
	}
}

// A packet full of requests that wait on other apps must not keep cursor
// updates for other viewers waiting until it's done.
func TestSlowInputYields(t *testing.T) {
	for _, kind := range []string{"copy", "caret", "resize", "target", "d"} {
		h := newStreamHarness(true)
		const n, each = 40, 10 * time.Millisecond
		started := make(chan struct{})
		var once sync.Once
		applied := 0
		h.apply = func(input.Event) {
			once.Do(func() { close(started) })
			time.Sleep(each)
			applied++
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = h.onFast([]byte(`{"p":1,"s":1,"e":[` + strings.TrimSuffix(strings.Repeat(`{"t":"`+kind+`"},`, n), ",") + `]}`))
		}()
		<-started
		h.mu.Lock()
		if applied > n/2 {
			t.Errorf("%s: waited for %d of %d requests", kind, applied, n)
		}
		h.mu.Unlock()
		// The session can end in the middle.
		h.end()
		h.mu.Lock()
		at := applied
		h.mu.Unlock()
		<-done
		if applied != at || at == n {
			t.Errorf("%s: applied %d of %d, %d after the end", kind, applied, n, applied-at)
		}
	}
}

// Every way the two channels can open, close, repeat and fail. Pion delivers
// these from separate goroutines, so any order is possible.
func TestInputLifecycle(t *testing.T) {
	const key = `{"p":1,"s":1,"e":[{"t":"kd","c":"A"}]}`
	start := reliableInput{Event: input.Event{Type: "input-start"}}
	legacy := reliableInput{Event: input.Event{Type: "kd", Code: "B"}}
	open, connecting := webrtc.DataChannelStateOpen, webrtc.DataChannelStateConnecting
	setup := func() (*streamHarness, *fakeChannel, *fakeChannel) {
		h := newStreamHarness(false)
		h.inputStream.reliable, h.inputStream.fast, h.announced = nil, nil, false
		h.control.sent = nil
		return h, h.control, h.data
	}
	ready := func(c *fakeChannel) int { return strings.Count(strings.Join(c.sent, ""), "input-ready") }

	for name, test := range map[string]func(*testing.T){
		"fast opens late": func(t *testing.T) {
			h, control, data := setup()
			data.state = connecting
			h.addReliable(control)
			h.opened()
			h.onReliable(legacy)
			h.addFast(data)
			h.opened()
			if ready(control) != 0 {
				t.Error("announced too early")
			}
			data.state = open
			h.opened()
			h.opened()
			if ready(control) != 1 {
				t.Errorf("announced %d times", ready(control))
			}
			h.expect(t, "kdB")
		},
		"reliable opens late": func(t *testing.T) {
			h, control, data := setup()
			h.addFast(data)
			h.opened()
			h.packet(t, key) // before the reliable channel even exists
			h.expect(t)
			h.addReliable(control)
			h.opened()
			h.onReliable(start)
			if ready(control) != 1 {
				t.Errorf("announced %d times", ready(control))
			}
			h.expect(t, "kdA")
		},
		"fast never opens": func(t *testing.T) {
			h, control, _ := setup()
			h.addReliable(control)
			h.opened()
			h.onReliable(legacy)
			h.end()
			h.expect(t, "kdB", "release")
		},
		"duplicates": func(t *testing.T) {
			h, control, data := setup()
			if !h.addReliable(control) || !h.addFast(data) {
				t.Fatal("refused the first channels")
			}
			if h.addReliable(&fakeChannel{}) || h.addFast(&fakeChannel{}) {
				t.Error("accepted a second channel")
			}
			h.end()
			if h.addReliable(control) || h.addFast(data) {
				t.Error("accepted a channel after the end")
			}
		},
		"fast closes before the start": func(t *testing.T) {
			h := newStreamHarness(false)
			h.packet(t, key)
			if h.fastClosed() {
				t.Error("ended")
			}
			h.packet(t, key) // delivered late
			h.onReliable(legacy)
			h.expect(t, "kdB")
			// The viewer had already switched: it can't be served anymore.
			h.onReliable(start)
			h.onReliable(legacy)
			h.expect(t, "kdB", "release")
			if h.control.closed != 1 {
				t.Error("viewer not told")
			}
		},
		"fast closes after the start": func(t *testing.T) {
			h := newStreamHarness(true)
			h.packet(t, key)
			if !h.fastClosed() {
				t.Error("still running")
			}
			h.onReliable(legacy)
			h.packet(t, `{"p":2,"s":2,"e":[{"t":"kd","c":"C"}]}`)
			h.end() // the reliable channel closes too
			h.expect(t, "kdA", "release")
			if h.control.closed != 1 {
				t.Error("viewer not told")
			}
		},
		"reliable closes first": func(t *testing.T) {
			h := newStreamHarness(true)
			h.packet(t, key)
			h.end()
			if ack := h.packet(t, `{"p":2,"s":2,"e":[{"t":"kd","c":"C"}]}`); ack != "" {
				t.Errorf("acknowledged %s", ack)
			}
			h.fastClosed()
			h.expect(t, "kdA", "release")
			if h.data.closed != 1 {
				t.Error("viewer not told")
			}
		},
		"open handlers run after the end": func(t *testing.T) {
			h, control, data := setup()
			h.addReliable(control)
			h.addFast(data)
			h.end()
			control.state, data.state = open, open
			h.opened()
			if ready(control) != 0 {
				t.Error("announced after the end")
			}
		},
		"announcement fails": func(t *testing.T) {
			h, control, data := setup()
			control.state = webrtc.DataChannelStateClosing
			h.addReliable(control)
			h.addFast(data)
			h.opened()
			if h.announced {
				t.Error("counted a failed announcement")
			}
		},
		"acknowledgement fails": func(t *testing.T) {
			h := newStreamHarness(true)
			h.data.state = webrtc.DataChannelStateClosing
			h.packet(t, key)
			h.data.state = open
			if ack := h.packet(t, key); ack != `{"p":1,"ack":1}` {
				t.Errorf("ack %q", ack)
			}
			h.expect(t, "kdA")
		},
	} {
		t.Run(name, test)
	}
}

// With a real companion: a request can be applied before OnOpen has run, and
// the reply must not need the channel.
func TestCompanionReplyWithoutChannel(t *testing.T) {
	s, _ := newTestServer(t, &fakeInjector{})
	c := &companion{}
	c.stream = &inputStream{
		mu: &s.cursorMu, release: c.release,
		apply: func(e input.Event) { s.applyCompanion(c, e) },
	}
	if !c.stream.addFast(&fakeChannel{}) {
		t.Fatal("refused the channel")
	}
	if err := c.stream.onFast([]byte(`{"p":1,"s":1,"e":[{"t":"target","c":"missing"}]}`)); err != nil {
		t.Fatal(err)
	}
	c.stream.onReliable(reliableInput{Event: input.Event{Type: "input-start"}})
	c.stream.end()
}

// The host applies the largest wheel event the viewer sends in full, even
// with a fraction of a notch left from before.
func TestWheelLimitMatchesViewer(t *testing.T) {
	inj := &wheelInjector{fakeInjector: &fakeInjector{}}
	d := input.Dispatcher{Inj: inj}
	for _, dy := range []float64{99, 2000, 2000, 2000, 1} {
		if err := d.Apply(input.Event{Type: "w", DY: dy}); err != nil {
			t.Fatal(err)
		}
	}
	if inj.total != 61 {
		t.Errorf("scrolled %d notches, want 61", inj.total)
	}
}

type wheelInjector struct {
	*fakeInjector
	total int
}

func (w *wheelInjector) Wheel(_, dy int) error { w.total += dy; return nil }

type keyInjector struct {
	*fakeInjector
	events chan string
}

func (k *keyInjector) Key(_ input.Key, down bool) error {
	k.events <- map[bool]string{true: "down", false: "up"}[down]
	return nil
}

func connectPeer(pc *webrtc.PeerConnection, url string) error {
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		return err
	}
	<-gathered
	body, _ := json.Marshal(pc.LocalDescription())
	res, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var answer webrtc.SessionDescription
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		return fmt.Errorf("answer: %s: %w", res.Status, err)
	}
	return pc.SetRemoteDescription(answer)
}

// Over real channels: whichever part of the connection a viewer loses, the
// host lifts the key it held and gives up the rest.
func TestInputChannelLoss(t *testing.T) {
	inj := &keyInjector{&fakeInjector{}, make(chan string, 16)}
	_, ts := newTestServer(t, inj.fakeInjector, func(c *Config) {
		c.NewInjector = func() (input.Injector, error) { return inj, nil }
	})
	for _, lose := range []string{"reliable", "fast", "peer"} {
		t.Run(lose, func(t *testing.T) {
			pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			defer pc.Close()
			if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				t.Fatal(err)
			}
			channel := func(label string) (*webrtc.DataChannel, chan string, chan struct{}) {
				dc, err := pc.CreateDataChannel(label, nil)
				if err != nil {
					t.Fatal(err)
				}
				messages, closed := make(chan string, 64), make(chan struct{})
				dc.OnMessage(func(m webrtc.DataChannelMessage) { messages <- string(m.Data) })
				dc.OnClose(func() { close(closed) })
				return dc, messages, closed
			}
			control, replies, controlClosed := channel("input")
			fast, _, fastClosed := channel(fastInputLabel)
			_, _, duplicateClosed := channel(fastInputLabel)
			wait := func(what string, c <-chan struct{}) {
				t.Helper()
				select {
				case <-c:
				case <-time.After(10 * time.Second):
					t.Fatalf("%s did not happen", what)
				}
			}
			expect := func(want string) {
				t.Helper()
				select {
				case got := <-inj.events:
					if got != want {
						t.Fatalf("key %s, want %s", got, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("no key %s", want)
				}
			}
			if err := connectPeer(pc, ts.URL+"/api/offer?source=test"); err != nil {
				t.Fatal(err)
			}
			for m := range replies {
				if m == fastInputReady {
					break
				}
			}
			_ = control.SendText(`{"t":"input-start"}`)
			_ = fast.SendText(`{"p":1,"s":1,"e":[{"t":"kd","c":"KeyA"}]}`)
			expect("down")
			switch lose {
			case "reliable":
				_ = control.Close()
				_ = fast.SendText(`{"p":2,"s":2,"e":[{"t":"reset"}]}`)
				expect("up")
				wait("closing the fast channel", fastClosed)
			case "fast":
				_ = fast.Close()
				expect("up")
				wait("closing the reliable channel", controlClosed)
			case "peer":
				pc.Close()
				expect("up")
			}
			if lose != "peer" {
				wait("refusing the duplicate", duplicateClosed)
			}
			select {
			case got := <-inj.events:
				t.Errorf("key %s after the end", got)
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
}

// The viewer repeats the S of a Ctrl+S after the host let go of Ctrl, along
// with whatever else it had queued.
func TestInputGenerations(t *testing.T) {
	paste := func(id uint32, gen uint64) reliableInput {
		return reliableInput{input.Event{Type: "paste-text", ID: id, Code: "x"}, gen}
	}
	h := newStreamHarness(true)
	h.packet(t, `{"p":1,"s":1,"e":[{"t":"kd","c":"Ctrl"}]}`)
	h.packet(t, `{"p":2,"s":3,"e":[{"t":"kd","c":"early"}]}`)
	h.onReliable(paste(1, 0))
	h.restarted() // disconnected
	h.restarted() // and several restarts
	h.onReliable(paste(2, 0))
	const old = `{"p":3,"s":2,"e":[{"t":"kd","c":"S"},{"t":"reset"},{"t":"paste","id":1},{"t":"kd","c":"T"}]}`
	if ack := h.packet(t, old); ack != `{"p":3,"g":2,"ack":0}` {
		t.Errorf("ack %q", ack)
	}
	if len(h.pastes) != 0 {
		t.Error("kept an old paste")
	}
	// The viewer starts its own generation when it notices first. Its paste
	// can overtake that.
	h.onReliable(paste(3, 1000))
	if ack := h.packet(t, `{"p":4,"g":1000,"s":1,"e":[{"t":"reset"},{"t":"paste","id":3},{"t":"kd","c":"B"}]}`); ack != `{"p":4,"g":1000,"ack":3}` {
		t.Errorf("ack %q", ack)
	}
	h.packet(t, old)
	h.expect(t, "kdCtrl", "release", "release", "release", "reset", "pastex", "kdB")
	// A restart request that's handled late costs input, but doesn't mix it.
	h.restarted()
	h.packet(t, `{"p":5,"g":1000,"s":4,"e":[{"t":"kd","c":"C"}]}`)
	h.packet(t, `{"p":6,"g":1001,"s":1,"e":[{"t":"kd","c":"D"}]}`)
	if got := h.log[len(h.log)-2:]; !slices.Equal(got, []string{"release", "kdD"}) {
		t.Errorf("applied %q", got)
	}
	// Viewers that use only the reliable channel have no generations.
	legacy := newStreamHarness(false)
	legacy.announced = false
	legacy.restarted()
	legacy.onReliable(reliableInput{Event: input.Event{Type: "kd", Code: "A"}})
	legacy.expect(t, "release", "kdA")
}

func TestInputLimits(t *testing.T) {
	h := newStreamHarness(true)
	h.data.queued = maxAckBuffer + 1
	if ack := h.packet(t, `{"p":1,"s":1,"e":[{"t":"kd","c":"A"}]}`); ack != "" {
		t.Error("queued an ack for a viewer that isn't reading")
	}
	h.data.queued = 0
	if ack := h.packet(t, `{"p":2,"s":1,"e":[{"t":"kd","c":"A"}]}`); ack != `{"p":2,"ack":1}` {
		t.Errorf("ack %q", ack)
	}
	for id := range uint32(maxPastes) {
		h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: id}})
	}
	h.expect(t, "kdA")
	h.onReliable(reliableInput{Event: input.Event{Type: "paste-text", ID: maxPastes}})
	h.expect(t, "kdA", "release") // rather than wait forever
}

// Another viewer's slow request can hold the cursor lock when this one's
// session or reliable channel goes away.
func TestInputEndsBeforeCursorLock(t *testing.T) {
	inj := &keyInjector{&fakeInjector{}, make(chan string, 16)}
	s, ts := newTestServer(t, inj.fakeInjector, func(c *Config) {
		c.NewInjector = func() (input.Injector, error) { return inj, nil }
	})
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	control, err := pc.CreateDataChannel("input", nil)
	if err != nil {
		t.Fatal(err)
	}
	control.OnOpen(func() { _ = control.SendText(`{"t":"kd","c":"KeyA"}`) })
	if err := connectPeer(pc, ts.URL+"/api/offer?source=test"); err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-inj.events:
			if got != want {
				t.Fatalf("key %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no key %s", want)
		}
	}
	expect("down")
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	_ = control.Close()
	expect("up")
}

func TestCompanionAfterCleanup(t *testing.T) {
	s, _ := newTestServer(t, &fakeInjector{})
	c := &companion{}
	c.stream = &inputStream{mu: &s.cursorMu, release: c.release}
	if !c.stream.addReliable(&fakeChannel{}) {
		t.Fatal("refused the channel")
	}
	c.stream.end() // cleanup, before the handler goes on
	if s.addCompanion(c, nil) || len(s.companions) != 0 {
		t.Error("registered a companion that's gone")
	}
}
