package settings

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Windows can briefly refuse replacement while a scanner or reader holds a
// file without delete sharing. Keep the original intact and retry the rename;
// permanent permission errors still return within one second.
func replaceFile(from, to string) error {
	return retryLocked(func() error { return os.Rename(from, to) })
}

func retryLocked(f func() error) error {
	deadline := time.Now().Add(time.Second)
	delay := 10 * time.Millisecond
	for {
		err := f()
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) &&
			!errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
			!errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		time.Sleep(min(delay, remaining))
		delay = min(2*delay, 100*time.Millisecond)
	}
}
