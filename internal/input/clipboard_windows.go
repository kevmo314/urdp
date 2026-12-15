package input

/*
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include "windesk.h"

static int clipboard_read(WCHAR *dst, size_t limit) {
    if (!windesk_input_is_default() || !OpenClipboard(NULL))
        return -1;
    int len = -1;
    HANDLE data = GetClipboardData(CF_UNICODETEXT);
    if (data) {
        size_t size = GlobalSize(data) / sizeof(WCHAR);
        const WCHAR *src = (const WCHAR *)GlobalLock(data);
        if (src) {
            size_t n = 0;
            while (n < size && n <= limit && src[n]) n++;
            if (n > limit) len = -2;
            else if (n < size) {
                memcpy(dst, src, n * sizeof(WCHAR));
                len = (int)n;
            }
            GlobalUnlock(data);
        }
    }
    CloseClipboard();
    return len;
}
static int clipboard_write(const WCHAR *src, size_t n) {
    if (!windesk_input_is_default()) return 0;
    HGLOBAL data = GlobalAlloc(GMEM_MOVEABLE, n * sizeof(WCHAR));
    if (!data) return 0;
    void *dst = GlobalLock(data);
    if (dst) {
        memcpy(dst, src, n * sizeof(WCHAR));
        GlobalUnlock(data);
        HWND owner = CreateWindowExW(0, L"STATIC", NULL, 0, 0, 0, 0, 0, HWND_MESSAGE, NULL, NULL, NULL);
        if (owner) {
            if (OpenClipboard(owner)) {
                if (EmptyClipboard() && SetClipboardData(CF_UNICODETEXT, data))
                    data = NULL; // system owns the handle
                CloseClipboard();
            }
            DestroyWindow(owner);
        }
    }
    if (data) GlobalFree(data);
    return !data;
}
*/
import "C"

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unsafe"
)

func clipboardVersion() string { return strconv.FormatUint(uint64(C.GetClipboardSequenceNumber()), 10) }

func readClipboard() (string, error) {
	buf := make([]uint16, maxClipboard)
	n := C.clipboard_read((*C.WCHAR)(unsafe.Pointer(&buf[0])), maxClipboard)
	if n == -2 {
		return "", errClipboardSize
	}
	if n < 0 {
		return "", errClipboard
	}
	return strings.ReplaceAll(string(utf16.Decode(buf[:n])), "\r\n", "\n"), nil
}

func writeClipboard(text string) error {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	buf := utf16.Encode([]rune(text + "\x00"))
	if C.clipboard_write((*C.WCHAR)(unsafe.Pointer(&buf[0])), C.size_t(len(buf))) == 0 {
		return errClipboard
	}
	return nil
}
