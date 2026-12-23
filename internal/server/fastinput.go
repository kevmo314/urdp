package server

import (
	"encoding/json"
	"errors"
	"sync"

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
	// Viewers have at most eight packets in flight.
	maxFastAhead = 1024
	maxPastes    = 8
	maxInputStep = 64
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

// inputStream puts a viewer's input back in order. Everything that depends on
// order is an event in this one sequence, and an event is applied only after
// all those before it. None are ever skipped: a viewer that can't make
// progress reconnects, and closing the stream drops what wasn't applied.
//
// Pasted text is too big for a packet. It comes on the reliable channel, and
// the paste event waits for it.
type inputStream struct {
	seq     uint64 // last event applied
	started bool   // earlier input on the reliable channel was applied
	closed  bool
	pending map[uint64]input.Event
	pastes  map[uint32]string
}

// receive stores a packet's events until step can apply them.
func (s *inputStream) receive(data []byte) (id uint64, err error) {
	var p fastPacket
	if len(data) > maxFastPacket {
		return 0, errors.New("fast input packet too large")
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return 0, err
	}
	if p.First == 0 || len(p.Events) == 0 {
		return 0, errors.New("malformed fast input packet")
	}
	if s.pending == nil {
		s.pending = make(map[uint64]input.Event)
	}
	for i, e := range p.Events {
		if seq := p.First + uint64(i); !s.closed && seq > s.seq && seq-s.seq <= maxFastAhead {
			s.pending[seq] = e
		}
	}
	return p.ID, nil
}

// paste stores the text for a paste event.
func (s *inputStream) paste(e input.Event) {
	if s.pastes == nil {
		s.pastes = make(map[uint32]string)
	}
	if !s.closed && len(s.pastes) < maxPastes {
		s.pastes[e.ID] = e.Code
	}
}

func (s *inputStream) next() (input.Event, bool) {
	e, ok := s.pending[s.seq+1]
	if !ok || !s.started {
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
func (s *inputStream) step(apply func(input.Event)) bool {
	for range maxInputStep {
		e, ok := s.next()
		if !ok {
			return false
		}
		apply(e)
		switch e.Type {
		case "copy", "paste", "caret", "resize": // these wait on other apps
			return true
		}
	}
	return true
}

func (s *inputStream) close() {
	s.closed, s.pending, s.pastes = true, nil, nil
}

// pump applies the events that are due. It lets go of mu between slow ones,
// since cursor updates for all viewers can be waiting on it.
func (s *inputStream) pump(mu sync.Locker, apply func(input.Event)) {
	for more := true; more; {
		mu.Lock()
		more = s.step(apply)
		mu.Unlock()
	}
}

// handle processes a packet and returns the acknowledgement.
func (s *inputStream) handle(mu sync.Locker, data []byte, apply func(input.Event)) (string, error) {
	mu.Lock()
	id, err := s.receive(data)
	mu.Unlock()
	if err != nil {
		return "", err
	}
	s.pump(mu, apply)
	mu.Lock()
	defer mu.Unlock()
	b, err := json.Marshal(fastAck{ID: id, Seq: s.seq})
	return string(b), err
}

// control handles the reliable channel's part of the stream. It reports
// whether the message was one.
func (s *inputStream) control(mu sync.Locker, e input.Event, apply func(input.Event)) bool {
	if e.Type != "input-start" && e.Type != "paste-text" {
		return false
	}
	mu.Lock()
	if e.Type == "input-start" {
		s.started = true
	} else {
		s.paste(e)
	}
	mu.Unlock()
	s.pump(mu, apply)
	return true
}
