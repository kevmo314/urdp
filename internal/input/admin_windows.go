package input

import "golang.org/x/sys/windows"

// NeedsAdmin reports whether Windows keeps this process's input from windows
// that run as administrator. It drops such clicks and keys without an error.
func NeedsAdmin() bool { return !windows.GetCurrentProcessToken().IsElevated() }
