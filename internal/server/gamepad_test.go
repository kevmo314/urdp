package server

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/kevmo314/urdp/internal/vdev"
)

func TestGamepadCongestion(t *testing.T) {
	pad := &fakePad{states: make(chan vdev.GamepadState, 16)}
	opens := 0
	g := &gamepads{open: func() (vdev.Gamepad, error) {
		opens++
		if opens > 1 {
			t.Fatal("late snapshot resurrected gamepad")
		}
		return pad, nil
	}}
	send := func(msg string) { g.handle([]byte(msg)) }
	send(`{"i":0,"seq":1,"edge":1}`)
	// The fast press is lost. The fast release must not skip the tap.
	release := `{"i":0,"seq":3,"edge":3,"b":[0]}`
	send(release)
	send(`{"i":0,"seq":2,"edge":2,"b":[1]}`)
	send(release)
	// A newer snapshot with a held button beats the ordered press.
	send(`{"i":0,"seq":6,"edge":4,"b":[1],"a":[1]}`)
	send(`{"i":0,"seq":5,"edge":4,"b":[1],"a":[0.5]}`)
	send(`{"i":0,"seq":4,"edge":4,"b":[1]}`)
	send(`{"i":0,"seq":7,"edge":5,"b":[0]}`)
	send(`{"i":0,"seq":7,"edge":5,"b":[0]}`)
	send(`{"i":0,"seq":9,"edge":6,"gone":true}`)
	send(`{"i":0,"seq":8,"edge":5,"a":[1]}`)
	g.close()
	send(`{"i":0,"seq":10,"edge":7}`)
	want := [][2]float64{{0, 0}, {1, 0}, {0, 0}, {1, 1}, {0, 0}}
	if len(pad.states) != len(want) {
		t.Fatalf("got %d updates, want %d", len(pad.states), len(want))
	}
	for i, w := range want {
		st := <-pad.states
		if got := [2]float64{st.Buttons[0], st.Axes[0]}; got != w {
			t.Fatalf("update %d: button and stick = %v, want %v", i, got, w)
		}
	}
}

// Simulate a fast path losing every second transition and delivering
// surviving packets in reverse order, with the ordered copies delayed.
func TestGamepadDelayedReliableDelivery(t *testing.T) {
	const n = 1000
	pad := &fakePad{states: make(chan vdev.GamepadState, 2*n)}
	g := &gamepads{open: func() (vdev.Gamepad, error) { return pad, nil }}
	defer g.close()
	send := func(i int) {
		g.handle([]byte(fmt.Sprintf(`{"i":0,"seq":%d,"edge":%d,"b":[%d]}`, i, i, i%2)))
	}
	for start := 1; start <= n; start += 10 {
		for i := start + 8; i >= start; i -= 2 {
			send(i)
		}
		for i := start; i < start+10; i++ {
			send(i)
		}
	}
	if len(pad.states) != n {
		t.Fatalf("got %d transitions, want %d", len(pad.states), n)
	}
	for i := 1; i <= n; i++ {
		if got := (<-pad.states).Buttons[0]; got != float64(i%2) {
			t.Fatalf("transition %d: got %v", i, got)
		}
	}
}

func TestPadProbe(t *testing.T) {
	pad := &fakePad{states: make(chan vdev.GamepadState, 4)}
	g := &gamepads{open: func() (vdev.Gamepad, error) { return pad, nil }}
	defer g.close()
	press := []byte(`{"i":0,"seq":1,"edge":1,"probe":12345678901,"b":[1]}`)
	if g.handle(press) != 12345678901 || len(pad.states) != 1 {
		t.Fatal("missing applied probe")
	}
	if g.handle(press) != 0 || g.handle([]byte(`{"i":0,"seq":3,"edge":3,"probe":2}`)) != 0 ||
		g.handle([]byte(`{"i":0,"seq":2,"edge":2,"gone":true,"probe":3}`)) != 0 {
		t.Fatal("acknowledged duplicate, skipped edge or unplug")
	}
}

