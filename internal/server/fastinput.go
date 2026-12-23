package server

import (
	"encoding/json"
	"errors"
	"math"

	"github.com/kevmo314/urdp/internal/input"
)

// fastInputLabel names the unordered, no-retransmit channel that carries keys,
// buttons and wheel events. A viewer resends every event the host hasn't
// acknowledged, so a lost packet costs a few milliseconds instead of an SCTP
// retransmission timeout, and never holds back what follows it.
const fastInputLabel = "input-fast"

// fastInputReady is sent on the reliable channel once both are open. Viewers
// use only the reliable channel until then, which is also how they behave
// with a host that predates the fast one.
const fastInputReady = `{"t":"input-ready"}`

const (
	maxFastPacket      = 4096 // viewers stay under one datagram
	maxWaitingReliable = 64
)

// orderedEvent is an input event plus its place among the messages on the
// other channel. Both are optional: viewers that only use the reliable
// channel send neither.
type orderedEvent struct {
	input.Event
	// N on a reliable message is its ordinal. On a fast event it's the
	// reliable message that must be applied first.
	N uint64 `json:"n"`
	// F on a reliable message is the fast event that must be applied first.
	F uint64 `json:"f"`
}

type fastPacket struct {
	ID     uint64         `json:"p"` // echoed in the ack, to measure round trips
	First  uint64         `json:"s"` // sequence number of Events[0], from 1
	Events []orderedEvent `json:"e"`
}

type fastAck struct {
	ID  uint64 `json:"p"`
	Seq uint64 `json:"ack"`
}

// inputOrder merges the fast and reliable channels back into the order the
// viewer sent them in, applying each event exactly once. Callers serialize.
type inputOrder struct {
	apply   func(input.Event)
	release func() // lifts everything held

	seq     uint64 // last fast event applied
	rel     uint64 // last numbered reliable message applied
	blocked *fastPacket
	waiting []orderedEvent
}

// fast applies the new events in a packet and returns the acknowledgement.
func (o *inputOrder) fast(data []byte) (fastAck, error) {
	var p fastPacket
	if len(data) > maxFastPacket {
		return fastAck{}, errors.New("fast input packet too large")
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fastAck{}, err
	}
	if p.First == 0 || len(p.Events) == 0 {
		return fastAck{}, errors.New("malformed fast input packet")
	}
	// Packets start at the oldest unacknowledged event, so a gap means the
	// viewer gave up on some. A key release may have been among them.
	if o.seq != math.MaxUint64 && p.First > o.seq+1 {
		o.release()
		o.seq = p.First - 1
	}
	o.packet(&p)
	o.drain()
	return fastAck{ID: p.ID, Seq: o.seq}, nil
}

func (o *inputOrder) packet(p *fastPacket) {
	for i, e := range p.Events {
		seq := p.First + uint64(i)
		if seq <= o.seq {
			continue
		}
		if e.N > o.rel {
			o.blocked = p // retried as soon as the reliable message arrives
			return
		}
		o.seq = seq
		o.apply(e.Event)
	}
}

// reliable applies a message from the reliable channel once the fast events
// sent before it have been.
func (o *inputOrder) reliable(e orderedEvent) {
	o.waiting = append(o.waiting, e)
	if len(o.waiting) > maxWaitingReliable {
		o.waiting[0].F = 0 // don't buffer without bound
	}
	o.drain()
}

func (o *inputOrder) drain() {
	for len(o.waiting) > 0 && o.waiting[0].F <= o.seq {
		e := o.waiting[0]
		o.waiting = o.waiting[1:]
		o.apply(e.Event)
		o.rel = max(o.rel, e.N)
		if p := o.blocked; p != nil {
			o.blocked = nil
			o.packet(p)
		}
	}
}

// closeFast lifts what the fast channel may have left held and stops
// reliable messages from waiting for events that can't arrive anymore.
func (o *inputOrder) closeFast() {
	o.release()
	o.seq, o.blocked = math.MaxUint64, nil
	o.drain()
}
