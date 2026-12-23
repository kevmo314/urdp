//go:build linux

// Package xlib performs the process-wide Xlib setup that every package
// talking to the X server needs, exactly once, before any other Xlib call.
package xlib

/*
#cgo pkg-config: x11 xext
#include <X11/Xlib.h>
#include <X11/extensions/Xge.h>

static int ignore_errors(Display *d, XErrorEvent *e) { return 0; }

static void xlib_init(void) {
	XInitThreads();
	// BadWindow/BadMatch from windows vanishing mid-call must not abort.
	XSetErrorHandler(ignore_errors);
}

// This registers the display with libXext even if the server lacks XGE. Querying
// another extension only does so if the server has that one.
static int xlib_pin(void) {
	Display *d = XOpenDisplay(NULL);
	if (!d) return 0;
	int event, error;
	XGEQueryExtension(d, &event, &error);
	return 1;
}
*/
import "C"

import (
	"sync"
	"sync/atomic"
)

var (
	once     sync.Once
	mu       sync.Mutex
	pinned   bool
	attempts atomic.Uint64
)

// Init makes Xlib thread-safe and installs a non-fatal error handler. Call it
// before opening a display, and don't open one if it reports false: there was
// no X server to connect to.
//
// It also leaves one display open. libXext frees global state when the last
// display using an extension closes, without a lock, so a thread opening
// another one meanwhile corrupts the heap.
func Init() bool {
	once.Do(func() { C.xlib_init() })
	seen := attempts.Load()
	mu.Lock()
	defer mu.Unlock()
	// Callers that waited for a failed attempt share its result, as connecting
	// to an unreachable server can take minutes.
	if !pinned && attempts.Load() == seen {
		pinned = C.xlib_pin() != 0
		attempts.Add(1)
	}
	return pinned
}
