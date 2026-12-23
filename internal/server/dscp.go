package server

import (
	"net"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// DefaultDSCP is AF41, the interactive video class (RFC 8837). Everything
// for a viewer shares one UDP flow, so it gets one class: video is nearly
// all of the traffic. Wi-Fi puts AF41 in its video queue, ahead of ordinary
// traffic. EF would claim the voice queue, which is meant for small packets
// and which networks often police.
const DefaultDSCP = 34

// markedNet marks the UDP sockets ICE opens and sizes their send buffers. It
// returns them unwrapped: pion has faster paths for a plain *net.UDPConn.
type markedNet struct {
	*stdnet.Net
	dscp int // 0 leaves them unmarked
}

func newMarkedNet(dscp int) (transport.Net, error) {
	n, err := stdnet.NewNet()
	if err != nil {
		return nil, err
	}
	return &markedNet{n, dscp}, nil
}

func (n *markedNet) prepare(c *net.UDPConn) {
	if n.dscp > 0 {
		setDSCP(c, n.dscp)
	}
	growSendBuffer(c)
}

func (n *markedNet) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	c, err := net.ListenUDP(network, addr)
	if err != nil {
		return nil, err
	}
	// Leave mDNS alone.
	if addr == nil || !addr.IP.IsMulticast() {
		n.prepare(c)
	}
	return c, nil
}

// ListenPacket opens the sockets used to reach TURN servers.
func (n *markedNet) ListenPacket(network, addr string) (net.PacketConn, error) {
	c, err := n.Net.ListenPacket(network, addr)
	if u, ok := c.(*net.UDPConn); ok && err == nil {
		n.prepare(u)
	}
	return c, err
}

// DialUDP opens the sockets used to reach TURN servers over DTLS.
func (n *markedNet) DialUDP(network string, laddr, raddr *net.UDPAddr) (transport.UDPConn, error) {
	c, err := net.DialUDP(network, laddr, raddr)
	if err != nil {
		return nil, err
	}
	n.prepare(c)
	return c, nil
}
