package settings

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const installedNote = "It will start when you log in. To start it at boot instead, for example with -screen, run: loginctl enable-linger"

func servicePath() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "systemd", "user", "urdp.service"), err
}

func (s *userService) logs() string { return "journalctl --user -u urdp" }

func (s *userService) stop() error {
	if _, err := os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return run("systemctl", "--user", "stop", "urdp")
}

func (s *userService) start() error { return run("systemctl", "--user", "restart", "urdp") }

func (s *userService) write() error {
	screen := flag.Lookup("screen").Value.String() != ""
	if err := s.writeFile(unit(s.command, os.Getenv("URDP_PASSWORD"), screen)); err != nil {
		return err
	}
	if err := run("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	return run("systemctl", "--user", "enable", "urdp")
}

func (s *userService) remove() error {
	if _, err := os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := run("systemctl", "--user", "disable", "urdp"); err != nil {
		return err
	}
	if err := os.Remove(s.path); err != nil {
		return err
	}
	return run("systemctl", "--user", "daemon-reload")
}

// unit retries until the desktop session has given systemd its DISPLAY,
// unless urdp starts a screen of its own.
func unit(command []string, password string, screen bool) string {
	percent := strings.NewReplacer("%", "%%")
	exec := "ExecStart=" + percent.Replace(strconv.Quote(command[0]))
	for _, arg := range command[1:] { // variables only expand after the program
		exec += " " + strings.ReplaceAll(percent.Replace(strconv.Quote(arg)), "$", "$$")
	}
	service := exec + "\n"
	if !screen {
		service = `ExecStartPre=/bin/sh -c 'test -n "$DISPLAY" || { echo "no desktop session: DISPLAY is not set"; exit 1; }'` + "\n" + service
	}
	if password != "" {
		service += "Environment=" + percent.Replace(strconv.Quote("URDP_PASSWORD="+password)) + "\n"
	}
	return `[Unit]
Description=urdp remote desktop
StartLimitIntervalSec=0

[Service]
` + service + `Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`
}
