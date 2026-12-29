package settings

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const installedNote = "It will start with Windows."

func platformAction(action, exe, config string) error {
	action, asked := strings.CutPrefix(action, "elevated-")
	if !windows.GetCurrentProcessToken().IsElevated() {
		if asked {
			return errors.New("service setup requires administrator rights")
		}
		if err := startupFor(exe, config).elevate(action); err != nil {
			return err
		}
	} else if err := serviceAction(action, exe, config); err != nil {
		// An elevated child has no terminal, so keep the reason in the log too.
		if out, openErr := openLog(); openErr == nil {
			log.New(out, "", log.LstdFlags).Printf("service setup: %v", err)
			out.Close()
		}
		return err
	}
	return removeRunKey()
}

func serviceAction(action, exe, config string) error {
	switch action {
	case "enable", "disable":
		return startupFor(exe, config).setService(action == "enable")
	case "install", "uninstall":
	default:
		return errors.New("invalid startup action")
	}
	// Only administrators can replace a program here, and it runs as SYSTEM.
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s := &bootStartup{exe: exe, dst: filepath.Join(root, "urdp", "urdp.exe"), config: config}
	s.Service, err = m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		s.Service = nil
	} else if err != nil {
		return err
	}
	s.m = m
	defer func() {
		if s.Service != nil {
			s.Close()
		}
	}()
	return setup(s, action)
}

// bootStartup is the installed service; Service is nil if there is none.
type bootStartup struct {
	*mgr.Service
	m                *mgr.Mgr
	exe, dst, config string
}

func (s *bootStartup) logs() string { return logPath() }

func (s *bootStartup) stop() error {
	if s.Service == nil {
		return nil
	}
	status, err := s.Control(svc.Stop)
	if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return nil
	}
	for deadline := time.Now().Add(20 * time.Second); err == nil && status.State != svc.Stopped; status, err = s.Query() {
		if time.Now().After(deadline) {
			return errors.New("timed out")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

func (s *bootStartup) write() error {
	if !sameFile(s.exe, s.dst) {
		if err := os.MkdirAll(filepath.Dir(s.dst), 0755); err != nil {
			return err
		}
		program, err := os.ReadFile(s.exe)
		if err != nil {
			return err
		}
		if err := os.WriteFile(s.dst+".new", program, 0755); err != nil {
			return err
		}
		if err := replaceFile(s.dst+".new", s.dst); err != nil {
			return err
		}
	}
	return startupFor(s.dst, s.config).setService(true)
}

func (s *bootStartup) start() (err error) {
	if s.Service == nil {
		if s.Service, err = s.m.OpenService(serviceName); err != nil {
			s.Service = nil
			return err
		}
	}
	return s.Start()
}

func (s *bootStartup) remove() error {
	if s.Service != nil {
		if err := s.Delete(); err != nil {
			return err
		}
	}
	if sameFile(s.exe, s.dst) {
		return nil // a program can't delete itself while it runs
	}
	if err := retryLocked(func() error { return os.Remove(s.dst) }); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func sameFile(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}
