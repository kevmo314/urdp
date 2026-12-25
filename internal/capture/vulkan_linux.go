package capture

import (
	"encoding/binary"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// VulkanBuffer is borrowed until the next Capture. The encoder must duplicate
// the descriptor before importing it. A generation reuses one buffer per slot.
type VulkanBuffer struct {
	FD         int
	Generation uint64
	Slot       int
	Bytes      uint64
	BGRA       bool
	Submitted  time.Time
}

// VulkanSlots is the number of buffers the layer cycles through.
const VulkanSlots = 4

var vkGeneration atomic.Uint64

// vulkanDir is where the Vulkan layer puts its sockets, or "" if there is no
// private place for them. See hooks/vulkan/layer.cpp.
func vulkanDir() string {
	if dir := os.Getenv("URDP_VK_DIR"); dir != "" {
		return dir
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "urdp-vk")
	}
	return ""
}

type vkReader struct {
	disabled                      bool
	dir                           string
	conn                          *net.UnixConn
	frame                         *VulkanBuffer
	id                            uint64
	nextBounds, retry, next, last time.Time
	window                        uint32
}

func (r *vkReader) close() {
	if r.frame != nil {
		unix.Close(r.frame.FD)
		r.frame = nil
	}
	if r.conn != nil {
		r.conn.Close()
		r.conn = nil
	}
	r.retry = time.Now().Add(time.Second)
}

func (r *vkReader) read(wait, interval time.Duration, w, h int, accepts func(uint32) bool) (*Frame, bool) {
	if r.dir == "" || time.Now().Before(r.retry) {
		return nil, false
	}
	if r.conn == nil {
		c := r.dial(accepts)
		if c == nil {
			r.close()
			return nil, false
		}
		r.conn = c
		r.id = vkGeneration.Add(1)
		r.window = 0
		r.last = time.Now()
		r.next = time.Time{}
	}
	deadline := time.Now().Add(max(wait, time.Millisecond))
	// Return credit early. Sleeping until the deadline before requesting
	// a frame loses a whole presentation when the two clocks line up.
	for {
		if r.frame != nil {
			slot := byte(r.frame.Slot)
			unix.Close(r.frame.FD)
			r.frame = nil
			r.conn.SetWriteDeadline(time.Now().Add(time.Millisecond * 5))
			if _, err := r.conn.Write([]byte{slot}); err != nil {
				r.close()
				return nil, false
			}
		}
		r.conn.SetReadDeadline(deadline)
		var packet [48]byte
		control := make([]byte, unix.CmsgSpace(4))
		n, o, flags, _, err := r.conn.ReadMsgUnix(packet[:], control)
		if err != nil {
			if os.IsTimeout(err) && time.Since(r.last) < 250*time.Millisecond {
				return nil, r.window != 0
			}
			r.close()
			return nil, false
		}
		msgs, err := unix.ParseSocketControlMessage(control[:o])
		if err != nil || len(msgs) != 1 {
			r.close()
			return nil, false
		}
		fds, err := unix.ParseUnixRights(&msgs[0])
		if err != nil || len(fds) != 1 {
			for _, fd := range fds {
				unix.Close(fd)
			}
			r.close()
			return nil, false
		}
		le := binary.LittleEndian
		window, format, slot := le.Uint32(packet[4:]), le.Uint32(packet[16:]), le.Uint32(packet[20:])
		size := le.Uint64(packet[24:])
		if n != len(packet) || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 ||
			le.Uint32(packet[:]) != 0x55564432 || int(le.Uint32(packet[8:])) != w || int(le.Uint32(packet[12:])) != h ||
			size < uint64(w*h*4) || size > 1<<31 ||
			(format != 37 && format != 43 && format != 44 && format != 50) ||
			slot >= VulkanSlots || window == 0 || (r.window != window && !accepts(window)) {
			unix.Close(fds[0])
			r.close()
			return nil, false
		}
		if r.window == 0 {
			log.Printf("Vulkan GPU capture %dx%d from window %#x", w, h, window)
		}
		r.window = window
		var ts unix.Timespec
		unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
		now := time.Now()
		stamp := func(offset int) time.Time {
			return now.Add(time.Duration(int64(le.Uint64(packet[offset:])) - ts.Nano()))
		}
		r.frame = &VulkanBuffer{fds[0], r.id, int(slot), size, format == 44 || format == 50, stamp(32)}
		r.last = now
		if r.waiting() {
			continue // a newer frame is ready
		}
		if wait > 0 && stamp(40).Before(r.next.Add(-min(3*time.Millisecond, interval/4))) && time.Now().Before(deadline) {
			continue
		}
		if r.next.Before(now.Add(-interval)) {
			r.next = now
		}
		r.next = r.next.Add(interval)
		return &Frame{Width: w, Height: h, GPU: *r.frame, Time: stamp(40)}, true
	}
}

// waiting reports whether another frame has arrived.
func (r *vkReader) waiting() bool {
	raw, err := r.conn.SyscallConn()
	if err != nil {
		return false
	}
	ready := false
	raw.Control(func(fd uintptr) {
		p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, _ := unix.Poll(p, 0)
		ready = n == 1 && p[0].Revents == unix.POLLIN
	})
	return ready
}

// dial connects to the layer's socket for an accepted window. Sockets that
// refuse were left by an application that died.
func (r *vkReader) dial(accepts func(uint32) bool) *net.UnixConn {
	entries, _ := os.ReadDir(r.dir)
	prefix := vulkanDisplay(os.Getenv("DISPLAY")) + "-"
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		window, err := strconv.ParseUint(id, 16, 32)
		if err != nil || !accepts(uint32(window)) {
			continue
		}
		addr := net.UnixAddr{Name: filepath.Join(r.dir, e.Name()), Net: "unixpacket"}
		if c, err := net.DialUnix("unixpacket", nil, &addr); err == nil {
			return c
		}
	}
	return nil
}

// vulkanDisplay drops the screen number, as the layer does.
func vulkanDisplay(display string) string {
	if i := strings.LastIndex(display, ":"); i >= 0 {
		if dot := strings.Index(display[i:], "."); dot >= 0 {
			display = display[:i+dot]
		}
	}
	return strings.ReplaceAll(display, "/", "_")
}
