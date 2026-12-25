package capture

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestVulkanLayer captures from a real Vulkan application. It needs a display,
// compilers, the Vulkan and XCB headers and a driver; Mesa's lavapipe will do.
func TestVulkanLayer(t *testing.T) {
	if os.Getenv("DISPLAY") == "" {
		t.Skip("no display")
	}
	build, dir := t.TempDir(), t.TempDir()
	app := filepath.Join(build, "vkpresent")
	for _, cmd := range [][]string{
		{"c++", "-O1", "-std=c++17", "-fPIC", "-shared", "-fvisibility=hidden", "-pthread", "../../hooks/vulkan/layer.cpp", "-o", filepath.Join(build, "liburdp-vk.so")},
		{"cc", "testdata/vkpresent.c", "-o", app, "-lvulkan", "-lxcb"},
		{"cp", "../../hooks/vulkan/urdp.json", build},
	} {
		if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
			t.Skipf("%s: %v\n%s", cmd[0], err, out)
		}
	}
	t.Setenv("URDP_VK_DIR", dir)

	// start returns the application and its window ids.
	start := func(windows int, size ...string) (*exec.Cmd, []uint32) {
		t.Helper()
		cmd := exec.Command(app, append([]string{strconv.Itoa(windows)}, size...)...)
		cmd.Env = append(os.Environ(), "VK_ADD_LAYER_PATH="+build, "VK_INSTANCE_LAYERS=VK_LAYER_URDP_capture")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		lines := bufio.NewScanner(out)
		var ids []uint32
		for len(ids) < windows && lines.Scan() {
			id, err := strconv.ParseUint(lines.Text(), 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, uint32(id))
		}
		if len(ids) < windows {
			cmd.Wait()
			if cmd.ProcessState.ExitCode() == 2 {
				t.Skipf("no Vulkan driver for this display\n%s", stderr.String())
			}
			t.Fatalf("vkpresent: %v\n%s", cmd.ProcessState, stderr.String())
		}
		return cmd, ids
	}
	// expect reads frames of a window until several arrived in its color.
	expect := func(window uint32, w, h int, bgra [4]byte) {
		t.Helper()
		r := vkReader{dir: dir}
		defer r.close()
		frames := 0
		for deadline := time.Now().Add(5 * time.Second); frames < 5; {
			if time.Now().After(deadline) {
				t.Fatalf("window %x: %d frames", window, frames)
			}
			f, ok := r.read(50*time.Millisecond, 0, w, h, func(id uint32) bool { return id == window })
			if !ok || f == nil {
				time.Sleep(time.Millisecond)
				continue
			}
			frames++
			b := f.GPU.(VulkanBuffer)
			// Software drivers export ordinary memory, so its pixels can be read.
			// Lavapipe puts a header first, which moves them by whole pixels.
			mem, err := unix.Mmap(b.FD, 0, w*h*4, unix.PROT_READ, unix.MAP_SHARED)
			if err != nil {
				continue
			}
			for _, at := range []int{w * h * 2, (w*h - 1) * 4} {
				if !bytes.Equal(mem[at:at+4], bgra[:]) {
					t.Errorf("window %x: pixel % x, want % x", window, mem[at:at+4], bgra)
				}
			}
			unix.Munmap(mem)
		}
	}
	red, blue := [4]byte{0, 0, 255, 255}, [4]byte{255, 0, 0, 255}

	// Both windows of one application, in either order and again.
	app1, ids := start(2, "320", "240")
	expect(ids[1], 320, 240, blue)
	expect(ids[0], 320, 240, red)
	expect(ids[1], 320, 240, blue)

	// A new swapchain takes over the window's socket.
	if _, err := exec.LookPath("xdotool"); err == nil {
		if out, err := exec.Command("xdotool", "windowsize", "--sync", strconv.Itoa(int(ids[0])), "400", "300").CombinedOutput(); err != nil {
			t.Fatalf("resize: %v %s", err, out)
		}
		expect(ids[0], 400, 300, red)
	}

	// A frame that is still in use doesn't stop the next ones.
	reader := vkReader{dir: dir}
	conn := reader.dial(func(id uint32) bool { return id == ids[1] })
	if conn == nil {
		t.Fatal("no socket")
	}
	held := map[uint32]bool{}
	for len(held) < VulkanSlots {
		var packet [48]byte
		control := make([]byte, unix.CmsgSpace(4))
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, n, _, _, err := conn.ReadMsgUnix(packet[:], control)
		if err != nil {
			t.Fatalf("%d frames without returning one: %v", len(held), err)
		}
		if msgs, err := unix.ParseSocketControlMessage(control[:n]); err == nil && len(msgs) == 1 {
			fds, _ := unix.ParseUnixRights(&msgs[0])
			for _, fd := range fds {
				unix.Close(fd)
			}
		}
		slot := binary.LittleEndian.Uint32(packet[20:])
		if held[slot] {
			t.Fatalf("slot %d reused while held", slot)
		}
		held[slot] = true
	}
	conn.Close()
	expect(ids[1], 320, 240, blue)

	// Killed applications leave their sockets behind.
	app1.Process.Kill()
	app1.Wait()
	left, _ := os.ReadDir(dir)
	if len(left) != 2 {
		t.Fatalf("%d sockets left, want 2", len(left))
	}
	_, again := start(1, "320", "240")
	if again[0] != ids[0] {
		t.Logf("window %x reused as %x", ids[0], again[0])
	}
	expect(again[0], 320, 240, red)
	if n := len(left); n > 0 && !strings.HasPrefix(left[0].Name(), vulkanDisplay(os.Getenv("DISPLAY"))+"-") {
		t.Errorf("socket name %q", left[0].Name())
	}
}

func TestVulkanDisplay(t *testing.T) {
	for in, want := range map[string]string{
		":0": ":0", ":1.0": ":1", "10.0.0.2:3.1": "10.0.0.2:3", "/tmp/x:0": "_tmp_x:0", "": "",
	} {
		if got := vulkanDisplay(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
