package input

/*
#import <AppKit/AppKit.h>
static long pasteboard_version(void) {
    @autoreleasepool { return [NSPasteboard generalPasteboard].changeCount; }
}
*/
import "C"

import "strconv"

func clipboardVersion() string {
	return strconv.FormatInt(int64(C.pasteboard_version()), 10)
}
