// Dedicated test displays only. Draw to the root so desktop capture sees
// actual Present completions even on a headless X server without a CRTC.
#include <X11/Xlib.h>
#include <X11/extensions/Xpresent.h>
#include <stdio.h>

int main(void) {
	Display *d = XOpenDisplay(NULL);
	int op, ev, err;
	if (!d || !XPresentQueryExtension(d, &op, &ev, &err)) return 1;
	int s = DefaultScreen(d), w = DisplayWidth(d, s), h = DisplayHeight(d, s);
	Window root = RootWindow(d, s);
	Pixmap pix = XCreatePixmap(d, root, w, h, DefaultDepth(d, s));
	GC gc = XCreateGC(d, pix, 0, NULL);
	XPresentSelectInput(d, root, PresentCompleteNotifyMask);
	for (unsigned n = 0; getchar() != EOF; n++) {
		for (int x = 0; x < w; x += 16) {
			XSetForeground(d, gc, ((x / 16 + n) * 0x490501) & 0xffffff);
			XFillRectangle(d, pix, gc, x, 0, 16, h);
		}
		XPresentPixmap(d, root, pix, n, None, None, 0, 0, None, None, None,
			PresentOptionCopy | PresentOptionAsync, 0, 0, 0, NULL, 0);
		// Don't reuse the pixmap until Xorg has finished copying it.
		for (;;) {
			XEvent e;
			XNextEvent(d, &e);
			if (e.type != GenericEvent || e.xcookie.extension != op ||
				!XGetEventData(d, &e.xcookie)) continue;
			int done = e.xcookie.evtype == PresentCompleteNotify &&
				((XPresentCompleteNotifyEvent *)e.xcookie.data)->serial_number == n;
			XFreeEventData(d, &e.xcookie);
			if (done) break;
		}
	}
	XCloseDisplay(d);
	return 0;
}
