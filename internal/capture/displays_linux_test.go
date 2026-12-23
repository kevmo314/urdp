package capture

import (
	"sync"
	"testing"
)

// Without the display xlib.Init leaves open, libXext frees state that other
// threads are using, which corrupts the heap and kills the process.
func TestListDisplaysConcurrently(t *testing.T) {
	if _, err := Displays(); err != nil {
		t.Skip(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				if _, err := Displays(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}
