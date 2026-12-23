package server

import (
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSendBufferExceedsNeighborQueue(t *testing.T) {
	queue := neighborQueue()
	if queue == 0 {
		t.Skip("no neighbor queue limit")
	}
	n, err := newMarkedNet(0) // as with -dscp 0
	if err != nil {
		t.Fatal(err)
	}
	c, err := n.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if size := sendBufferSize(c.(*net.UDPConn)); size <= queue {
		t.Errorf("send buffer %d, want more than the neighbor queue's %d", size, queue)
	}
}

// Sends to an address that doesn't answer ARP, in a network namespace of its
// own. Needs unprivileged user namespaces.
func TestVanishedViewerDoesNotBlockSends(t *testing.T) {
	const inside = "URDP_TEST_VANISHED"
	if os.Getenv(inside) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestVanishedViewerDoesNotBlockSends$", "-test.v")
		cmd.Env = append(os.Environ(), inside+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}
		out, err := cmd.CombinedOutput()
		if cmd.Process == nil {
			t.Skip("no user namespaces: ", err)
		}
		if strings.Contains(string(out), "--- SKIP") {
			t.Skipf("%s", out)
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	for _, args := range []string{
		"link add dev veth0 type veth peer name veth1",
		"addr add 10.7.0.1/24 dev veth0",
		"link set dev veth0 up",
		"link set dev veth1 up",
	} {
		if out, err := exec.Command("ip", strings.Fields(args)...).CombinedOutput(); err != nil {
			t.Skipf("ip %s: %v %s", args, err, out)
		}
	}
	n, err := newMarkedNet(0)
	if err != nil {
		t.Fatal(err)
	}
	c, err := n.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(10, 7, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Packets of one size rarely fill the buffer to the byte.
	buf := make([]byte, 1200)
	var slowest time.Duration
	for start := time.Now(); time.Since(start) < 2*time.Second; {
		sent := time.Now()
		_, _ = c.WriteTo(buf[:60+rand.IntN(1140)], &net.UDPAddr{IP: net.IPv4(10, 7, 0, 2), Port: 9})
		slowest = max(slowest, time.Since(sent))
		time.Sleep(time.Millisecond)
	}
	if slowest > 250*time.Millisecond {
		t.Errorf("a send blocked for %v", slowest)
	}
}
