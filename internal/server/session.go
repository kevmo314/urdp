package server

import (
	"encoding/json"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/input"
	"github.com/kevmo314/urdp/internal/usbip"
)

// session is one viewer. Input arrives on two data channels: "move"
// (unordered, no retransmits, so a lost pointer position is simply
// superseded by the next) and "input" (reliable, for replies and pasted
// text). Other input uses "input-fast" (see inputStream), or "input" with
// viewers that don't have it.
type session struct {
	reportMu sync.Mutex
	report   json.RawMessage
	pace     decodePace // guarded by reportMu

	server       *Server
	cursorIDs    map[uint64]bool
	cursorClosed bool // protected by server.cursorMu
	cursorPaused bool // disconnected viewers cannot receive companion input

	p  *pipeline
	pc *webrtc.PeerConnection

	restartToken string // see viewerAnswer
	restartMu    sync.Mutex
	// Guarded by restartMu: the last restart applied.
	lastRestart        time.Time
	lastAttempt        uint32
	restartAnswer      *webrtc.SessionDescription
	restartCredentials iceCredentials
	// When the first restart since the viewer was last connected came, in
	// Unix ms, or 0.
	restartingSince atomic.Int64

	mu   sync.Mutex
	disp *input.Dispatcher
	ctl  *webrtc.DataChannel
	pads *gamepads

	stream *inputStream // nil without a source; locks mu

	// USB passthrough (usb.go); usb is nil unless running with -usb.
	usb        usbip.Attacher
	usbBridges []*usbip.Bridge
}

func (s *session) onDataChannel(dc *webrtc.DataChannel) {
	if dc.Label() == "gamepad" || dc.Label() == "gamepad-buttons" {
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			// Acknowledge only the copy actually applied, outside the pad lock.
			if probe := s.pads.handle(m.Data); probe != 0 && dc.BufferedAmount() < 256 {
				data, _ := json.Marshal(map[string]uint64{"padAck": probe})
				_ = dc.SendText(string(data))
			}
		})
		return
	}
	if dc.Label() == "usb" {
		s.onUSB(dc)
		return
	}
	if dc.Label() == "stats" {
		// The viewer's own timing (jitter buffers, playout delay), shown
		// in /api/stats for diagnosing latency it alone can measure.
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if len(m.Data) <= 4096 && json.Valid(m.Data) {
				s.reportMu.Lock()
				s.report = append(json.RawMessage(nil), m.Data...)
				s.pace.observe(time.Now(), m.Data)
				s.reportMu.Unlock()
			}
		})
		return
	}
	switch dc.Label() {
	case "input":
		if !s.stream.addReliable(dc) {
			_ = dc.Close()
			return
		}
		s.mu.Lock()
		s.ctl = dc
		s.mu.Unlock()
		dc.OnOpen(func() {
			if s.server != nil {
				s.server.addCursorSession(s)
			}
			s.stream.opened()
		})
		dc.OnClose(func() {
			s.stream.end() // first: the cursor lock can be held for long
			if s.server != nil {
				s.server.removeCursorSession(s)
			}
		})
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			var event input.Event
			if err := json.Unmarshal(m.Data, &event); err != nil {
				log.Printf("input: %v", err)
				return
			}
			s.stream.onReliable(event)
		})
	case fastInputLabel:
		if !s.stream.addFast(dc) {
			_ = dc.Close()
			return
		}
		dc.OnOpen(s.stream.opened)
		dc.OnClose(func() { s.stream.fastClosed() })
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if err := s.stream.onFast(m.Data); err != nil {
				log.Printf("input: %v", err)
			}
		})
	default: // "move"
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			var event input.Event
			if err := json.Unmarshal(m.Data, &event); err != nil {
				log.Printf("input: %v", err)
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.stream.ended {
				s.applyLocked(event)
			}
		})
		dc.OnClose(s.release)
	}
}

// newInputStream returns the session's ordered input. Ending it also stops
// input from the session's other channels.
func (s *session) newInputStream() *inputStream {
	return &inputStream{mu: &s.mu, apply: s.applyControlLocked, release: s.releaseLocked}
}

// applyControlLocked handles input from the viewer's control channels,
// including requests that need a reply.
func (s *session) applyControlLocked(event input.Event) {
	switch event.Type {
	case "copy", "paste":
		// Match replies to an explicit client gesture. Never broadcast
		// clipboard contents to other viewers or include them in logs.
		reply := input.Event{Type: "clipboard", ID: event.ID}
		if s.disp == nil {
			reply.Type, reply.Code = "clipboard-error", "Host input unavailable"
		} else {
			text, err := s.disp.Clipboard(event.Type == "copy", event.Code)
			if err != nil {
				reply.Type, reply.Code = "clipboard-error", err.Error()
			} else {
				reply.Code = text
			}
		}
		b, _ := json.Marshal(reply)
		if len(b) > 64000 {
			reply.Type, reply.Code = "clipboard-error", "Clipboard text exceeds message size"
			b, _ = json.Marshal(reply)
		}
		_ = s.sendLocked(string(b))
		return
	case "resize":
		msg := "Window resizing requires host input access"
		if s.disp != nil {
			if err := s.disp.Apply(event); err == nil {
				return
			} else {
				msg = err.Error()
			}
		}
		b, _ := json.Marshal(map[string]string{"t": "notice", "dev": "resize", "msg": msg})
		_ = s.sendLocked(string(b))
		return
	}
	s.applyLocked(event)
}

func (s *session) applyLocked(event input.Event) {
	if s.disp == nil {
		return
	}
	switch event.Type {
	case "copy", "paste", "resize":
		return
	}
	// A mobile viewer can ask whether its tap placed a text caret.
	// Only return presence, never the contents of the focused control.
	if event.Type == "caret" && len(event.Code) <= 16 {
		if probe, ok := s.disp.Inj.(interface{ HasCaret() bool }); ok && probe.HasCaret() {
			reply, _ := json.Marshal(input.Event{Type: "caret", Code: event.Code})
			_ = s.sendLocked(string(reply))
		}
		return
	}
	if err := s.disp.Apply(event); err != nil {
		log.Printf("input: %v", err)
	}
}

// release lifts any keys or buttons this viewer still holds.
func (s *session) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseLocked()
}

func (s *session) releaseLocked() {
	if s.disp != nil {
		s.disp.Release()
	}
}

// notify tells the viewer why one of their devices isn't being used.
func (s *session) notify(dev, msg string) {
	b, _ := json.Marshal(map[string]string{"t": "notice", "dev": dev, "msg": msg})
	s.send(string(b))
}

func (s *session) send(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.sendLocked(msg)
}

func (s *session) sendLocked(msg string) error {
	if s.ctl == nil {
		return webrtc.ErrDataChannelNotOpen
	}
	return s.ctl.SendText(msg)
}

func isKeyframeRequest(p rtcp.Packet) bool {
	switch p.(type) {
	case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
		return true
	}
	return false
}
