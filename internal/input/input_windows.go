package input

/*
#cgo windows CFLAGS: -I${SRCDIR}/../windesk
#cgo windows LDFLAGS: -luser32
#define WIN32_LEAN_AND_MEAN
#include <stdint.h>
#include <windows.h>
#include "windesk.h"
static void input_dpi(void) {
    typedef BOOL(WINAPI * dpi_fn)(HANDLE);
    dpi_fn fn =
        (dpi_fn)GetProcAddress(GetModuleHandleW(L"user32.dll"), "SetProcessDpiAwarenessContext");
    if (fn)
        fn((HANDLE)(intptr_t)-4);
}
// Injection goes to the desktop the calling thread is on, so each call
// joins the input desktop first: with urdp running as SYSTEM that lets
// input reach UAC's secure prompt and the lock screen (see windesk.h).
static int input_at(int x, int y) {
    POINT p;
    return GetCursorPos(&p) && p.x == x && p.y == y;
}
// SetCursorPos now and then fails without a reason (it leaves a stale error
// code), so check where the pointer is and try an injected move as well.
static DWORD input_move_here(int x, int y) {
    SetLastError(0);
    if (SetCursorPos(x, y) || input_at(x, y))
        return 0;
    DWORD err = GetLastError();
    int left = GetSystemMetrics(SM_XVIRTUALSCREEN), top = GetSystemMetrics(SM_YVIRTUALSCREEN);
    int width = GetSystemMetrics(SM_CXVIRTUALSCREEN), height = GetSystemMetrics(SM_CYVIRTUALSCREEN);
    if (width > 0 && height > 0 && x >= left && y >= top && x < left + width && y < top + height) {
        // Rounded up: Windows rounds the pixel it derives from this down.
        INPUT in = {0};
        in.type = INPUT_MOUSE;
        in.mi.dx = (LONG)(((int64_t)(x - left) * 65536 + width - 1) / width);
        in.mi.dy = (LONG)(((int64_t)(y - top) * 65536 + height - 1) / height);
        in.mi.dwFlags = MOUSEEVENTF_MOVE | MOUSEEVENTF_ABSOLUTE | MOUSEEVENTF_VIRTUALDESK;
        // Injected moves are applied in order with the click that follows.
        if (SendInput(1, &in, sizeof(in)) == 1)
            return 0;
    }
    return err ? err : ERROR_ACCESS_DENIED;
}
static DWORD input_move(int x, int y) {
    windesk_scope d = windesk_enter();
    DWORD err = input_move_here(x, y);
    windesk_leave(d);
    return err;
}
static DWORD input_send_here(DWORD flags, DWORD data, WORD scan, int keyboard) {
    INPUT in = {0};
    if (keyboard) {
        in.type = INPUT_KEYBOARD;
        in.ki.wScan = scan;
        in.ki.dwFlags = flags;
    } else {
        in.type = INPUT_MOUSE;
        in.mi.dwFlags = flags;
        in.mi.mouseData = data;
    }
    if (SendInput(1, &in, sizeof(in)) == 1)
        return 0;
    DWORD err = GetLastError();
    return err ? err : ERROR_ACCESS_DENIED;
}
static DWORD input_send(DWORD flags, DWORD data, WORD scan, int keyboard) {
    windesk_scope d = windesk_enter();
    DWORD err = input_send_here(flags, data, scan, keyboard);
    windesk_leave(d);
    return err;
}
static int input_caret(void) {
    windesk_scope d = windesk_enter();
    GUITHREADINFO info = {0};
    info.cbSize = sizeof(info);
    int found = GetGUIThreadInfo(0, &info) && info.hwndCaret && info.hwndFocus;
    windesk_leave(d);
    return found;
}
static DWORD input_resize(uint64_t id, int width, int height) {
    HWND hwnd = (HWND)(uintptr_t)id;
    if (!IsWindow(hwnd))
        return ERROR_INVALID_WINDOW_HANDLE;
    if (!(GetWindowLongPtrW(hwnd, GWL_STYLE) & WS_THICKFRAME))
        return ERROR_NOT_SUPPORTED;
    if (IsZoomed(hwnd) || IsIconic(hwnd)) {
        if (!SendMessageTimeoutW(hwnd, WM_SYSCOMMAND, SC_RESTORE, 0, SMTO_ABORTIFHUNG, 500, NULL))
            return ERROR_TIMEOUT;
    }
    // WGC and PrintWindow both crop to the client area. SetWindowPos takes
    // the outer dimensions, including the invisible resize borders.
    RECT outer, client;
    if (!GetWindowRect(hwnd, &outer) || !GetClientRect(hwnd, &client))
        return ERROR_INVALID_WINDOW_HANDLE;
    width += outer.right - outer.left - client.right;
    height += outer.bottom - outer.top - client.bottom;
    if (!SetWindowPos(hwnd, NULL, 0, 0, width, height,
                      SWP_NOMOVE | SWP_NOZORDER | SWP_NOACTIVATE | SWP_ASYNCWINDOWPOS))
        return ERROR_ACCESS_DENIED;
    return 0;
}
static DWORD input_focus(uint64_t id) {
    // While a secure desktop (UAC, lock screen) has the input, raising the
    // streamed window would only steal focus from that prompt.
    if (!windesk_input_is_default())
        return 0;
    HWND hwnd = (HWND)(uintptr_t)id;
    if (!IsWindow(hwnd))
        return ERROR_INVALID_WINDOW_HANDLE;
    if (IsIconic(hwnd))
        ShowWindow(hwnd, SW_RESTORE);
    if (GetForegroundWindow() == hwnd || SetForegroundWindow(hwnd))
        return 0;
    MSG message;
    PeekMessageW(&message, NULL, 0, 0, PM_NOREMOVE);
    DWORD current = GetCurrentThreadId();
    DWORD foreground = GetWindowThreadProcessId(GetForegroundWindow(), NULL);
    DWORD target = GetWindowThreadProcessId(hwnd, NULL);
    BOOL attachedForeground = foreground != current && AttachThreadInput(current, foreground, TRUE);
    BOOL attachedTarget =
        target != current && target != foreground && AttachThreadInput(current, target, TRUE);
    BringWindowToTop(hwnd);
    BOOL ok = SetForegroundWindow(hwnd);
    if (attachedTarget)
        AttachThreadInput(current, target, FALSE);
    if (attachedForeground)
        AttachThreadInput(current, foreground, FALSE);
    if (!ok && !(GetAsyncKeyState(VK_MENU) & 0x8000)) {
        // An ALT transition lets Windows release its foreground activation lock.
        INPUT alt[2] = {0};
        alt[0].type = alt[1].type = INPUT_KEYBOARD;
        alt[0].ki.wVk = alt[1].ki.wVk = VK_MENU;
        alt[1].ki.dwFlags = KEYEVENTF_KEYUP;
        if (SendInput(2, alt, sizeof(INPUT)) == 2)
            ok = SetForegroundWindow(hwnd);
    }
    if (GetForegroundWindow() == hwnd)
        ok = TRUE;
    return ok ? 0 : ERROR_ACCESS_DENIED;
}
*/
import "C"

