package server

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"

	"github.com/kevmo314/urdp/internal/audio"
	"github.com/kevmo314/urdp/internal/vdev"
	"github.com/kevmo314/urdp/internal/vpx"
)

// The viewer's own devices arrive as tracks the browser sends (microphone,
// webcam) and as gamepad state on the "gamepad" data channel. Each is
// replayed into a virtual device on the host.

// receiveMicrophone decodes the viewer's microphone into a virtual mic.
func (s *Server) receiveMicrophone(t *webrtc.TrackRemote, notify func(dev, msg string)) {
	mic, err := s.cfg.OpenMicrophone()
	if err != nil {
		log.Printf("viewer microphone ignored: %v", err)
		notify("mic", "The host can't use your microphone: "+err.Error())
		drain(t)
		return
	}
	defer mic.Close()
	dec, err := audio.NewOpusDecoder()
	if err != nil {
		log.Printf("viewer microphone: %v", err)
		return
	}
	defer dec.Close()

	pcm := make([]int16, 5760*audio.Channels) // max Opus frame (120ms)
	var lastSeq uint16
	first := true
	for {
		pkt, _, err := t.ReadRTP()
		if err != nil {
			return
		}
		// Conceal a single lost packet; longer gaps are just skipped so
		// we never play stale audio.
		if !first && pkt.SequenceNumber == lastSeq+2 {
			if n, err := dec.Decode(nil, pcm); err == nil {
				_ = mic.Write(pcm[:n*audio.Channels])
			}
		}
		first, lastSeq = false, pkt.SequenceNumber
		payload := pkt.Payload
		if strings.EqualFold(t.Codec().MimeType, "audio/red") {
			if payload, err = redPrimary(payload); err != nil {
				continue
			}
		}
		n, err := dec.Decode(payload, pcm)
		if err != nil {
			continue
		}
		if err := mic.Write(pcm[:n*audio.Channels]); err != nil {
			log.Printf("viewer microphone: %v", err)
			return
		}
	}
}

// receiveCamera decodes the viewer's VP8 webcam into a virtual camera.
func (s *Server) receiveCamera(pc *webrtc.PeerConnection, t *webrtc.TrackRemote, notify func(dev, msg string)) {
	cam, err := s.cfg.OpenCamera()
	if err != nil {
		log.Printf("viewer camera ignored: %v", err)
		notify("cam", "The host can't use your camera: "+err.Error())
		drain(t)
		return
	}
	defer cam.Close()
	dec, err := vpx.NewDecoder()
	if err != nil {
		log.Printf("viewer camera: %v", err)
		drain(t)
		return
	}
	defer dec.Close()

	pli := func() {
		_ = pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(t.SSRC())}})
	}
	pli()
	// Assemble frames from packets. A short reorder window keeps latency
	// low; frames with gaps are dropped and a keyframe requested.
	sb := samplebuilder.New(16, &codecs.VP8Packet{}, t.Codec().ClockRate)
	lastPLI := time.Now()
	for {
		pkt, _, err := t.ReadRTP()
		if err != nil {
			return
		}
		sb.Push(pkt)
		for sample := sb.Pop(); sample != nil; sample = sb.Pop() {
			if sample.PrevDroppedPackets > 0 && time.Since(lastPLI) > 500*time.Millisecond {
				pli()
				lastPLI = time.Now()
			}
			img, err := dec.Decode(sample.Data)
			if err != nil {
				if time.Since(lastPLI) > 500*time.Millisecond {
					pli()
					lastPLI = time.Now()
				}
				continue
			}
			if img == nil {
				continue
			}
			if err := cam.WriteFrame(img); err != nil {
				log.Printf("viewer camera: %v", err)
				notify("cam", "The host stopped using your camera: "+err.Error())
				drain(t)
				return
			}
		}
	}
}

// drain discards a track's packets so its receive buffers don't fill.
func drain(t *webrtc.TrackRemote) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := t.Read(buf); err != nil {
			return
		}
	}
}

// gamepadMsg carries the full state. Web clients repeat transitions on
// the reliable gamepad-buttons channel. Older clients omit seq and edge.
//
//	{"i":0,"b":[...17 button values...],"a":[lx,ly,rx,ry]}
//	{"i":0,"gone":true}
type gamepadMsg struct {
	Probe   uint64    `json:"probe"`
	Index   int       `json:"i"`
	Seq     uint64    `json:"seq"`
	Edge    uint64    `json:"edge"`
	Buttons []float64 `json:"b"`
	Axes    []float64 `json:"a"`
	Gone    bool      `json:"gone"`
	Restart uint32    `json:"restart"` // see gamepads.restarted
}

