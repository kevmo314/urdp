package input

import (
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestResizeWindowClientPixels(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	inj, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer inj.Close()
	// A hidden, resizable top-level window owned by this thread.
	user := windows.NewLazySystemDLL("user32.dll")
	class, _ := windows.UTF16PtrFromString("STATIC")
	hwnd, _, err := user.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), 0,
		0x00cf0000, 0, 0, 640, 480, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer user.NewProc("DestroyWindow").Call(hwnd)
	d := Dispatcher{WindowID: uint64(hwnd), Inj: inj}
	if err := d.Apply(Event{Type: "resize", Width: 906, Height: 682}); err != nil {
		t.Fatal(err)
	}
	var rect [4]int32
	if ok, _, err := user.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
		t.Fatal(err)
	}
	if rect[2] != 906 || rect[3] != 682 {
		t.Fatalf("client rect = %v", rect)
	}
}