import (
	"fmt"
	"sync"
	"unicode/utf16"
)

var dpiOnce sync.Once

type windowsInjector struct{}

// Windows doesn't auto-repeat injected keys; forward the browser's repeats.
const hostAutoRepeats = false

func New() (Injector, error) {
	dpiOnce.Do(func() { C.input_dpi() })
	return &windowsInjector{}, nil
}
func inputError(op string, code C.DWORD) error {
	if code != 0 {
		return fmt.Errorf("%s: Windows error %d", op, uint32(code))
	}
	return nil
}
func (i *windowsInjector) MouseMove(x, y int) error {
	return inputError("move mouse", C.input_move(C.int(x), C.int(y)))
}
func (i *windowsInjector) MouseButton(button int, down bool) error {
	var flags C.DWORD
	switch button {
	case ButtonLeft:
		flags = C.MOUSEEVENTF_LEFTUP
		if down {
			flags = C.MOUSEEVENTF_LEFTDOWN
		}
	case ButtonMiddle:
		flags = C.MOUSEEVENTF_MIDDLEUP
		if down {
			flags = C.MOUSEEVENTF_MIDDLEDOWN
		}
	case ButtonRight:
		flags = C.MOUSEEVENTF_RIGHTUP
		if down {
			flags = C.MOUSEEVENTF_RIGHTDOWN
		}
	default:
		return fmt.Errorf("invalid mouse button %d", button)
	}
	return inputError("mouse button", C.input_send(flags, 0, 0, 0))
}
func (i *windowsInjector) Wheel(dx, dy int) error {
	if dy != 0 {
		if err := inputError("vertical wheel", C.input_send(C.MOUSEEVENTF_WHEEL, C.DWORD(-dy*120), 0, 0)); err != nil {
			return err
		}
	}
	if dx != 0 {
		return inputError("horizontal wheel", C.input_send(C.MOUSEEVENTF_HWHEEL, C.DWORD(dx*120), 0, 0))
	}
	return nil
}
func (i *windowsInjector) Key(k Key, down bool) error {
	flags := C.DWORD(C.KEYEVENTF_SCANCODE)
	if k.Scan&0xff00 == 0xe000 {
		flags |= C.KEYEVENTF_EXTENDEDKEY
	}
	if !down {
		flags |= C.KEYEVENTF_KEYUP
	}
	return inputError("key", C.input_send(flags, 0, C.WORD(k.Scan&0xff), 1))
}
func (i *windowsInjector) HasCaret() bool { return C.input_caret() != 0 }

func (i *windowsInjector) Text(r rune) error {
	for _, unit := range utf16.Encode([]rune{r}) {
		for _, flags := range []C.DWORD{C.KEYEVENTF_UNICODE, C.KEYEVENTF_UNICODE | C.KEYEVENTF_KEYUP} {
			if err := inputError("text", C.input_send(flags, 0, C.WORD(unit), 1)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i *windowsInjector) ResizeWindow(id uint64, width, height int) error {
	return inputError("resize window", C.input_resize(C.uint64_t(id), C.int(width), C.int(height)))
}
func (i *windowsInjector) Focus(id uint64) error {
	return inputError("focus window", C.input_focus(C.uint64_t(id)))
}
func (i *windowsInjector) Close() error { return nil }
