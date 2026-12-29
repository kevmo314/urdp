package settings

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	installedNote = "It will start when you log in. If macOS asks, allow urdp under System Settings > Privacy & Security (Screen Recording and Accessibility), then run this again."
	agentLabel    = "com.github.kevmo314.urdp"
)

func servicePath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", agentLabel+".plist"), err
}

func (s *userService) logs() string {
	return filepath.Join(filepath.Dir(s.path), "..", "Logs", "urdp.log")
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

// stop waits, as launchd refuses to load an agent it is still stopping.
func (s *userService) stop() error {
	for range 200 {
		if run("launchctl", "print", domain()+"/"+agentLabel) != nil {
			return nil
		}
		_ = run("launchctl", "bootout", domain()+"/"+agentLabel)
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("launchd didn't stop urdp")
}

func (s *userService) start() error { return run("launchctl", "bootstrap", domain(), s.path) }

func (s *userService) write() error {
	return s.writeFile(plist(s.command, os.Getenv("URDP_PASSWORD"), s.logs()))
}

func (s *userService) remove() error {
	if err := os.Remove(s.path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func plist(command []string, password, log string) string {
	str := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return "<string>" + b.String() + "</string>"
	}
	var args, env string
	for _, arg := range command {
		args += str(arg)
	}
	if password != "" {
		env = "<key>EnvironmentVariables</key><dict><key>URDP_PASSWORD</key>" + str(password) + "</dict>\n"
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key>` + str(agentLabel) + `
<key>ProgramArguments</key><array>` + args + `</array>
` + env + `<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ProcessType</key><string>Interactive</string>
<key>StandardOutPath</key>` + str(log) + `
<key>StandardErrorPath</key>` + str(log) + `
</dict></plist>
`
}
