package server

import (
	"net"
	"testing"
	"time"
	"unsafe"

	"github.com/quic-go/quic-go"
	"golang.org/x/sys/unix"
)

// Packets where quic-go sets the traffic class for ECN must keep the mark.
func TestQUICMarking(t *testing.T) {
	recv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	raw, _ := recv.SyscallConn()
	_ = raw.Control(func(fd uintptr) { err = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_RECVTOS, 1) })
	if err != nil {
		t.Fatal(err)
	}
	send, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer send.Close()
	// What quic-go attaches to a packet it marks ECT(0).
	oob := make([]byte, unix.CmsgSpace(4))
	h := (*unix.Cmsghdr)(unsafe.Pointer(&oob[0]))
	h.Level, h.Type = unix.IPPROTO_IP, unix.IP_TOS
	h.SetLen(unix.CmsgLen(4))
	oob[unix.CmsgLen(0)] = 2
	conn := markQUIC(send, DefaultDSCP).(quic.OOBCapablePacketConn)
	if _, _, err := conn.WriteMsgUDP([]byte("x"), oob, recv.LocalAddr().(*net.UDPAddr)); err != nil {
		t.Fatal(err)
	}
	buf, got := make([]byte, 2000), make([]byte, 128)
	_ = recv.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, n, _, _, err := recv.ReadMsgUDP(buf, got)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := unix.ParseSocketControlMessage(got[:n])
	if err != nil || len(msgs) != 1 {
		t.Fatal(msgs, err)
	}
	if tos := msgs[0].Data[0]; tos != DefaultDSCP<<2|2 {
		t.Errorf("traffic class %#x, want %#x", tos, DefaultDSCP<<2|2)
	}
}
