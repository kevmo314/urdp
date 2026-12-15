package settings

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type fakeStartup struct {
	enabled bool
	err     error
}

func (f *fakeStartup) Enabled() (bool, error) { return f.enabled, nil }
func (f *fakeStartup) Set(v bool) error {
	if f.err != nil {
		return f.err
	}
	f.enabled = v
	return nil
}

func TestPersistenceAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "urdp", "settings.json")
	active, err := Load(path)
	if err != nil || active != Defaults() {
		t.Fatalf("missing file: %+v, %v", active, err)
	}
	startup := &fakeStartup{}
	store := New(path, active, active, nil, startup)
	next := active
	next.FPS = 30
	next.Audio = 0
	state, err := store.Update(next, true)
	if err != nil {
		t.Fatal(err)
	}
	if !state.RestartRequired || !state.StartOnStartup || state.Active != active {
		t.Fatalf("state: %+v", state)
	}
	loaded, err := Load(path)
	if err != nil || loaded != next {
		t.Fatalf("loaded: %+v, %v", loaded, err)
	}
	// Replacing an existing file must work too (including on Windows).
	if _, err := store.Update(active, false); err != nil {
		t.Fatal(err)
	}
	state, err = store.Get()
	if err != nil || state.RestartRequired || startup.enabled {
		t.Fatalf("restored state: %+v, %v", state, err)
	}
}

func TestUpdateFailures(t *testing.T) {
	t.Run("invalid values", func(t *testing.T) {
		startup := &fakeStartup{}
		path := filepath.Join(t.TempDir(), "settings.json")
		store := New(path, Defaults(), Defaults(), nil, startup)
		for _, modify := range []func(*Values){
			func(v *Values) { v.FPS = 0 }, func(v *Values) { v.FPS = 241 },
			func(v *Values) { v.Bitrate = -1 }, func(v *Values) { v.Audio = 1 },
		} {
			v := Defaults()
			modify(&v)
			if _, err := store.Update(v, true); err == nil {
				t.Fatal("invalid update succeeded")
			}
			if startup.enabled {
				t.Fatal("invalid update changed startup")
			}
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid update wrote file: %v", err)
		}
	})
	t.Run("startup failure", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.json")
		startup := &fakeStartup{err: errors.New("access denied")}
		store := New(path, Defaults(), Defaults(), nil, startup)
		if _, err := store.Update(Defaults(), true); err == nil {
			t.Fatal("expected startup failure")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("wrote settings despite startup failure")
		}
	})
	t.Run("save failure rolls back startup", func(t *testing.T) {
		path := t.TempDir() // A directory cannot be replaced by the settings file.
		startup := &fakeStartup{}
		store := New(path, Defaults(), Defaults(), nil, startup)
		v := Defaults()
		v.FPS = 30
		if _, err := store.Update(v, true); err == nil {
			t.Fatal("expected save failure")
		}
		state, err := store.Get()
		if err != nil || startup.enabled || state.Values != Defaults() {
			t.Fatalf("failed rollback: %+v, %v", state, err)
		}
	})
	t.Run("unsupported startup", func(t *testing.T) {
		store := New(filepath.Join(t.TempDir(), "settings.json"), Defaults(), Defaults(), nil, nil)
		if _, err := store.Update(Defaults(), true); err == nil {
			t.Fatal("enabled unsupported startup")
		}
	})
}

func TestLoadPartialAndInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"fps":30}`), 0600); err != nil {
		t.Fatal(err)
	}
	v, err := Load(path)
	if err != nil || v.FPS != 30 || v.Bitrate != Defaults().Bitrate {
		t.Fatalf("partial config: %+v %v", v, err)
	}
	if err := os.WriteFile(path, []byte(`{"fps":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("invalid config accepted")
	}
}
