package settings

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName = "urdp"
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
)

// NeedsAdmin reports whether Windows keeps this process's input from windows
// that run as administrator. It drops such clicks and keys without an error.
func NeedsAdmin() bool { return !windows.GetCurrentProcessToken().IsElevated() }

type windowsStartup struct{ command string }

// PlatformStartup keeps the absolute settings path and server arguments when
// Windows starts the service under LocalSystem, which has a different profile.
func PlatformStartup(configPath string) (Startup, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return startupFor(exe, configPath), nil
}

// startupFor runs exe at startup with this process's arguments.
func startupFor(exe, configPath string) *windowsStartup {
	args := append([]string(nil), os.Args[1:]...)
	// A service does not inherit the interactive user's environment. Carry the
	// effective password into its arguments so boot startup keeps authentication.
	explicitPassword := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "password" {
			explicitPassword = true
		}
	})
	if password := flag.Lookup("password"); !explicitPassword && password != nil && password.Value.String() != "" {
		args = append(args, "-password", password.Value.String())
	}
	return &windowsStartup{command: startupCommand(exe, args, configPath)}
}

func startupCommand(exe string, args []string, configPath string) string {
	command := []string{exe}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch name {
		case "boot-service", "boot-worker":
			continue
		case "config", "startup-action":
			if !inline {
				i++
			}
			continue
		}
		command = append(command, arg)
		// Consume values with their flag, even when a password looks like an
		// internal flag. Boolean flags have no separate value in Go's parser.
		boolean := false
		if f := flag.Lookup(name); f != nil {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok {
				boolean = b.IsBoolFlag()
			}
		}
		if !inline && !boolean && i+1 < len(args) {
			i++
			command = append(command, args[i])
		}
	}
	command = append(command, "-config", configPath)
	return windows.ComposeCommandLine(command)
}

// Read through HKLM instead of requesting administrator-only SCM access, so
// ordinary interactive launches can display the machine-wide startup setting.
func (s *windowsStartup) Enabled() (bool, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+serviceName, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer key.Close()
	start, _, err := key.GetIntegerValue("Start")
	return start == mgr.StartAutomatic, err
}

func (s *windowsStartup) Set(enabled bool) error {
	if windows.GetCurrentProcessToken().IsElevated() {
		if err := s.setService(enabled); err != nil {
			return err
		}
	} else {
		action := "disable"
		if enabled {
			action = "enable"
		}
		if err := s.elevate(action); err != nil {
			return err
		}
	}
	return removeRunKey()
}

// removeRunKey removes the old per-user sign-in entry in the original caller's
// profile, including when UAC was approved with a different administrator account.
func removeRunKey() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove old sign-in startup: %w", err)
	}
	defer key.Close()
	err = key.DeleteValue("urdp")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func (s *windowsStartup) setService(enabled bool) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	service, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		if !enabled {
			return nil
		}
		args, err := windows.DecomposeCommandLine(s.command)
		if err != nil {
			return err
		}
		service, err = m.CreateService(serviceName, args[0], mgr.Config{
			DisplayName:      "urdp remote desktop",
			Description:      "Starts urdp in the physical console session at boot, before sign-in.",
			StartType:        mgr.StartAutomatic,
			ServiceStartName: "LocalSystem",
		}, append([]string{"-boot-service"}, args[1:]...)...)
		if err != nil {
			return fmt.Errorf("install boot service: %w", err)
		}
		defer service.Close()
		// Do not start a second server while the interactive one owns the port.
		return nil
	}
	if err != nil {
		return err
	}
	defer service.Close()
	config, err := service.Config()
	if err != nil {
		return err
	}
	config.StartType = mgr.StartDisabled
	if enabled {
		config.StartType = mgr.StartAutomatic
		config.BinaryPathName = s.command + " -boot-service"
		config.ServiceStartName = "LocalSystem"
		config.DelayedAutoStart = false
	}
	return service.UpdateConfig(config)
}
