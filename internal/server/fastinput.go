package server

import (
	"encoding/json"
	"errors"
	"sync"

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
	maxAckBuffer = 8192 // about 200 acknowledgements
)

type fastPacket struct {
	ID     uint64        `json:"p"` // echoed in the ack, to measure round trips
	Gen    uint64        `json:"g"`
	First  uint64        `json:"s"` // sequence number of Events[0], from 1
	Events []input.Event `json:"e"`
}

type fastAck struct {
	ID  uint64 `json:"p"`
	Gen uint64 `json:"g,omitempty"`
	Seq uint64 `json:"ack"`
}

// reliableInput is a message on the reliable channel. Only paste-text has a
// generation.
type reliableInput struct {
	input.Event
	Gen uint64 `json:"g"`
}

// inputChannel is the part of a webrtc.DataChannel the stream uses.
type inputChannel interface {
	ReadyState() webrtc.DataChannelState
	BufferedAmount() uint64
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
// Sequences belong to a generation. Whenever the host lifts what's held
// because the viewer may be cut off, it moves to the next one, drops
// everything from older ones and says so in its acknowledgements. A viewer
// that hears of a newer generation, or starts a newer one itself, discards
// what it hasn't seen applied and starts again at sequence 1. Until the host
// has noticed an interruption itself or heard of one, packets sent before it
// still apply.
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

	gen     uint64
	seq     uint64 // last event applied in this generation
	pending map[uint64]input.Event
	pastes  map[uint32]string
}

// restarted lifts what's held and moves to the next generation, because the
// viewer was or may have been cut off. Older input would run without the
// modifiers and buttons it was meant for, or at a screen its user never saw.
func (s *inputStream) restarted() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.announced {
		s.restartLocked(s.gen + 1)
	} else {
		s.release()
	}
}

func (s *inputStream) restartLocked(gen uint64) {
	s.release()
	s.gen, s.seq, s.pending, s.pastes = gen, 0, nil, nil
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
func (s *inputStream) onReliable(e reliableInput) {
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
		if e.Gen < s.gen {
			break
		}
		if e.Gen > s.gen {
			s.restartLocked(e.Gen)
		}
		if len(s.pastes) >= maxPastes {
			// Viewers don't do this. Its paste event could never be applied.
			s.mu.Unlock()
			s.end()
			return
		}
		if s.pastes == nil {
			s.pastes = make(map[uint32]string)
		}
		s.pastes[e.ID] = e.Code
	default:
		s.apply(e.Event)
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
	if p.Gen > s.gen {
		s.restartLocked(p.Gen)
	}
	if s.pending == nil {
		s.pending = make(map[uint64]input.Event)
	}
	for i, e := range p.Events {
		if p.Gen < s.gen {
			break // the ack tells the viewer
		}
		if seq := p.First + uint64(i); seq > s.seq && seq-s.seq <= maxFastAhead {
			s.pending[seq] = e
		}
	}
	s.mu.Unlock()
	s.pump()

	s.mu.Lock()
	defer s.mu.Unlock()
	// Acks are cumulative, and the viewer repeats what a missing one would
	// have covered. Don't queue them for a viewer that isn't reading.
	if s.ended || s.fast.BufferedAmount() > maxAckBuffer {
		return nil
	}
	ack, err := json.Marshal(fastAck{ID: p.ID, Gen: s.gen, Seq: s.seq})
	if err != nil {
		return err
	}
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
