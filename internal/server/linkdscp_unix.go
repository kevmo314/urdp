//go:build linux || darwin

package server

import (
	"net"
	"unsafe"

	"golang.org/x/sys/unix"
)

// markedConn keeps the DSCP mark on a QUIC socket. quic-go sets the traffic
// class of each packet itself, to carry ECN, which would clear the mark.
type markedConn struct {
	*net.UDPConn
	dscp int
}

func markQUIC(c *net.UDPConn, dscp int) net.PacketConn {
	setDSCP(c, dscp)
	return &markedConn{c, dscp}
}

func (c *markedConn) WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (int, int, error) {
	for rest := oob; len(rest) >= unix.SizeofCmsghdr; {
		h := (*unix.Cmsghdr)(unsafe.Pointer(&rest[0]))
		n := int(h.Len)
		if n < unix.CmsgLen(1) || n > len(rest) {
			break
		}
		if h.Level == unix.IPPROTO_IP && h.Type == unix.IP_TOS || h.Level == unix.IPPROTO_IPV6 && h.Type == unix.IPV6_TCLASS {
			// One byte, or a native-endian int on a little-endian machine.
			rest[unix.CmsgLen(0)] |= byte(c.dscp << 2)
		}
		rest = rest[min(len(rest), unix.CmsgSpace(n-unix.CmsgLen(0))):]
	}
	return c.UDPConn.WriteMsgUDP(b, oob, addr)
}
