package vdev

import (
	"net"
	"testing"
	"time"
)

func TestUDPGamepad(t *testing.T) {
	game, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	t.Setenv("URDP_GAMEPAD_UDP", game.LocalAddr().String())
	pad, err := OpenGamepad()
	if err != nil {
		t.Fatal(err)
	}
	var b [64]byte
	// receive returns the first packet that want accepts.
	receive := func(want func([]byte) bool) *net.UDPAddr {
		t.Helper()
		_ = game.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			n, from, err := game.ReadFromUDP(b[:])
			if err != nil {
				t.Fatal(err)
			}
			if n != udpPadSize || string(b[:4]) != "UPAD" || b[4] != 0 {
				t.Fatalf("packet % x", b[:n])
			}
			if want(b[:n]) {
				return from
			}
		}
	}
	var s GamepadState
	s.Buttons[0], s.Buttons[15], s.Buttons[7] = 1, 1, 1 // A, right, RT
	s.Axes = [4]float64{-1, -1, 0, 1}                   // left stick up-left, right stick down
	if err := pad.Update(s); err != nil {
		t.Fatal(err)
	}
	want := string([]byte{1, 0, 0, 0x08, 0x10, 0, 255, 0x01, 0x80, 0xff, 0x7f, 0, 0, 0x01, 0x80})
	pressed := func(p []byte) bool { return string(p[5:]) == want }
	from := receive(pressed)
	receive(pressed) // the repeat, without another update

	if _, err := game.WriteToUDP([]byte{'U', 'P', 'A', 'D', 0, 0, 0, 0, 0x34, 0x12, 0x78, 0x56}, from); err != nil {
		t.Fatal(err)
	}
	rumble := pad.(FeedbackGamepad).Rumble()
	for range 2 { // the speeds, then their refresh
		select {
		case r := <-rumble:
			if r != (Rumble{0x1234, 0x5678}) {
				t.Fatalf("rumble %+v", r)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no rumble")
		}
	}
	if err := pad.Close(); err != nil {
		t.Fatal(err)
	}
	receive(func(p []byte) bool { return p[5] == 0 })
	if err := pad.Update(s); err == nil {
		t.Fatal("update after close")
	}
}

func TestUDPGamepadNeedsLoopback(t *testing.T) {
	t.Setenv("URDP_GAMEPAD_UDP", "192.0.2.1:9")
	if _, err := OpenGamepad(); err == nil {
		t.Fatal("sent the pad off the machine")
	}
}
