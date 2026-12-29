package settings

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

var startupAction = flag.String("startup-action", "", "internal service setup")

// InstallArgs turns "urdp install [flags]" and "urdp uninstall" into the
// internal flag for it, leaving the server's own flags for the service.
func InstallArgs(args []string) []string {
	if len(args) < 2 || (args[1] != "install" && args[1] != "uninstall") {
		return args
	}
	return append([]string{args[0], "-startup-action", args[1]}, args[2:]...)
}

func runStartupAction(action string) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	config, err := Path(flag.Lookup("config").Value.String())
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := platformAction(action, exe, config); err != nil {
		return err
	}
	if action == "install" {
		fmt.Println("urdp is running as a service. " + installedNote)
	} else if action == "uninstall" {
		fmt.Println("Removed the urdp service. Settings were kept.")
	}
	return nil
}

// Path is the absolute path of the settings file; "" means the default one.
func Path(path string) (string, error) {
	if path == "" {
		var err error
		if path, err = DefaultPath(); err != nil {
			return "", err
		}
	}
	return filepath.Abs(path)
}

// service is how a platform runs urdp in the background.
type service interface {
	stop() error // succeeds if there is no service
	write() error
	start() error
	remove() error
	logs() string // where to look when it doesn't start
}

func setup(s service, action string) (err error) {
	if err := s.stop(); err != nil {
		return fmt.Errorf("stop service: %w", err)
	}
	if action == "uninstall" {
		return s.remove()
	}
	defer func() {
		if err != nil {
			_ = s.start() // don't leave an earlier install stopped
		}
	}()
	addr := flag.Lookup("addr").Value.String()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("can't use %s; if urdp is already running, quit it and try again: %w", addr, err)
	}
	ln.Close()
	if err := s.write(); err != nil {
		return err
	}
	if err := s.start(); err != nil {
		return fmt.Errorf("start service: %w", err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			return conn.Close()
		}
		if time.Now().After(deadline) {
			return errors.Join(fmt.Errorf("the service started but urdp isn't listening on %s; see %s", addr, s.logs()), err)
		}
	}
}
