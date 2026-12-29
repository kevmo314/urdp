//go:build !windows

package input

// NeedsAdmin reports whether input can't reach windows of administrators,
// which only Windows restricts.
func NeedsAdmin() bool { return false }
