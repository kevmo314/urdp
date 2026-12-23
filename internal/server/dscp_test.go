//go:build linux || darwin

package server

import (
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMarkedNet(t *testing.T) {
	n, err := newMarkedNet(DefaultDSCP)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		network    string
		ip         net.IP
		level, opt int
	}{
		{"udp4", net.IPv4(127, 0, 0, 1), unix.IPPROTO_IP, unix.IP_TOS},
		{"udp6", net.IPv6loopback, unix.IPPROTO_IPV6, unix.IPV6_TCLASS},
	} {
		t.Run(tc.network, func(t *testing.T) {
			l, err := n.ListenUDP(tc.network, &net.UDPAddr{IP: tc.ip})
			if err != nil {
				t.Skip(err)
			}
			defer l.Close()
			d, err := n.DialUDP(tc.network, nil, l.LocalAddr().(*net.UDPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			for name, c := range map[string]any{"listen": l, "dial": d} {
				// Pion's fast paths depend on the concrete type.
				u, ok := c.(*net.UDPConn)
				if !ok {
					t.Fatalf("%s: got %T", name, c)
				}
				raw, err := u.SyscallConn()
				if err != nil {
					t.Fatal(err)
				}
				var got int
				if cerr := raw.Control(func(fd uintptr) { got, err = unix.GetsockoptInt(int(fd), tc.level, tc.opt) }); cerr != nil || err != nil {
					t.Fatal(cerr, err)
				}
				if got != DefaultDSCP<<2 {
					t.Errorf("%s: traffic class %#x, want %#x", name, got, DefaultDSCP<<2)
				}
			}
		})
	}
}
