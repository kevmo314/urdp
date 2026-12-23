package server

import (
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// sendBuffer is doubled by Linux, to just over the 212992 bytes the kernel
// queues for a neighbor it can't resolve. No larger: on a link slower than the
// video, a full buffer is delay.
const sendBuffer = 128 << 10

var checkSendBuffer sync.Once

// growSendBuffer keeps a viewer that vanished from the local network from
// freezing everyone else on its source. Once its ARP entry expires, the kernel
// holds packets to it for up to 3s, and drops the oldest only when that queue
// is full. A socket's default buffer is the same size, so it can fill first.
// Writes then block, and with them the encoder loop all viewers share.
func growSendBuffer(c *net.UDPConn) {
	if sendBufferSize(c) < grownSize() { // the host's default may be larger
		_ = c.SetWriteBuffer(sendBuffer)
	}
	checkSendBuffer.Do(func() {
		if size, queue := sendBufferSize(c), neighborQueue(); size > 0 && size <= queue {
			log.Printf("UDP send buffer is %d bytes, and the kernel queues %d for an unreachable viewer: one that vanishes may freeze others. Raise net.core.wmem_max, or lower unres_qlen_bytes in net.ipv4.neigh and net.ipv6.neigh.", size, queue)
		}
	})
}

// grownSize is what asking for sendBuffer gives on this host, which may cap it
// below its own default.
var grownSize = sync.OnceValue(func() int {
	c, err := net.ListenUDP("udp", nil)
	if err != nil {
		return 2 * sendBuffer
	}
	defer c.Close()
	_ = c.SetWriteBuffer(sendBuffer)
	return sendBufferSize(c)
})

func sendBufferSize(c *net.UDPConn) (size int) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0
	}
	_ = raw.Control(func(fd uintptr) { size, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUF) })
	return size
}

// neighborQueue returns the largest limit of any interface.
func neighborQueue() (limit int) {
	files, _ := filepath.Glob("/proc/sys/net/ipv[46]/neigh/*/unres_qlen_bytes")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		limit = max(limit, n)
	}
	return limit
}