type rumblePad struct {
	*fakePad
	feedback chan vdev.Rumble
}

func (p *rumblePad) Rumble() <-chan vdev.Rumble { return p.feedback }
func (p *rumblePad) Close() error               { close(p.feedback); return p.fakePad.Close() }

// Unplugging a viewer's pad, or losing the viewer, must reach a program that
// reads pads from URDP_GAMEPAD_UDP as a disconnect and not as an idle pad.
func TestGamepadUDPDisconnect(t *testing.T) {
	game, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	t.Setenv("URDP_GAMEPAD_UDP", game.LocalAddr().String())
	g := &gamepads{open: vdev.OpenGamepad}
	defer g.close()
	// wait returns once slot reports the wanted connection state.
	wait := func(slot, connected byte) {
		t.Helper()
		var b [64]byte
		_ = game.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			n, err := game.Read(b[:])
			if err != nil {
				t.Fatalf("slot %d never reported connected=%d: %v", slot, connected, err)
			}
			if n == 20 && b[4] == slot && b[5] == connected {
				return
			}
		}
	}
	g.handle([]byte(`{"i":0,"seq":1,"edge":1,"b":[1]}`))
	wait(0, 1)
	g.handle([]byte(`{"i":1,"seq":1,"edge":1}`))
	wait(1, 1)
	g.handle([]byte(`{"i":0,"seq":2,"edge":2,"gone":true}`))
	wait(0, 0)
	g.handle([]byte(`{"i":0,"seq":3,"edge":3}`)) // plugged in again
	wait(0, 1)
	g.close() // the viewer left
	wait(1, 0)
}

// A button held while the host lets go of everything must not count as
// pressed twice. Sticks and triggers have no press to repeat, so they resume.
func TestGamepadHeldAcrossInterruption(t *testing.T) {
	pad := &fakePad{states: make(chan vdev.GamepadState, 16)}
	g := &gamepads{open: func() (vdev.Gamepad, error) { return pad, nil }}
	defer g.close()
	// apply returns A, B, RT and the left stick after a message.
	apply := func(msg string) [4]float64 {
		t.Helper()
		g.handle([]byte(msg))
		if len(pad.states) != 1 {
			t.Fatalf("%s: %d updates, want 1", msg, len(pad.states))
		}
		st := <-pad.states
		return [4]float64{st.Buttons[0], st.Buttons[1], st.Buttons[7], st.Axes[0]}
	}
	expect := func(got, want [4]float64) {
		t.Helper()
		if got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	expect(apply(`{"i":0,"seq":1,"edge":1,"b":[1,0,0,0,0,0,0,1],"a":[1]}`), [4]float64{1, 0, 1, 1})
	for range 2 { // disconnected, then restarted
		g.center()
		expect([4]float64{(<-pad.states).Buttons[0]}, [4]float64{})
	}
	expect(apply(`{"i":0,"seq":2,"edge":1,"b":[1,0,0,0,0,0,0,1],"a":[1]}`), [4]float64{0, 0, 1, 1})
	expect(apply(`{"i":0,"seq":3,"edge":2,"b":[1,1]}`), [4]float64{0, 1, 0, 0})
	expect(apply(`{"i":0,"seq":4,"edge":3,"b":[0,1]}`), [4]float64{0, 1, 0, 0})
	expect(apply(`{"i":0,"seq":5,"edge":4,"b":[1,1]}`), [4]float64{1, 1, 0, 0})

	// A release from before the restart isn't applied, but it still makes the
	// next press a new one.
	g.restarted(1)
	<-pad.states
	g.handle([]byte(`{"i":0,"seq":6,"edge":5,"b":[0,1]}`))
	if len(pad.states) != 0 {
		t.Fatal("applied a state from before the restart")
	}
	expect(apply(`{"i":0,"seq":7,"edge":6,"restart":1,"b":[1,1]}`), [4]float64{1, 0, 0, 0})
}
