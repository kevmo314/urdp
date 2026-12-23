package server

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/input"
)

// fastInputLabel names the unordered, no-retransmit channel that carries the
// viewer's input. A viewer resends every event the host hasn't acknowledged,
// so a lost packet costs a few milliseconds instead of an SCTP retransmission
// timeout.
const fastInputLabel = "input-fast"

// fastInputReady is sent on the reliable channel once both are open. Viewers
// use only the reliable channel until then, which is also how they behave
// with a host that predates the fast one. They answer with "input-start" on
// the reliable channel, after the last input they sent there.
const fastInputReady = `{"t":"input-ready"}`

const (
	maxFastPacket = 4096 // viewers stay under one datagram
	// maxFastAhead bounds the events held while an earlier one is missing.
	// Viewers send at most eight packets' worth beyond what's acknowledged.
	maxFastAhead = 1024
	maxPastes    = 8
	maxInputStep = 64
	// maxSkip is how long input is ignored after an ICE restart, in case the
	// viewer's reset came first. By then a viewer has given up on old input.
	maxSkip = 10 * time.Second
)

type fastPacket struct {
	ID     uint64        `json:"p"` // echoed in the ack, to measure round trips
	First  uint64        `json:"s"` // sequence number of Events[0], from 1
	Events []input.Event `json:"e"`
}

type fastAck struct {
	ID  uint64 `json:"p"`
	Seq uint64 `json:"ack"`
}

// inputChannel is the part of a webrtc.DataChannel the stream uses.
type inputChannel interface {
	ReadyState() webrtc.DataChannelState
	SendText(string) error
	Close() error
}

// inputStream puts a viewer's input back in order. Everything that depends on
// order is an event in this one sequence, and an event is applied only after
// all those before it. None are ever skipped: a viewer that can't make
// progress reconnects, and ending the stream drops what wasn't applied.
//
// Pasted text is too big for a packet. It comes on the reliable channel, and
// the paste event waits for it.
//
// Pion reports what happens to the two channels from separate goroutines, in
// any order. All of it is serialized by mu, the owner's lock:
//
//   - Channels register before Pion reads from them. Only the first with each
//     label counts.
//   - Until the viewer sends input-start, packets are held and input on the
//     reliable channel applies directly. Losing the fast channel now only
//     rules the stream out, and the viewer stays on the reliable one.
//   - Losing the reliable channel, losing the fast one after input-start, or
//     the end of the session ends all input. What's held is released in the
//     same critical section, and nothing is applied afterwards.
type inputStream struct {
	mu      sync.Locker
	apply   func(input.Event) // called with mu held
	release func()            // lifts what's held; called with mu held

	reliable, fast inputChannel
	announced      bool // told the viewer it may use the fast channel
	started        bool // earlier input on the reliable channel was applied
	fastLost       bool
	ended          bool

	seq     uint64 // last event applied
	pending map[uint64]input.Event
	pastes  map[uint32]string

	skipUntil time.Time // see restarted
}

// restarted runs when the viewer moves to a new network path. It releases
// what's held, since nothing that happened to a key meanwhile arrived. The
// viewer still repeats older input then, which would run without the
// modifiers and buttons it was meant for, so skip events up to the viewer's
// reset. Viewers send that once they've recovered, and nothing before it.
func (s *inputStream) restarted() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.release()
	if s.started {
		s.skipUntil = time.Now().Add(maxSkip)
	}
}

// addReliable and addFast register a channel, and report whether to use it.
func (s *inputStream) addReliable(dc inputChannel) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reliable != nil || s.ended {
		return false
	}
	s.reliable = dc
	return true
}

func (s *inputStream) addFast(dc inputChannel) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fast != nil || s.ended {
		return false
	}
	s.fast = dc
	return true
}

