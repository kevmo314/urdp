package server

import (
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/kevmo314/urdp/internal/input"

	"github.com/pion/webrtc/v4"
)

// A controller belongs to the host, independently of any capture source.
// Never acquire a pipeline or register this peer with a viewer bitrate cap.
func (s *Server) controller(offer webrtc.SessionDescription) (*webrtc.SessionDescription, error) {
	api := webrtc.NewAPI(webrtc.WithSettingEngine(peerSettings(s.cfg)))
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: s.cfg.ICEServers})
	if err != nil {
		return nil, err
	}
	sess := &session{pc: pc}
	sess.pads = &gamepads{open: s.cfg.OpenGamepad, notify: sess.notify, rumble: sess.rumble}
	pointer := &companion{}
	pointer.stream = &inputStream{
		mu:      &s.cursorMu,
		apply:   func(e input.Event) { s.applyCompanion(pointer, e) },
		release: pointer.release,
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			pointer.stream.end()
			s.cursorMu.Lock()
			delete(s.companions, pointer)
			s.cursorMu.Unlock()
			sess.pads.close()
			_ = pc.Close()
		})
	}
	timeout := time.AfterFunc(connectTimeout, cleanup)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			timeout.Stop()
		case webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			timeout.Stop()
			go cleanup()
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		switch dc.Label() {
		case "input":
			// Input can arrive before OnOpen runs, so register now.
			if !pointer.stream.addReliable(dc) || !s.addCompanion(pointer, dc) {
				_ = dc.Close()
				return
			}
			dc.OnOpen(func() {
				s.cursorMu.Lock()
				s.updateCompanions()
				s.cursorMu.Unlock()
				pointer.stream.opened()
			})
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				var e reliableInput
				if len(m.Data) > 1024 || json.Unmarshal(m.Data, &e) != nil {
					return
				}
				pointer.stream.onReliable(e)
			})
			dc.OnClose(func() { go cleanup() })
			return
		case fastInputLabel:
			if !pointer.stream.addFast(dc) {
				_ = dc.Close()
				return
			}
			dc.OnOpen(pointer.stream.opened)
			dc.OnMessage(func(m webrtc.DataChannelMessage) { _ = pointer.stream.onFast(m.Data) })
			dc.OnClose(func() {
				if pointer.stream.fastClosed() {
					go cleanup()
				}
			})
			return
		case "gamepad-buttons":
			// Use the reliable path for rumble and virtual device errors.
			sess.mu.Lock()
			sess.ctl = dc
			sess.mu.Unlock()
		case "gamepad":
		default:
			_ = dc.Close()
			return
		}
		dc.OnClose(func() { go cleanup() })
		sess.onDataChannel(dc)
	})
	answer, err := answerOffer(pc, offer)
	if err != nil {
		timeout.Stop()
		cleanup()
		return nil, err
	}
	return answer, nil
}

// A companion controls an already viewed source. The cursor lock serializes
// target changes, input and releases with viewer arrival and departure.
type companion struct {
	dc     *webrtc.DataChannel
	target *pipeline
	disp   *input.Dispatcher
	stream *inputStream // locks cursorMu
}

// addCompanion registers c, unless its session has already been cleaned up.
func (s *Server) addCompanion(c *companion, dc *webrtc.DataChannel) bool {
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	if c.stream.ended {
		return false
	}
	c.dc = dc
	if s.companions == nil {
		s.companions = make(map[*companion]bool)
	}
	s.companions[c] = true
	return true
}

func (c *companion) release() {
	if c.disp != nil {
		c.disp.Release()
	}
	c.target, c.disp = nil, nil
}

func (c *companion) send(msg any) {
	data, err := json.Marshal(msg)
	if err == nil && c.dc != nil {
		_ = c.dc.SendText(string(data))
	}
}

// updateCompanions runs under cursorMu. The empty source ID is the desktop.
func (s *Server) updateCompanions() {
	if len(s.companions) == 0 {
		return
	}
	live := make(map[string]*pipeline)
	for v := range s.cursorSessions {
		if !v.cursorPaused && v.p != nil {
			live[v.p.id] = v.p
		}
	}
	ids := make([]string, 0, len(live))
	for id := range live {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for c := range s.companions {
		if c.target != nil {
			// Another codec may still be streaming the same window.
			if p := live[c.target.id]; p != nil {
				c.target = p
				c.disp.Bounds = p.src.Bounds
			} else {
				c.release()
			}
		}
		c.send(map[string]any{"t": "targets", "ids": ids})
	}
}

func (s *Server) applyCompanion(c *companion, e input.Event) {
	switch e.Type {
	case "reset":
		c.release()
		return
	case "target":
		c.release()
		for v := range s.cursorSessions {
			if v.cursorPaused || v.p == nil || v.p.id != e.Code {
				continue
			}
			inj := s.injector()
			if inj == nil {
				break
			}
			src := v.p.src
			c.target = v.p
			c.disp = &input.Dispatcher{Inj: inj, Bounds: src.Bounds, WindowID: src.WindowID()}
			if c.disp.WindowID != 0 {
				_ = inj.Focus(c.disp.WindowID)
			}
			return
		}
		c.send(map[string]string{"t": "notice", "msg": "Host input or stream unavailable."})
		return
	case "m", "d", "u", "w", "kd", "ku", "text":
	default:
		return
	}
	if c.disp == nil {
		return
	}
	if err := c.disp.Apply(e); err != nil {
		c.release()
		c.send(map[string]string{"t": "notice", "msg": err.Error()})
		return
	}
	if e.Type == "m" || e.Type == "d" || e.Type == "u" {
		data, _ := json.Marshal(map[string]any{"t": "pointer", "x": min(1, max(0, e.X)), "y": min(1, max(0, e.Y))})
		for v := range s.cursorSessions {
			if !v.cursorPaused && v.p != nil && v.p.id == c.target.id {
				v.send(string(data))
			}
		}
	}
}
