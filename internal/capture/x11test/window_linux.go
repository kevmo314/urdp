// Package x11test provides a window that only changes when the test asks.
package x11test

/*
#cgo pkg-config: x11
#include <X11/Xlib.h>

static Window create_window(Display *d) {
	Window w = XCreateSimpleWindow(d, DefaultRootWindow(d), 40, 30, 640, 480, 0, 0, 0);
	XStoreName(d, w, "urdp-capture-test");
	XMapWindow(d, w);
	XSync(d, False);
	return w;
}
*/
import "C"

import (
	"testing"

	"github.com/kevmo314/urdp/internal/xlib"
)

type Window struct {
	d  *C.Display
	id C.Window
}

func New(t *testing.T) *Window {
	t.Helper()
	if !xlib.Init() {
		t.Fatal("Xlib initialization failed")
	}
	d := C.XOpenDisplay(nil)
	if d == nil {
		t.Fatal("cannot open X display")
	}
	t.Cleanup(func() { C.XCloseDisplay(d) })
	return &Window{d, C.create_window(d)}
}

func (w *Window) ID() uint64 { return uint64(w.id) }

func (w *Window) Resize(width, height int) {
	C.XResizeWindow(w.d, w.id, C.uint(width), C.uint(height))
	C.XSync(w.d, C.False)
}

func (w *Window) Destroy() {
	C.XDestroyWindow(w.d, w.id)
	C.XSync(w.d, C.False)
}
