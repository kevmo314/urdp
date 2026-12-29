package settings

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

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
	// Resolve this before elevating, which can change the account.
	config := flag.Lookup("config").Value.String()
	if config == "" {
		path, err := DefaultPath()
		if err != nil {
			return err
		}
		config = path
	}
	config, err := filepath.Abs(config)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	startup := startupFor(exe, config)
	elevated := windows.GetCurrentProcessToken().IsElevated()
	switch action {
	case "enable", "disable":
		if !elevated {
			return errors.New("boot startup setup requires administrator rights")
		}
		return logged(func() error { return startup.setService(action == "enable") })
	case "install", "uninstall":
	default:
		return errors.New("invalid startup action")
	}
	if elevated {
		err = logged(func() error {
			if action == "install" {
				return install(exe, config)
			}
			return uninstall()
		})
	} else {
		err = startup.elevate(action)
	}
	if err != nil {
		return err
	}
	if err := removeRunKey(); err != nil {
		return err
	}
	if action == "install" {
		fmt.Println("urdp is running as a service and will start with Windows.")
	} else {
		fmt.Println("Removed the urdp service. Settings were kept.")
	}
	return nil
}

// logged keeps a failure in the service's log too: an elevated child has no
// terminal of its own.
func logged(f func() error) error {
	err := f()
	if err != nil {
		if out, openErr := openLog(); openErr == nil {
			log.New(out, "", log.LstdFlags).Printf("service setup: %v", err)
			out.Close()
		}
	}
	return err
}

// installPath is where only administrators can replace what runs as SYSTEM.
func installPath() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "urdp", "urdp.exe"), nil
}

// install copies exe to Program Files and (re)starts the service with it. If
// that fails, the previous version and service configuration come back.
func install(exe, config string) (err error) {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	dst, err := installPath()
	if err != nil {
		return err
	}
	previous, err := serviceConfig(m)
	if err != nil {
		return err
	}
	wasRunning, err := stopService(m)
	if err != nil {
		return err
	}
	backup := dst + ".old"
	replaced, configured := false, false
	defer func() {
		if err == nil {
			_ = os.Remove(backup)
			return
		}
		if configured {
			_, _ = stopService(m)
			err = errors.Join(err, restoreService(m, previous))
		}
		if _, statErr := os.Stat(backup); replaced && statErr == nil {
			err = errors.Join(err, replaceRunning(backup, dst))
		}
		if wasRunning {
			err = errors.Join(err, startService(m))
		}
	}()

	addr := flag.Lookup("addr").Value.String()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%s is in use; quit the urdp that is already running, then try again: %w", addr, err)
	}
	ln.Close()

	if !sameFile(exe, dst) {
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		if err := copyFile(exe, dst+".new"); err != nil {
			return err
		}
		if _, statErr := os.Stat(dst); statErr == nil {
			if err := copyFile(dst, backup); err != nil {
				return err
			}
		}
		if err := replaceRunning(dst+".new", dst); err != nil {
			return err
		}
		replaced = true
	}
	configured = true
	if err := startupFor(dst, config).setService(true); err != nil {
		return err
	}
	if err := startService(m); err != nil {
		return err
	}
	return waitListening(addr)
}

func uninstall() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if _, err := stopService(m); err != nil {
		return err
	}
	if err := restoreService(m, nil); err != nil {
		return err
	}
	dst, err := installPath()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if sameFile(exe, dst) {
		return nil // a program can't delete itself while it runs
	}
	return retry(func() error {
		if err := os.Remove(dst); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

// serviceConfig returns nil if there is no service.
func serviceConfig(m *mgr.Mgr) (*mgr.Config, error) {
	service, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer service.Close()
	config, err := service.Config()
	return &config, err
}

// restoreService undoes setService, deleting the service if previous is nil.
func restoreService(m *mgr.Mgr, previous *mgr.Config) error {
	service, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer service.Close()
	if previous == nil {
		return service.Delete()
	}
	return service.UpdateConfig(*previous)
}

// stopService reports whether it was running. No service is not an error.
func stopService(m *mgr.Mgr) (bool, error) {
	service, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer service.Close()
	status, err := service.Control(svc.Stop)
	if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stop service: %w", err)
	}
	for deadline := time.Now().Add(20 * time.Second); status.State != svc.Stopped; {
		if time.Now().After(deadline) {
			return true, errors.New("the running service didn't stop")
		}
		time.Sleep(100 * time.Millisecond)
		if status, err = service.Query(); err != nil {
			return true, err
		}
	}
	return true, nil
}

func startService(m *mgr.Mgr) error {
	service, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer service.Close()
	// The service restarts a server that exits. This covers itself.
	if err := service.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}}, 86400); err != nil {
		return fmt.Errorf("set service recovery: %w", err)
	}
	if err := service.Start(); err != nil {
		return fmt.Errorf("start service: %w", err)
	}
	return nil
}

func waitListening(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), time.Second)
		if err == nil {
			return conn.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the service started but urdp isn't listening on %s; see %s: %w", addr, logPath(), err)
		}
	}
}

func sameFile(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// replaceRunning waits for a process that just stopped to let go of dst.
func replaceRunning(src, dst string) error {
	return retry(func() error { return replaceFile(src, dst) })
}

func retry(f func() error) error {
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if err := f(); err == nil || time.Now().After(deadline) {
			return err
		}
	}
}
