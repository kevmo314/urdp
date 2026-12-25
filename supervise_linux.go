package main

import (
	"log"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"
)

// servingEnv marks the child process that serves.
const servingEnv = "URDP_SERVING"

// supervise runs the server in a child process and starts it again if it
// crashes, as a graphics driver or codec library can take the process down.
// The X server of -screen belongs to the parent, so applications survive, and
// viewers reconnect. It returns only in the child.
func supervise() {
	if os.Getenv(servingEnv) != "" {
		os.Unsetenv(servingEnv)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	runtime.LockOSThread() // Pdeathsig follows the thread, not the process
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	for quick := 0; ; {
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Args[0] = os.Args[0]
		cmd.Env = append(os.Environ(), servingEnv+"=1")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
		started := time.Now()
		if err := cmd.Start(); err != nil {
			log.Fatal(err)
		}
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case s := <-stop:
			cmd.Process.Signal(s)
			<-done
			os.Exit(0)
		case <-done:
		}
		if !crashed(cmd.ProcessState) {
			os.Exit(max(cmd.ProcessState.ExitCode(), 0))
		}
		if time.Since(started) > time.Minute {
			quick = 0
		}
		if quick++; quick > 5 {
			log.Fatalf("server crashed %d times in a row (%v), giving up", quick, cmd.ProcessState)
		}
		log.Printf("server crashed (%v), restarting", cmd.ProcessState)
		time.Sleep(200 * time.Millisecond)
	}
}

// crashed tells a crash from a deliberate exit. Go's runtime exits with 2
// after a panic or a fault in C code; errors urdp reports itself exit with 1.
func crashed(s *os.ProcessState) bool {
	if ws := s.Sys().(syscall.WaitStatus); ws.Signaled() {
		switch ws.Signal() {
		case syscall.SIGSEGV, syscall.SIGBUS, syscall.SIGILL, syscall.SIGFPE, syscall.SIGABRT:
			return true
		}
		return false
	}
	return s.ExitCode() == 2
}
