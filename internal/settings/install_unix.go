//go:build linux || darwin

package settings

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// StartupCommand is called after flag.Parse, before initializing the server.
func StartupCommand() (bool, error) {
	if *startupAction == "" {
		return false, nil
	}
	return true, runStartupAction(*startupAction)
}

// platformAction sets up a service of this user, which can reach their
// desktop. exe runs from where it is.
func platformAction(action, exe, config string) error {
	if os.Getuid() == 0 && os.Getenv("SUDO_USER") != "" {
		return errors.New("run this without sudo: the service belongs to your user")
	}
	path, err := servicePath()
	if err != nil {
		return err
	}
	// os.Args is urdp -startup-action install [flags]; the last -config wins.
	command := append([]string{exe}, os.Args[3:]...)
	return setup(&userService{path: path, command: append(command, "-config", config)}, action)
}

type userService struct {
	path    string
	command []string
}

// writeFile keeps the file private, as it can hold the password.
func (s *userService) writeFile(content string) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return err
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(s.path, []byte(content), 0600)
}

func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, args[0], err, bytes.TrimSpace(out))
	}
	return nil
}
