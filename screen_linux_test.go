package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestParseSize(t *testing.T) {
	if w, h, err := parseSize("1920x1080"); err != nil || w != 1920 || h != 1080 {
		t.Fatal(w, h, err)
	}
	for _, s := range []string{"", "1920", "1920x", "x1080", "0x0", "1920x1080x24", "99999x1080"} {
		if _, _, err := parseSize(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestXorgBusID(t *testing.T) {
	for in, want := range map[string]string{
		"0000:01:00.0": "PCI:1@0:0:0",
		"0001:c1:1f.2": "PCI:193@1:31:2",
	} {
		if got, err := xorgBusID(in); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := xorgBusID("gpu0"); err == nil {
		t.Error("gpu0 accepted")
	}
}

func TestStartX(t *testing.T) {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("no Xvfb")
	}
	if err := unix.Access("/tmp/.X11-unix", unix.W_OK); err == unix.EROFS {
		t.Skip("X sockets are read-only here, as under WSLg")
	}
	if _, err := startX("Xvfb", "-not-an-option"); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatal(err)
	}
	// startX ends the process when its server exits, so this one is left
	// for the parent-death signal.
	display, err := startX("Xvfb", "-screen", "0", "640x480x24", "-maxbigreqsize", "127")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/tmp/.X11-unix/X" + display[1:]); err != nil {
		t.Fatal(err)
	}
}
