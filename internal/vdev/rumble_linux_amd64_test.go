package vdev

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// Exercise the evdev ABI from the game's side of a real uinput device.
func checkRumble(t *testing.T, node string, pad *uinputGamepad) {
	if pad.Rumble() == nil {
		t.Skip("write-only uinput")
	}
	fd, err := syscall.Open(node, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err == syscall.EACCES {
		t.Skip("evdev node is read-only")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	// linux/input.h struct ff_effect on amd64. The union starts at byte 16.
	var effect [24]uint16
	effect[0], effect[1], effect[5], effect[8], effect[9] = 0x50, 0xffff, 1500, 50000, 2000
	upload := func() {
		t.Helper()
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x40304580, uintptr(unsafe.Pointer(&effect))); e != 0 {
			t.Fatal(e)
		}
	}
	play := func(value int32) {
		t.Helper()
		if _, err := syscall.Write(fd, appendEvent(nil, 0x15, effect[1], value)); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want Rumble) {
		t.Helper()
		select {
		case got := <-pad.Rumble():
			if got != want {
				t.Fatalf("motor levels %v want %v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("no rumble %v", want)
		}
	}
	upload()
	play(1)
	expect(Rumble{50000, 2000})
	effect[8], effect[9] = 100, 65535
	upload()
	expect(Rumble{100, 65535})
	play(0)
	expect(Rumble{})
	effect[5] = 35
	upload()
	play(1)
	expect(Rumble{100, 65535})
	expect(Rumble{})
	play(1)
	expect(Rumble{100, 65535})
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x40044581, uintptr(effect[1])); e != 0 {
		t.Fatal(e)
	}
	expect(Rumble{})
}

func TestEvdevRumble(t *testing.T) {
	gp, err := OpenGamepad()
	if errors.Is(err, ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer gp.Close()
	g := gp.(*uinputGamepad)
	sys, err := g.sysname()
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		evs, _ := filepath.Glob(filepath.Join("/sys/devices/virtual/input", sys, "event*"))
		if len(evs) > 0 {
			node := "/dev/input/" + filepath.Base(evs[0])
			if _, err := os.Stat(node); err == nil {
				checkRumble(t, node, g)
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no evdev node")
}
