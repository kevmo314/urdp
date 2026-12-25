package main

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Where distributions and the NVIDIA container toolkit put the X driver.
var nvidiaModules = []string{
	"/usr/lib/x86_64-linux-gnu/nvidia/xorg",
	"/usr/lib/nvidia/xorg",
	"/usr/lib64/nvidia/xorg",
	"/usr/lib/xorg/modules",
	"/usr/lib64/xorg/modules",
}

// startScreen runs an X server without a monitor and points DISPLAY at it.
// NVIDIA's keeps presented frames on the GPU. Xvfb makes the driver read each
// one back, and vkQueuePresentKHR then blocks until the frame has rendered.
func startScreen(size string) error {
	w, h, err := parseSize(size)
	if err != nil {
		return err
	}
	name := "NVIDIA"
	display, err := startNVIDIA(w, h)
	if err != nil {
		log.Printf("screen: no NVIDIA X server (%v), using Xvfb", err)
		name = "Xvfb"
		// With the default request limit the NVIDIA driver sends a 1080p
		// frame as two PutImages, and a capture between them is torn.
		display, err = startX("Xvfb", "-screen", "0", fmt.Sprintf("%dx%dx24", w, h),
			"+extension", "GLX", "-maxbigreqsize", "127")
		if err != nil {
			return err
		}
	}
	os.Setenv("DISPLAY", display)
	log.Printf("screen: %s %dx%d; start applications with DISPLAY=%s", name, w, h, display)
	return nil
}

func parseSize(s string) (w, h int, err error) {
	a, b, ok := strings.Cut(s, "x")
	if ok {
		w, err = strconv.Atoi(a)
		if err == nil {
			h, err = strconv.Atoi(b)
		}
	}
	if !ok || err != nil || w < 16 || h < 16 || w > 16384 || h > 16384 {
		return 0, 0, fmt.Errorf("-screen must be WIDTHxHEIGHT, not %q", s)
	}
	return w, h, nil
}

func startNVIDIA(w, h int) (string, error) {
	gpu := nvidiaGPU("/proc/driver/nvidia/gpus", "/dev")
	if gpu == "" {
		return "", errors.New("no NVIDIA GPU")
	}
	bus, err := xorgBusID(gpu)
	if err != nil {
		return "", err
	}
	var modules []string
	found := false
	for _, dir := range nvidiaModules {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		modules = append(modules, dir)
		for _, sub := range []string{"", "drivers"} {
			if _, err := os.Stat(filepath.Join(dir, sub, "nvidia_drv.so")); err == nil {
				found = true
			}
		}
	}
	if !found {
		return "", errors.New("nvidia_drv.so is not installed")
	}
	dir, err := os.MkdirTemp("", "urdp-screen-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir) // Xorg has read it once it reports its display
	conf := filepath.Join(dir, "xorg.conf")
	if err := os.WriteFile(conf, []byte(xorgConfig(bus, w, h)), 0o600); err != nil {
		return "", err
	}
	args := []string{"-config", conf, "-modulepath", strings.Join(modules, ","),
		"-logfile", filepath.Join(dir, "xorg.log"), "-noreset", "-novtswitch", "-sharevts"}
	// Containers have no virtual terminals. Xorg only needs one it can open.
	if _, err := os.Stat("/dev/tty0"); errors.Is(err, os.ErrNotExist) {
		if err := os.Symlink("/dev/ptmx", "/dev/tty7"); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		args = append(args, "vt7")
	}
	return startX("Xorg", args...)
}

// nvidiaGPU returns the PCI address of the first GPU with a device node. A
// container's proc lists the host's other GPUs too.
func nvidiaGPU(proc, dev string) string {
	gpus, _ := os.ReadDir(proc)
	for _, gpu := range gpus {
		info, _ := os.ReadFile(filepath.Join(proc, gpu.Name(), "information"))
		for _, line := range strings.Split(string(info), "\n") {
			minor, ok := strings.CutPrefix(line, "Device Minor:")
			if !ok {
				continue
			}
			if _, err := os.Stat(filepath.Join(dev, "nvidia"+strings.TrimSpace(minor))); err == nil {
				return gpu.Name()
			}
		}
	}
	return ""
}

// xorgBusID converts a PCI address such as 0000:0a:00.0 to Xorg's decimal form.
func xorgBusID(addr string) (string, error) {
	var domain, bus, dev, fn int
	if _, err := fmt.Sscanf(addr, "%x:%x:%x.%x", &domain, &bus, &dev, &fn); err != nil {
		return "", fmt.Errorf("PCI address %q: %w", addr, err)
	}
	return fmt.Sprintf("PCI:%d@%d:%d:%d", bus, domain, dev, fn), nil
}

func xorgConfig(bus string, w, h int) string {
	return fmt.Sprintf(`Section "ServerFlags"
	Option "AutoAddDevices" "false"
	Option "AutoAddGPU" "false"
EndSection
Section "Device"
	Identifier "gpu"
	Driver "nvidia"
	BusID "%s"
	Option "AllowEmptyInitialConfiguration" "true"
	Option "UseDisplayDevice" "None"
EndSection
Section "Screen"
	Identifier "screen"
	Device "gpu"
	DefaultDepth 24
	SubSection "Display"
		Depth 24
		Virtual %d %d
	EndSubSection
EndSection
`, bus, w, h)
}

// startX runs an X server that picks a free display, and returns the display
// once it accepts clients. The server exits with urdp.
func startX(name string, args ...string) (string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer r.Close()
	cmd := exec.Command(name, append(args, "-displayfd", "3", "-nolisten", "tcp")...)
	cmd.ExtraFiles = []*os.File{w}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	// The signal is sent when the thread that started the server exits.
	started := make(chan error)
	exited := make(chan error, 1)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	go func() {
		runtime.LockOSThread()
		err := cmd.Start()
		started <- err
		if err == nil {
			exited <- cmd.Wait()
		}
	}()
	err = <-started
	w.Close()
	if err != nil {
		return "", err
	}
	r.SetReadDeadline(time.Now().Add(20 * time.Second))
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		cmd.Process.Kill()
		<-exited
		return "", fmt.Errorf("%s did not start: %s", name, lastError(out.String()))
	}
	go func() {
		log.Fatalf("screen: %s exited: %v", name, <-exited)
	}()
	return ":" + strings.TrimSpace(line), nil
}

// lastError picks the X server's own reason out of its output.
func lastError(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i, l := range lines {
		if strings.Contains(l, "Fatal server error") && i+1 < len(lines) {
			return strings.TrimSpace(strings.TrimPrefix(lines[i+1], "(EE)"))
		}
	}
	return lines[len(lines)-1]
}
