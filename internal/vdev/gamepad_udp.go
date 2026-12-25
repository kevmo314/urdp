package vdev

import (
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"sync"
	"time"
)

// udpGamepad hands the viewer's pad to a local program instead of creating
// a host device, for hosts without /dev/uinput such as containers.
//
// A pad packet is "UPAD", the slot, 1 while connected, two zero bytes and an
// XINPUT_GAMEPAD, little endian. It is repeated every padRepeat. The program
// answers with "UPAD", the slot, three zero bytes and the strong and weak
// motor speeds.
type udpGamepad struct {
	conn *net.UDPConn
	slot int

	mu     sync.Mutex
	packet [udpPadSize]byte
	closed bool

	motors   chan Rumble // from the reader
	feedback chan Rumble
	stop     chan struct{}
	done     chan struct{}
}

const (
	udpPadSize    = 20
	udpRumbleSize = 12
	padRepeat     = 250 * time.Millisecond
)

var udpSlots struct {
	sync.Mutex
	used [4]bool
}

// XInput's bits for the standard-mapping buttons. The triggers are analog
// and Guide isn't part of XInput's state.
var xinputBits = [16]uint16{
	0x1000, 0x2000, 0x4000, 0x8000, 0x0100, 0x0200, 0, 0,
	0x0020, 0x0010, 0x0040, 0x0080, 0x0001, 0x0002, 0x0004, 0x0008,
}

func openUDPGamepad(addr string) (Gamepad, error) {
	to, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("gamepad address: %w", err)
	}
	if !to.IP.IsLoopback() {
		return nil, fmt.Errorf("gamepad address %s is not a loopback address", addr)
	}
	udpSlots.Lock()
	defer udpSlots.Unlock()
	slot := 0
	for slot < len(udpSlots.used) && udpSlots.used[slot] {
		slot++
	}
	if slot == len(udpSlots.used) {
		return nil, fmt.Errorf("all %d gamepad slots are in use", slot)
	}
	conn, err := net.DialUDP("udp", nil, to)
	if err != nil {
		return nil, fmt.Errorf("gamepad: %w", err)
	}
	udpSlots.used[slot] = true
	g := &udpGamepad{
		conn: conn, slot: slot,
		motors: make(chan Rumble), feedback: make(chan Rumble, 1),
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	_ = g.Update(GamepadState{})
	go g.read()
	go g.run()
	return g, nil
}

func xinputPacket(slot int, connected bool, s GamepadState) (p [udpPadSize]byte) {
	copy(p[:], "UPAD")
	p[4] = byte(slot)
	if !connected {
		return p
	}
	p[5] = 1
	var buttons uint16
	for i, bit := range xinputBits {
		if s.Buttons[i] >= 0.5 {
			buttons |= bit
		}
	}
	binary.LittleEndian.PutUint16(p[8:], buttons)
	for i := range 2 {
		p[10+i] = byte(math.Round(max(0, min(1, s.Buttons[6+i])) * 255))
	}
	for i, v := range s.Axes {
		if i%2 == 1 {
			v = -v // XInput's sticks are positive upwards
		}
		binary.LittleEndian.PutUint16(p[12+2*i:], uint16(int16(math.Round(max(-1, min(1, v))*32767))))
	}
	return p
}

// Update never fails on a send: the program may not be running yet.
func (g *udpGamepad) Update(s GamepadState) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return net.ErrClosed
	}
	g.packet = xinputPacket(g.slot, true, s)
	_, _ = g.conn.Write(g.packet[:])
	return nil
}

func (g *udpGamepad) Rumble() <-chan Rumble { return g.feedback }

func (g *udpGamepad) read() {
	var b [64]byte
	for {
		n, err := g.conn.Read(b[:])
		if err != nil {
			select {
			case <-g.stop:
				return
			case <-time.After(padRepeat): // nobody listens there yet
				continue
			}
		}
		if n != udpRumbleSize || string(b[:4]) != "UPAD" || int(b[4]) != g.slot {
			continue
		}
		select {
		case g.motors <- Rumble{binary.LittleEndian.Uint16(b[8:]), binary.LittleEndian.Uint16(b[10:])}:
		case <-g.stop:
			return
		}
	}
}

func (g *udpGamepad) run() {
	defer close(g.done)
	defer close(g.feedback)
	repeat := time.NewTicker(padRepeat)
	defer repeat.Stop()
	var last Rumble
	for {
		select {
		case <-g.stop:
			return
		case last = <-g.motors:
			g.feel(last)
		case <-repeat.C:
			g.mu.Lock()
			_, _ = g.conn.Write(g.packet[:])
			g.mu.Unlock()
			// Refreshed so that clients can stop safely on link loss.
			if last != (Rumble{}) {
				g.feel(last)
			}
		}
	}
}

// feel keeps only the newest speeds for a slow viewer.
func (g *udpGamepad) feel(r Rumble) {
	select {
	case <-g.feedback:
	default:
	}
	g.feedback <- r
}

func (g *udpGamepad) Close() error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	g.mu.Unlock()
	close(g.stop)
	<-g.done
	p := xinputPacket(g.slot, false, GamepadState{})
	_, _ = g.conn.Write(p[:])
	err := g.conn.Close()
	udpSlots.Lock()
	udpSlots.used[g.slot] = false
	udpSlots.Unlock()
	return err
}
