//go:build linux || darwin

package server

import (
	"net"

	"golang.org/x/sys/unix"
)

const canMark = true

// setDSCP is best effort: an unmarked socket still works. Set both options,
// since only the one for the socket's address family applies. The low two
// bits are ECN and stay clear.
func setDSCP(c *net.UDPConn, dscp int) {
	raw, err := c.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_TOS, dscp<<2)
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_TCLASS, dscp<<2)
	})
}
