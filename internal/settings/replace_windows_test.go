package settings

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func holdSettingsFile(t *testing.T, path string) windows.Handle {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func TestSaveRetriesWindowsFileLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := save(path, Defaults()); err != nil {
		t.Fatal(err)
	}
	handle := holdSettingsFile(t, path)
	// Release the real Windows handle after save encounters the sharing lock.
	released := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		released <- windows.CloseHandle(handle)
	}()
	next := Defaults()
	next.FPS = 30
	err := save(path, next)
	closeErr := <-released
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatalf("save with temporary lock: %v", err)
	}
	loaded, err := Load(path)
	if err != nil || loaded != next {
		t.Fatalf("loaded %+v, %v", loaded, err)
	}
}

func TestSavePersistentWindowsLockPreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	original := Defaults()
	if err := save(path, original); err != nil {
		t.Fatal(err)
	}
	handle := holdSettingsFile(t, path)
	defer windows.CloseHandle(handle)
	next := original
	next.FPS = 30
	start := time.Now()
	if err := save(path, next); err == nil {
		t.Fatal("expected locked destination to fail")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("retry took too long: %v", elapsed)
	}
	loaded, err := Load(path)
	if err != nil || loaded != original {
		t.Fatalf("original changed: %+v, %v", loaded, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != "settings.json" {
		t.Fatalf("temporary files left behind: %v", files)
	}
}