// opened runs when either channel opens, and offers the fast one once both
// have.
func (s *inputStream) opened() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.announced || s.ended || s.fastLost {
		return
	}
	for _, dc := range []inputChannel{s.reliable, s.fast} {
		if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			return
		}
	}
	s.announced = s.reliable.SendText(fastInputReady) == nil
}

// fastClosed runs when the fast channel closes. It reports whether that ended
// the viewer's input.
func (s *inputStream) fastClosed() bool {
	s.mu.Lock()
	s.fastLost = true
	started := s.started
	s.pending = nil
	s.mu.Unlock()
	if started {
		s.end()
	}
	return started
}

// end stops all input for good and releases what's held. It closes the
// channels too, so that a viewer that lost only one of them notices.
func (s *inputStream) end() {
	s.mu.Lock()
	first := !s.ended
	s.ended, s.pending, s.pastes = true, nil, nil
	if first {
		s.release()
	}
	channels := []inputChannel{s.reliable, s.fast}
	s.mu.Unlock()
	if first {
		for _, dc := range channels {
			if dc != nil {
				_ = dc.Close()
			}
		}
	}
}

// onReliable applies a message from the reliable channel.
func (s *inputStream) onReliable(e input.Event) {
	s.mu.Lock()
	switch {
	case s.ended:
	case e.Type == "input-start" && s.fastLost:
		// The viewer switched just as the channel closed.
		s.mu.Unlock()
		s.end()
		return
	case e.Type == "input-start":
		s.started = true
	case e.Type == "paste-text":
		if s.pastes == nil {
			s.pastes = make(map[uint32]string)
		}
		if len(s.pastes) < maxPastes {
			s.pastes[e.ID] = e.Code
		}
	default:
		s.apply(e)
	}
	s.mu.Unlock()
	s.pump()
}

// onFast applies a packet from the fast channel and acknowledges it.
func (s *inputStream) onFast(data []byte) error {
	var p fastPacket
	if len(data) > maxFastPacket {
		return errors.New("fast input packet too large")
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	if p.First == 0 || len(p.Events) == 0 {
		return errors.New("malformed fast input packet")
	}
	s.mu.Lock()
	if s.ended || s.fastLost {
		s.mu.Unlock()
		return nil
	}
	if s.pending == nil {
		s.pending = make(map[uint64]input.Event)
	}
	for i, e := range p.Events {
		if seq := p.First + uint64(i); seq > s.seq && seq-s.seq <= maxFastAhead {
			s.pending[seq] = e
		}
	}
	s.mu.Unlock()
	s.pump()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return nil
	}
	ack, err := json.Marshal(fastAck{ID: p.ID, Seq: s.seq})
	if err != nil {
		return err
	}
	// The viewer repeats what an unsent ack would have covered.
	_ = s.fast.SendText(string(ack))
	return nil
}

func (s *inputStream) next() (input.Event, bool) {
	e, ok := s.pending[s.seq+1]
	if !ok || !s.started || s.ended {
		return e, false
	}
	if e.Type == "paste" {
		if e.Code, ok = s.pastes[e.ID]; !ok {
			return e, false
		}
		delete(s.pastes, e.ID)
	}
	s.seq++
	delete(s.pending, s.seq)
	return e, true
}

// step applies the events that are due, up to a limit, and reports whether
// to call it again.
func (s *inputStream) step() bool {
	for range maxInputStep {
		e, ok := s.next()
		if !ok {
			return false
		}
		if e.Type == "reset" {
			s.skipUntil = time.Time{}
		} else if time.Now().Before(s.skipUntil) {
			continue
		}
		s.apply(e)
		switch e.Type {
		case "copy", "paste", "caret", "resize", "target", "d":
			return true // these wait on other apps
		}
	}
	return true
}

// pump applies the events that are due. It lets go of mu after slow ones,
// since cursor updates for all viewers can be waiting on it.
func (s *inputStream) pump() {
	for more := true; more; {
		s.mu.Lock()
		more = s.step()
		s.mu.Unlock()
	}
}
