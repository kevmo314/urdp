package capture

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestVulkanFrameLease(t *testing.T) {
	t.Setenv("DISPLAY", ":5.0")
	for _, window := range []uint32{0, 7, 8} {
		dir := t.TempDir()
		addr := &net.UnixAddr{Name: filepath.Join(dir, ":5-7"), Net: "unixpacket"}
		listener, err := net.ListenUnix("unixpacket", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		reader := vkReader{dir: dir}
		defer reader.close()
		file, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		var packet [48]byte
		for i, v := range []uint32{0x55564431, window, 32, 32, 44, 0, 4096} {
			binary.LittleEndian.PutUint32(packet[4*i:], v)
		}
		ack := make(chan bool, 1)
		go func() {
			c, e := listener.AcceptUnix()
			if e != nil {
				ack <- false
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			_, _, e = c.WriteMsgUnix(packet[:], unix.UnixRights(int(file.Fd())), nil)
			var data [1]byte
			n, _ := c.Read(data[:])
			ack <- e == nil && n == 1 && data[0] == 1
		}()
		match := func(w uint32) bool { return w == 7 }
		f, ok := reader.read(time.Second, 0, 32, 32, match)
		if ok != (window == 7) {
			t.Fatalf("window %d accepted=%v", window, ok)
		}
		if ok {
			b := f.GPU.(VulkanBuffer)
			if !b.BGRA || b.Bytes != 4096 || b.Generation == 0 {
				t.Fatal(b)
			}
			if _, e := unix.FcntlInt(uintptr(b.FD), unix.F_GETFD, 0); e != nil {
				t.Fatal(e)
			}
			reader.read(time.Second, 0, 32, 32, match)
		}
		if got := <-ack; got != ok {
			t.Fatal("wrong acknowledgement", got)
		}
		reader.close()
	}
}