// gamepads holds one viewer's virtual controllers, keyed by the browser's
// gamepad index.
type gamepads struct {
	rumble func(int, vdev.Rumble)
	motors [maxGamepads]<-chan vdev.Rumble
	open   func() (vdev.Gamepad, error)
	notify func(dev, msg string)

	mu     sync.Mutex
	pads   map[int]vdev.Gamepad
	seq    [maxGamepads]uint64
	edge   [maxGamepads]uint64
	closed bool
	failed bool

	restart uint32 // the viewer's last ICE restart, by attempt number

	// Buttons that are down on the host, and buttons that were when it let go
	// of everything. The viewer has to release the latter before they count
	// again, or one press would arrive as two.
	held [maxGamepads]padButtons
	lost [maxGamepads]padButtons
}

type padButtons [len(vdev.GamepadState{}.Buttons)]bool

// Triggers resume like sticks do.
func isTrigger(button int) bool { return button == 6 || button == 7 }

const maxGamepads = 4

func (g *gamepads) handle(data []byte) uint64 {
	var m gamepadMsg
	if err := json.Unmarshal(data, &m); err != nil || m.Index < 0 || m.Index >= maxGamepads {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return 0
	}
	// Never roll back a stick position or skip a button transition.
	// A gap means the ordered copy is still in flight. Keep counters
	// across unplug so late packets cannot resurrect a controller.
	i := m.Index
	if m.Seq != 0 || g.seq[i] != 0 {
		if m.Seq <= g.seq[i] || m.Edge < g.edge[i] || m.Edge > g.edge[i]+1 {
			return 0
		}
		g.seq[i], g.edge[i] = m.Seq, m.Edge
	}
	if g.pads == nil {
		g.pads = map[int]vdev.Gamepad{}
	}
	pad := g.pads[m.Index]
	if m.Gone {
		if pad != nil {
			g.motors[i] = nil
			pad.Close()
			delete(g.pads, m.Index)
		}
		g.held[i], g.lost[i] = padButtons{}, padButtons{}
		return 0
	}
	var st vdev.GamepadState
	copy(st.Buttons[:], m.Buttons)
	copy(st.Axes[:], m.Axes)
	// A release counts even in a state that is otherwise too old to apply.
	for k, v := range st.Buttons {
		g.lost[i][k] = g.lost[i][k] && v >= 0.5
	}
	if m.Restart < g.restart {
		return 0
	}
	if pad == nil {
		if g.failed {
			return 0
		}
		var err error
		if pad, err = g.open(); err != nil {
			log.Printf("viewer gamepad ignored: %v", err)
			if g.notify != nil {
				g.notify("gamepad", "The host can't use your gamepad: "+err.Error())
			}
			g.failed = true // don't retry (and log) on every update
			return 0
		}
		g.pads[m.Index] = pad
		if p, ok := pad.(vdev.FeedbackGamepad); ok && g.rumble != nil {
			if ch := p.Rumble(); ch != nil {
				g.motors[i] = ch
				go g.forwardRumble(i, ch)
			}
		}
	}
	for k, v := range st.Buttons {
		if g.lost[i][k] {
			st.Buttons[k] = 0
		}
		g.held[i][k] = v >= 0.5 && !g.lost[i][k] && !isTrigger(k)
	}
	if err := pad.Update(st); err != nil {
		log.Printf("viewer gamepad: %v", err)
		return 0
	}
	return m.Probe
}

// A slot can be reused immediately after unplug. Discard any queued
// feedback from the previous device before it reaches the new one.
func (g *gamepads) forwardRumble(i int, ch <-chan vdev.Rumble) {
	for r := range ch {
		g.mu.Lock()
		valid := !g.closed && g.motors[i] == ch
		g.mu.Unlock()
		if !valid {
			return
		}
		g.rumble(i, r)
	}
}

func (s *session) rumble(i int, r vdev.Rumble) {
	b, _ := json.Marshal(map[string]any{"t": "rumble", "i": i, "strong": r.Strong, "weak": r.Weak})
	s.send(string(b))
}

// center lets go of everything while the viewer is unreachable. Its next
// update, at most 50ms after it returns, restores the sticks and triggers.
// Buttons stay up until they're pressed again.
func (g *gamepads) center() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.centerLocked()
}

// restarted also ignores states the viewer sent before this restart. Viewers
// that don't number their restarts pass 0.
func (g *gamepads) restarted(attempt uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.restart = max(g.restart, attempt)
	g.centerLocked()
}

func (g *gamepads) centerLocked() {
	for i, p := range g.pads {
		for k, held := range g.held[i] {
			g.lost[i][k] = g.lost[i][k] || held
		}
		g.held[i] = padButtons{}
		_ = p.Update(vdev.GamepadState{})
	}
}

func (g *gamepads) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for i, p := range g.pads {
		p.Close()
		delete(g.pads, i)
	}
}
