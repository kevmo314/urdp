package capture

/*
#cgo pkg-config: x11 xext xcomposite xdamage xfixes xrandr
#ifndef _GNU_SOURCE
#define _GNU_SOURCE
#endif
#include <X11/Xlib.h>
#include <X11/Xutil.h>
#include <X11/Xatom.h>
#include <X11/extensions/XShm.h>
#include <X11/extensions/sync.h>
#include <X11/extensions/Xcomposite.h>
#include <X11/extensions/Xdamage.h>
#include <X11/extensions/Xfixes.h>
#include <X11/extensions/Xrandr.h>
#include <errno.h>
#include <poll.h>
#include <time.h>

#cgo nvgl vadri3 xpresent CFLAGS: -DURDP_PRESENT
#cgo nvgl vadri3 xpresent pkg-config: xpresent
#ifdef URDP_PRESENT
#include <X11/extensions/Xpresent.h>
#endif
#include <sys/ipc.h>
#include <sys/shm.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>

typedef struct {
	Display *dpy;
	Drawable target;
	Window win; // 0 when capturing the root window
	XShmSegmentInfo shm;
	XImage *img;
	int w, h;   // current image size
	int x, y;   // position of target in root coordinates
	int cx, cy, cw, ch; // crop of the root window (one monitor); cw == 0 for none
	Damage damage;
	int damage_event;
	int present_opcode;
	int64_t present_us, next_us, interval_us;
	XSyncFence fence;
	Pixmap gpu_pix; // server-side, never mapped into CPU memory
	// With MIT-SHM pixmaps, damaged areas are copied server-side straight
	// into our shared memory, so small updates cost almost nothing.
	Pixmap pix;
	GC gc;
	XserverRegion parts;  // damage accumulated since the last grab
	XRectangle *rects;    // dirty rectangles of the last grab, in image coordinates
	int nrects;           // 0 after a full grab
	int full;             // next grab must copy everything
} grabber;

static void grabber_free_image(grabber *g) {
	if (g->fence) { XSyncDestroyFence(g->dpy, g->fence); g->fence = 0; }
	if (g->gpu_pix) { XFreePixmap(g->dpy, g->gpu_pix); g->gpu_pix = 0; }
	if (g->pix) { XFreePixmap(g->dpy, g->pix); g->pix = 0; }
	if (g->gc) { XFreeGC(g->dpy, g->gc); g->gc = 0; }
	if (!g->img) return;
	XShmDetach(g->dpy, &g->shm);
	XDestroyImage(g->img);
	shmdt(g->shm.shmaddr);
	g->img = NULL;
}

static int grabber_alloc_image(grabber *g, Visual *vis, int depth, int w, int h) {
	grabber_free_image(g);
	g->img = XShmCreateImage(g->dpy, vis, depth, ZPixmap, NULL, &g->shm, w, h);
	if (!g->img) return -1;
	g->shm.shmid = shmget(IPC_PRIVATE, g->img->bytes_per_line * h, IPC_CREAT | 0600);
	if (g->shm.shmid < 0) { XDestroyImage(g->img); g->img = NULL; return -1; }
	g->shm.shmaddr = g->img->data = shmat(g->shm.shmid, NULL, 0);
	// Mark for deletion now; it is freed once both sides detach.
	shmctl(g->shm.shmid, IPC_RMID, NULL);
	if (g->shm.shmaddr == (char *)-1) { g->img->data = NULL; XDestroyImage(g->img); g->img = NULL; return -1; }
	g->shm.readOnly = False;
	if (!XShmAttach(g->dpy, &g->shm)) { shmdt(g->shm.shmaddr); XDestroyImage(g->img); g->img = NULL; return -1; }
	int maj, min;
	Bool pixmaps = False;
	if (XShmQueryVersion(g->dpy, &maj, &min, &pixmaps) && pixmaps && XShmPixmapFormat(g->dpy) == ZPixmap) {
		g->pix = XShmCreatePixmap(g->dpy, g->target, g->shm.shmaddr, &g->shm, w, h, depth);
		XGCValues v = { .subwindow_mode = IncludeInferiors, .graphics_exposures = False };
		g->gc = XCreateGC(g->dpy, g->pix, GCSubwindowMode | GCGraphicsExposures, &v);
	}
	XSync(g->dpy, False);
	g->w = w; g->h = h;
	g->full = 1;
	return 0;
}

// Window coordinates are local to the drawable. Only a monitor capture
// has a nonzero crop origin. Synchronize before the encoder binds the
// pixmap from its own X connection.
static void grabber_gpu_copy(grabber *g) {
	XCopyArea(g->dpy, g->target, g->gpu_pix, g->gc, g->cx, g->cy, g->w, g->h, 0, 0);
	// DRI3 consumers need the GL rendering commands flushed, not just
	// the X requests processed. Triggering a fence flushes glamor.
	if (g->fence) {
		XSyncTriggerFence(g->dpy, g->fence);
		XSyncAwaitFence(g->dpy, &g->fence, 1);
		XSyncResetFence(g->dpy, g->fence);
	}
	XSync(g->dpy, False);
}

static int matches_window(grabber *g, Window win) {
    if (!win || !g->win) return 0;
    if (win == g->win) return 1;
    Window root, parent, *children = NULL;
    unsigned int count;
    if (!XQueryTree(g->dpy,win,&root,&parent,&children,&count)) return 0;
    if (children) XFree(children);
    return parent == g->win;
}

static Pixmap grabber_gpu_pixmap(grabber *g) {
	if (!g->gpu_pix) {
		int major, minor;
		if (!XSyncInitialize(g->dpy, &major, &minor) || major < 3 || (major == 3 && minor < 1)) return 0;
		g->gpu_pix = XCreatePixmap(g->dpy, g->target, g->w, g->h, g->img->depth);
		g->fence = XSyncCreateFence(g->dpy, g->gpu_pix, False);
		if (!g->gc) {
			XGCValues v = { .subwindow_mode = IncludeInferiors, .graphics_exposures = False };
			g->gc = XCreateGC(g->dpy, g->gpu_pix, GCSubwindowMode | GCGraphicsExposures, &v);
		}
		XSync(g->dpy, False);
	}
	return g->gpu_pix;
}

static grabber *grabber_open(unsigned long win) {
	Display *dpy = XOpenDisplay(NULL);
	if (!dpy) return NULL;
	if (!XShmQueryExtension(dpy)) { XCloseDisplay(dpy); return NULL; }
	grabber *g = calloc(1, sizeof(grabber));
	if (!g) { XCloseDisplay(dpy); return NULL; }
	g->dpy = dpy;
	g->win = win;
	g->target = win ? win : DefaultRootWindow(dpy);
	if (win) {
		int ev, er;
		// Redirecting keeps an off-screen copy of the window so obscured
		// regions still capture correctly. Automatic mode leaves the
		// on-screen appearance unchanged.
		if (XCompositeQueryExtension(dpy, &ev, &er))
			XCompositeRedirectWindow(dpy, win, CompositeRedirectAutomatic);
	}
	int ev, er;
	if (XDamageQueryExtension(dpy, &ev, &er)) {
		g->damage_event = ev + XDamageNotify;
#ifdef URDP_PRESENT
		int opcode;
		if (XPresentQueryExtension(dpy, &opcode, &ev, &er)) {
			g->present_opcode = opcode;
			XPresentSelectInput(dpy, g->target, PresentCompleteNotifyMask);
		}
#endif
		g->damage = XDamageCreate(dpy, g->target, XDamageReportNonEmpty);
		if (XFixesQueryExtension(dpy, &ev, &er)) g->parts = XFixesCreateRegion(dpy, NULL, 0);
	}
	g->full = 1;
	return g;
}

static int64_t now_us(void) {
	struct timespec t;
	clock_gettime(CLOCK_MONOTONIC, &t);
	return (int64_t)t.tv_sec * 1000000 + t.tv_nsec / 1000;
}

// Present completion reports the actual presentation UST in microseconds.
// A root drawable does not receive every child's presents. Keep XDamage
// as the wakeup for those updates and for non-Present drawing.
static void grabber_event(grabber *g, XEvent *e, int *damaged) {
	if (e->type == g->damage_event) *damaged = 1;
#ifdef URDP_PRESENT
	if (e->type != GenericEvent || !g->present_opcode ||
		e->xcookie.extension != g->present_opcode || e->xcookie.evtype != PresentCompleteNotify ||
		!XGetEventData(g->dpy, &e->xcookie)) return;
	XPresentCompleteNotifyEvent *p = e->xcookie.data;
	if (p->kind == PresentCompleteKindPixmap && p->mode != PresentCompleteModeSkip &&
		p->window == g->target) {
		g->present_us = p->ust;
		*damaged = 1;
	}
	XFreeEventData(g->dpy, &e->xcookie);
#endif
}

static int64_t presentation_age(grabber *g) {
	int64_t age = now_us() - g->present_us;
	return g->present_us && age >= 0 && age < 1000000 ? age : -1;
}

// Wait immediately for producer events. Only sleep for the frame cap if
// an update arrives early, coalescing later draws before the actual grab.
static int grabber_wait(grabber *g, int64_t timeout_us) {
	g->present_us = 0;
	if (!g->damage) return 1;
	int64_t deadline = now_us() + timeout_us;
	// Keep a bounded tolerance for display jitter, without allowing
	// repeated early frames to increase the configured average rate.
	int64_t slack = g->interval_us / 8;
	if (slack > 1500) slack = 1500;
	int damaged = 0, synced = 0, waited = 0;
	for (;;) {
		while (XPending(g->dpy)) {
			XEvent e;
			XNextEvent(g->dpy, &e);
			grabber_event(g, &e, &damaged);
		}
		int64_t now = now_us(), until = deadline;
		if (damaged) {
			// Damage and Present completion for one drawing operation
			// can arrive in separate socket reads.
			if (g->present_opcode && !g->present_us && !synced) {
				XSync(g->dpy, False);
				synced = 1;
				continue;
			}
			// A fresh update after blocking on an idle drawable can be
			// out of phase with our timer after a stall. Borrow up to one
			// slot without advancing the clock origin. Continuous drawing
			// still coalesces, and the next deadline charges the slot.
			int64_t early = waited ? g->interval_us : slack;
			if (!g->interval_us || !timeout_us || now >= g->next_us - early) break;
			// Above the cap, keep draining presents for the most recent
			// frame. If the producer stops, still deliver its last update.
			int64_t limit = g->next_us + (g->present_us ? slack : 0);
			if (limit < until) until = limit;
		}
		if (now >= until) break;
		struct pollfd p = { ConnectionNumber(g->dpy), POLLIN, 0 };
		// Preserve sub-millisecond deadlines while waiting for XDamage.
		int64_t left = until - now;
		struct timespec timeout = {left / 1000000, (left % 1000000) * 1000};
		int result = ppoll(&p, 1, &timeout, NULL);
		if (result < 0 && errno == EINTR) continue;
		if (result <= 0) break;
		if (!damaged && now_us() - now >= 1000) waited = 1;
	}
	if (damaged && g->interval_us) {
		int64_t now = now_us(), base = g->present_us;
		if (base > now || base < now - g->interval_us) base = now;
		// Preserve phase across a late wakeup. After a missed slot or
		// an idle period, start a fresh cadence instead of catching up.
		if (g->next_us <= base - g->interval_us || !timeout_us) g->next_us = base;
		g->next_us += g->interval_us;
	}
	// Clear before grabbing, so drawing that lands mid-grab re-arms the
	// notification instead of being lost. Keep what was damaged so only
	// that is copied.
	if (damaged) {
		if (g->parts) {
			XDamageSubtract(g->dpy, g->damage, None, g->parts);
		} else {
			XDamageSubtract(g->dpy, g->damage, None, None);
			g->full = 1;
		}
	}
	return damaged;
}

static void grabber_close(grabber *g) {
	grabber_free_image(g);
	if (g->parts) XFixesDestroyRegion(g->dpy, g->parts);
	if (g->rects) free(g->rects);
	if (g->damage) XDamageDestroy(g->dpy, g->damage);
	if (g->win) XCompositeUnredirectWindow(g->dpy, g->win, CompositeRedirectAutomatic);
	XCloseDisplay(g->dpy);
	free(g);
}

// Refreshes the target's geometry. Returns 0, or -2 if the window is
// gone/unmapped.
static int grabber_locate(grabber *g, XWindowAttributes *a) {
	if (!XGetWindowAttributes(g->dpy, g->target, a)) return -2;
	if (g->win && a->map_state != IsViewable) return -2;
	if (!g->win && g->cw) {
		a->width = g->cw;
		a->height = g->ch;
	}
	if ((a->width & ~1) <= 0 || (a->height & ~1) <= 0) return -2;
	if (g->win) {
		Window child;
		XTranslateCoordinates(g->dpy, g->win, DefaultRootWindow(g->dpy), 0, 0, &g->x, &g->y, &child);
	} else {
		g->x = g->cx;
		g->y = g->cy;
	}
	return 0;
}

// Like grabber_locate, but returns 1 if the size no longer matches the
// last grabbed image (resizes don't always produce damage).
static int grabber_relocate(grabber *g) {
	XWindowAttributes a;
	if (grabber_locate(g, &a)) return -2;
	return (a.width & ~1) != g->w || (a.height & ~1) != g->h;
}

// Returns 0 on success, -1 on failure, -2 if the window is gone/unmapped.
static int grabber_grab(grabber *g) {
	XWindowAttributes a;
	if (grabber_locate(g, &a)) return -2;
	int w = a.width & ~1, h = a.height & ~1;
	if (!g->img || w != g->w || h != g->h) {
		if (grabber_alloc_image(g, a.visual, a.depth, w, h)) return -1;
	}
	int ox = g->win ? 0 : g->cx, oy = g->win ? 0 : g->cy;
	g->nrects = 0;
	if (!g->pix) {
		g->full = 0;
		return XShmGetImage(g->dpy, g->target, g->img, ox, oy, AllPlanes) ? 0 : -1;
	}
	int n = 0;
	XRectangle *r = NULL;
	if (!g->full && g->parts) r = XFixesFetchRegion(g->dpy, g->parts, &n);
	// Copy the damaged rectangles (clipped to the image), or everything
	// on the first grab, after resizes, or when the damage is fragmented.
	if (g->full || !r || n == 0 || n > 64) {
		XCopyArea(g->dpy, g->target, g->pix, g->gc, ox, oy, w, h, 0, 0);
		g->full = 0;
	} else {
		g->rects = realloc(g->rects, n * sizeof(XRectangle));
		for (int i = 0; i < n; i++) {
			int x0 = r[i].x - ox, y0 = r[i].y - oy;
			int x1 = x0 + r[i].width, y1 = y0 + r[i].height;
			if (x0 < 0) x0 = 0;
			if (y0 < 0) y0 = 0;
			if (x1 > w) x1 = w;
			if (y1 > h) y1 = h;
			if (x0 >= x1 || y0 >= y1) continue;
			XCopyArea(g->dpy, g->target, g->pix, g->gc, x0 + ox, y0 + oy, x1 - x0, y1 - y0, x0, y0);
			g->rects[g->nrects++] = (XRectangle){ x0, y0, x1 - x0, y1 - y0 };
		}
	}
	if (r) XFree(r);
	// The copy lands in our shared memory only once the server has run it.
	XSync(g->dpy, False);
	return 0;
}

static XRectangle *grabber_rect(grabber *g, int i) { return &g->rects[i]; }

static unsigned char *grabber_data(grabber *g) { return (unsigned char *)g->img->data; }
static int grabber_stride(grabber *g) { return g->img->bytes_per_line; }
static void grabber_bgra8(grabber *g, unsigned char *dst) {
	for (int y = 0; y < g->h; y++) {
		const unsigned char *src = grabber_data(g) + (size_t)y * g->img->bytes_per_line;
		for (int x = 0; x < g->w; x++, src += 4) {
			unsigned int p = src[0] | (src[1] << 8) | (src[2] << 16) | ((unsigned int)src[3] << 24);
			for (int c = 0; c < 3; c++, p >>= 10)
				dst[4*x+c] = ((p & 1023) * 255 + 511) / 1023;
			dst[4*x+3] = 255;
		}
		dst += g->img->bytes_per_line;
	}
}
static int grabber_bpp(grabber *g) { return g->img->bits_per_pixel; }

static Atom atom(Display *d, const char *n) { return XInternAtom(d, n, False); }

// Fetches a property of the given type and format (8, 16 or 32), returning
// its item count, or 0 if absent or mismatched. Caller XFree()s *out.
static unsigned long get_prop(Display *d, Window w, Atom prop, Atom type, int format, unsigned char **out) {
	Atom actual; int fmt; unsigned long n, after;
	*out = NULL;
	if (XGetWindowProperty(d, w, prop, 0, 1 << 20, False, type, &actual, &fmt, &n, &after, out) != Success) return 0;
	if (actual != type || fmt != format) return 0;
	return n;
}

static Display *list_dpy(void) { return XOpenDisplay(NULL); }

// Client windows from the window manager, falling back to mapped
// top-level children of the root when no EWMH WM is running.
static unsigned long list_windows(Display *d, Window **out) {
	Window root = DefaultRootWindow(d);
	unsigned char *data;
	unsigned long n = get_prop(d, root, atom(d, "_NET_CLIENT_LIST"), XA_WINDOW, 32, &data);
	if (n > 0) {
		// Format-32 properties are returned as arrays of long.
		*out = malloc(n * sizeof(Window));
		if (!*out) { XFree(data); return 0; }
		for (unsigned long i = 0; i < n; i++) (*out)[i] = ((unsigned long *)data)[i];
		XFree(data);
		return n;
	}
	if (data) XFree(data);
	Window r, p, *kids; unsigned int nk;
	if (!XQueryTree(d, root, &r, &p, &kids, &nk)) return 0;
	*out = malloc((nk ? nk : 1) * sizeof(Window));
	if (!*out) { if (kids) XFree(kids); return 0; }
	unsigned long m = 0;
	for (unsigned int i = 0; i < nk; i++) {
		XWindowAttributes a;
		if (XGetWindowAttributes(d, kids[i], &a) && a.map_state == IsViewable && !a.override_redirect && a.width > 1 && a.height > 1)
			(*out)[m++] = kids[i];
	}
	if (kids) XFree(kids);
	return m;
}

static char *window_title(Display *d, Window w) {
	unsigned char *data;
	if (get_prop(d, w, atom(d, "_NET_WM_NAME"), atom(d, "UTF8_STRING"), 8, &data) > 0) return (char *)data;
	if (data) XFree(data);
	char *name = NULL;
	if (XFetchName(d, w, &name) && name) return name;
	return NULL;
}

// Monitors as XRandR reports them; caller XRRFreeMonitors()s the result.
static XRRMonitorInfo *list_monitors(Display *d, int *n) {
	int ev, er;
	*n = 0;
	if (!XRRQueryExtension(d, &ev, &er)) return NULL;
	return XRRGetMonitors(d, DefaultRootWindow(d), True, n);
}

static XRRMonitorInfo *monitor_at(XRRMonitorInfo *m, int i) { return &m[i]; }

static char *window_class(Display *d, Window w) {
	XClassHint h;
	if (!XGetClassHint(d, w, &h)) return NULL;
	if (h.res_name) XFree(h.res_name);
	return h.res_class;
}

// Copies the _NET_WM_ICON image closest to size (preferring the smallest
// one at least that big) as 0xAARRGGBB pixels. Returns NULL if none; caller
// free()s.
static uint32_t *window_icon(Display *d, Window w, int size, int *iw, int *ih) {
	unsigned char *data;
	unsigned long n = get_prop(d, w, atom(d, "_NET_WM_ICON"), XA_CARDINAL, 32, &data);
	unsigned long *p = (unsigned long *)data, best = n;
	long bw = 0;
	for (unsigned long i = 0; i + 2 <= n; ) {
		long cw = p[i], ch = p[i + 1];
		if (cw <= 0 || ch <= 0 || i + 2 + cw * ch > n) break;
		int better = best == n ||
			(bw < size ? cw > bw : (cw >= size && cw < bw));
		if (better) { best = i; bw = cw; }
		i += 2 + cw * ch;
	}
	uint32_t *out = NULL;
	if (best < n) {
		*iw = p[best];
		*ih = p[best + 1];
		out = malloc((size_t)*iw * *ih * 4);
		// Format-32 properties are arrays of long, one pixel per element.
		for (long i = 0; out && i < (long)*iw * *ih; i++) out[i] = (uint32_t)p[best + 2 + i];
	}
	if (data) XFree(data);
	return out;
}

static int window_size(Display *d, Window w, int *width, int *height) {
	XWindowAttributes a;
	if (!XGetWindowAttributes(d, w, &a)) return 0;
	*width = a.width; *height = a.height;
	return a.map_state == IsViewable;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"sync"
	"time"
	"unsafe"

	"github.com/kevmo314/urdp/internal/xlib"
)

type x11Source struct {
	vk     vkReader
	mu     sync.Mutex
	g      *C.grabber
	win    uint64
	frame  Frame
	tenBit bool
	bgra   []byte
	// Input must not wait behind XDamage polling or GPU capture.
	boundsMu sync.Mutex
	rect     image.Rectangle

	gpu, gpuFailed, refresh bool
}

func openX11(win uint64, crop image.Rectangle) (Source, error) {
	if !xlib.Init() {
		return nil, errNoDisplay
	}
	g := C.grabber_open(C.ulong(win))
	if g == nil {
		return nil, errors.New("x11: cannot open display or MIT-SHM unavailable (is DISPLAY set?)")
	}
	g.cx, g.cy, g.cw, g.ch = C.int(crop.Min.X), C.int(crop.Min.Y), C.int(crop.Dx()), C.int(crop.Dy())
	s := &x11Source{g: g, win: win}
	if _, _, err := s.Capture(0); err != nil {
		C.grabber_close(g)
		return nil, err
	}
	return s, nil
}

var errNoDisplay = errors.New("x11: cannot open display (is DISPLAY set?)")

// The root window already spans every monitor.
func openDesktop() (Source, error)         { return openX11(0, image.Rectangle{}) }
func openWindow(id uint64) (Source, error) { return openX11(id, image.Rectangle{}) }

func openDisplay(i int) (Source, error) {
	ds, err := listDisplays()
	if err != nil {
		return nil, err
	}
	if i < 1 || i > len(ds) {
		return nil, ErrNotFound
	}
	d := ds[i-1]
	return openX11(0, image.Rect(d.X, d.Y, d.X+d.Width, d.Y+d.Height))
}

func listDisplays() ([]Display, error) {
	if !xlib.Init() {
		return nil, errNoDisplay
	}
	d := C.XOpenDisplay(nil)
	if d == nil {
		return nil, errNoDisplay
	}
	defer C.XCloseDisplay(d)
	var n C.int
	ms := C.list_monitors(d, &n)
	if ms == nil || n == 0 {
		// No RandR: the screen is a single display.
		scr := C.XDefaultScreen(d)
		return []Display{{Index: 1, Name: "screen", Width: int(C.XDisplayWidth(d, scr)), Height: int(C.XDisplayHeight(d, scr)), Primary: true}}, nil
	}
	defer C.XRRFreeMonitors(ms)
	out := make([]Display, int(n))
	for i := range out {
		m := C.monitor_at(ms, C.int(i))
		out[i] = Display{Index: i + 1, X: int(m.x), Y: int(m.y), Width: int(m.width), Height: int(m.height), Primary: m.primary != 0}
		if name := C.XGetAtomName(d, m.name); name != nil {
			out[i].Name = C.GoString(name)
			C.XFree(unsafe.Pointer(name))
		}
	}
	return out, nil
}

func windowIcon(id uint64, size int) (image.Image, error) {
	if !xlib.Init() {
		return nil, errNoDisplay
	}
	d := C.XOpenDisplay(nil)
	if d == nil {
		return nil, errNoDisplay
	}
	defer C.XCloseDisplay(d)
	var w, h C.int
	px := C.window_icon(d, C.Window(id), C.int(size), &w, &h)
	if px == nil {
		return nil, ErrNotFound
	}
	defer C.free(unsafe.Pointer(px))
	img := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	for i, v := range unsafe.Slice((*uint32)(unsafe.Pointer(px)), int(w*h)) {
		img.Pix[i*4+0] = byte(v >> 16)
		img.Pix[i*4+1] = byte(v >> 8)
		img.Pix[i*4+2] = byte(v)
		img.Pix[i*4+3] = byte(v >> 24)
	}
	return img, nil
}

// SetFrameInterval lets the pipeline wait directly on X11, keeping the
// configured FPS as a ceiling. Polling sources still need the server timer.
func (s *x11Source) SetFrameInterval(interval time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil || s.g.damage == 0 {
		return false
	}
	s.g.interval_us = C.int64_t(interval.Microseconds())
	s.g.next_us = 0
	return true
}

func (s *x11Source) stamp() {
	if age := C.presentation_age(s.g); age >= 0 {
		s.frame.Time = time.Now().Add(-time.Duration(age) * time.Microsecond)
	}
}

// EnableTenBit requests the native samples on 30-bit displays. Called
// before the pipeline starts, after openX11 took its initial snapshot.
func (s *x11Source) EnableTenBit() {
	s.tenBit = true
	s.refresh = true
}

func (s *x11Source) Capture(wait time.Duration) (*Frame, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gpu && !s.vk.disabled && s.vk.dir != "" && s.win != 0 {
		if f, ok := s.vk.read(wait, time.Duration(s.g.interval_us)*time.Microsecond, int(s.g.w), int(s.g.h), func(win uint32) bool { return C.matches_window(s.g, C.Window(win)) != 0 }); ok {
			if f == nil {
				return &Frame{Pending: true}, false, nil
			}
			if s.vk.nextBounds.Before(time.Now()) {
				s.vk.nextBounds = time.Now().Add(time.Second)
				switch C.grabber_relocate(s.g) {
				case -2:
					return nil, false, ErrNotFound
				case 0:
					s.setBounds(image.Rect(int(s.g.x), int(s.g.y), int(s.g.x)+f.Width, int(s.g.y)+f.Height))
				default:
					s.vk.close()
					s.refresh = true
					return &Frame{Pending: true}, false, nil
				}
			}
			s.refresh = false
			s.frame = *f
			return &s.frame, true, nil
		}
		if _, ok := s.frame.GPU.(VulkanBuffer); ok {
			s.refresh = true
		}
	}
	if s.refresh {
		wait = 0
	}
	if C.grabber_wait(s.g, C.int64_t(wait.Microseconds())) == 0 && !s.refresh && (s.frame.Pix != nil || s.frame.GPU != nil) {
		// Unchanged, but the window may have moved, resized or closed.
		switch C.grabber_relocate(s.g) {
		case -2:
			return nil, false, ErrNotFound
		case 0:
			s.setBounds(image.Rect(int(s.g.x), int(s.g.y), int(s.g.x)+s.frame.Width, int(s.g.y)+s.frame.Height))
			return &s.frame, false, nil
		}
	}
	// A geometry change goes through the normal resize path below.
	if s.gpu && C.grabber_relocate(s.g) == 0 {
		C.grabber_gpu_copy(s.g)
		s.setBounds(image.Rect(int(s.g.x), int(s.g.y), int(s.g.x+s.g.w), int(s.g.y+s.g.h)))
		s.frame = Frame{Width: int(s.g.w), Height: int(s.g.h), GPU: uint64(s.g.gpu_pix)}
		s.refresh = false
		s.stamp()
		return &s.frame, true, nil
	}
	if s.refresh || s.gpu {
		s.gpu = false
		s.g.full = 1
		s.refresh = false
	}
	// A failed grab may have freed the image s.frame points into; don't
	// hand it out again.
	s.frame = Frame{}
	switch C.grabber_grab(s.g) {
	case -2:
		return nil, false, ErrNotFound
	case -1:
		return nil, false, errors.New("x11: XShmGetImage failed")
	}
	if bpp := C.grabber_bpp(s.g); bpp != 32 {
		return nil, false, fmt.Errorf("x11: unsupported %d bits per pixel", bpp)
	}
	w, h, stride := int(s.g.w), int(s.g.h), int(C.grabber_stride(s.g))
	s.frame = Frame{
		Pix:    unsafe.Slice((*byte)(C.grabber_data(s.g)), stride*h),
		Stride: stride,
		Width:  w,
		Height: h,
	}
	if img := s.g.img; img.depth == 30 {
		if img.red_mask != 0x3ff00000 || img.green_mask != 0xffc00 || img.blue_mask != 0x3ff || img.byte_order != C.LSBFirst {
			s.frame = Frame{}
			return nil, false, errors.New("x11: unsupported 30-bit visual")
		}
		if s.tenBit {
			s.frame.XR30 = true
		} else {
			// Keep the SHM image intact for incremental damage updates.
			if cap(s.bgra) < stride*h {
				s.bgra = make([]byte, stride*h)
			}
			s.frame.Pix = s.bgra[:stride*h]
			C.grabber_bgra8(s.g, (*C.uchar)(unsafe.Pointer(&s.frame.Pix[0])))
		}
	}
	if n := int(s.g.nrects); n > 0 {
		s.frame.Dirty = make([]image.Rectangle, n)
		for i := range n {
			r := C.grabber_rect(s.g, C.int(i))
			s.frame.Dirty[i] = image.Rect(int(r.x), int(r.y), int(r.x)+int(r.width), int(r.y)+int(r.height))
		}
	}
	x, y := int(s.g.x), int(s.g.y)
	s.setBounds(image.Rect(x, y, x+w, y+h))
	s.stamp()
	return &s.frame, true, nil
}

// X11Desktop describes the unscaled source drawable for GPU encoders.
type X11Desktop struct {
	source        *x11Source
	Width, Height int
}

// Disable keeps a failed interop session from reopening on every frame.
func (d X11Desktop) Disable() {
	s := d.source
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gpuFailed, s.gpu, s.refresh = true, false, true
}

// Pixmap allocates the server-side drawable only when an encoder requests it.
func (d X11Desktop) Pixmap() uint64 {
	s := d.source
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil || s.gpuFailed || s.g.img == nil || s.g.img.depth != 24 {
		return 0
	}
	return uint64(C.grabber_gpu_pixmap(s.g))
}

func (s *x11Source) setBounds(r image.Rectangle) {
	s.boundsMu.Lock()
	s.rect = r
	s.boundsMu.Unlock()
}

func (s *x11Source) Bounds() image.Rectangle {
	s.boundsMu.Lock()
	defer s.boundsMu.Unlock()
	return s.rect
}

func (s *x11Source) WindowID() uint64 { return s.win }

func (s *x11Source) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vk.close()
	if s.g != nil {
		C.grabber_close(s.g)
		s.g = nil
	}
	return nil
}

func listWindows() ([]Window, error) {
	if !xlib.Init() {
		return nil, errNoDisplay
	}
	d := C.list_dpy()
	if d == nil {
		return nil, errNoDisplay
	}
	defer C.XCloseDisplay(d)
	var ids *C.Window
	n := C.list_windows(d, &ids)
	if ids == nil {
		return nil, nil
	}
	defer C.free(unsafe.Pointer(ids))
	var out []Window
	for _, id := range unsafe.Slice(ids, n) {
		var w, h C.int
		if C.window_size(d, id, &w, &h) == 0 || w < 2 || h < 2 {
			continue
		}
		win := Window{ID: uint64(id), Width: int(w), Height: int(h)}
		if t := C.window_title(d, id); t != nil {
			win.Title = C.GoString(t)
			C.XFree(unsafe.Pointer(t))
		}
		if c := C.window_class(d, id); c != nil {
			win.App = C.GoString(c)
			C.XFree(unsafe.Pointer(c))
		}
		out = append(out, win)
	}
	return out, nil
}

// DisableVulkan keeps GLX available when external memory import fails.
func (d X11Desktop) DisableVulkan() {
	s := d.source
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vk.close()
	s.vk.disabled = true
	s.refresh = true
}
