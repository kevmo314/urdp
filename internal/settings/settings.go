// Package settings persists host configuration and manages boot startup.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type Values struct {
	FPS     int    `json:"fps"`
	Bitrate int    `json:"bitrate"`
	Audio   int    `json:"audio"`
	Encoder string `json:"encoder"`
}

func Defaults() Values { return Values{FPS: 60, Bitrate: 20000, Audio: 128} }

func (v Values) Validate() error {
	if v.FPS < 1 || v.FPS > 240 {
		return errors.New("frame rate must be between 1 and 240")
	}
	if v.Bitrate < 100 || v.Bitrate > 200000 {
		return errors.New("video bitrate must be between 100 and 200000 kbps")
	}
	if v.Audio != 0 && (v.Audio < 6 || v.Audio > 510) {
		return errors.New("audio bitrate must be 0 or between 6 and 510 kbps")
	}
	if len(v.Encoder) > 100 {
		return errors.New("encoder name is too long")
	}
	return nil
}

func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "urdp", "settings.json"), nil
}

// Load overlays saved values on the defaults, so new options get defaults too.
func Load(path string) (Values, error) {
	v := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, err
	}
	return v, v.Validate()
}

type Startup interface {
	Enabled() (bool, error)
	Set(bool) error
}

type State struct {
	Values
	StartOnStartup   bool     `json:"startOnStartup"`
	StartupSupported bool     `json:"startupSupported"`
	Active           Values   `json:"active"`
	RestartRequired  bool     `json:"restartRequired"`
	Overrides        []string `json:"overrides"`
}

type Store struct {
	mu        sync.Mutex
	path      string
	saved     Values
	active    Values
	overrides []string
	startup   Startup
}

func New(path string, saved, active Values, overrides []string, startup Startup) *Store {
	return &Store{path: path, saved: saved, active: active, overrides: overrides, startup: startup}
}

func (s *Store) state() (State, error) {
	state := State{Values: s.saved, Active: s.active, RestartRequired: s.saved != s.active, Overrides: s.overrides, StartupSupported: s.startup != nil}
	if s.startup != nil {
		enabled, err := s.startup.Enabled()
		if err != nil {
			return state, err
		}
		state.StartOnStartup = enabled
	}
	return state, nil
}

func (s *Store) Get() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state()
}

// Update registers startup immediately; stream settings take effect on restart.
// If saving fails, restore the previous startup registration.
func (s *Store) Update(v Values, startup bool) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := v.Validate(); err != nil {
		return State{}, err
	}
	prev, err := s.state()
	if err != nil {
		return State{}, err
	}
	if startup && s.startup == nil {
		return State{}, errors.New("automatic startup is only supported on Windows")
	}
	changed := startup != prev.StartOnStartup
	if changed {
		if err := s.startup.Set(startup); err != nil {
			return State{}, err
		}
	}
	if err := save(s.path, v); err != nil {
		if changed {
			err = errors.Join(err, s.startup.Set(prev.StartOnStartup))
		}
		return State{}, err
	}
	s.saved = v
	prev.Values = v
	prev.StartOnStartup = startup
	prev.RestartRequired = v != s.active
	return prev, nil
}

func save(path string, v Values) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err := replaceFile(f.Name(), path); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	return nil
}
