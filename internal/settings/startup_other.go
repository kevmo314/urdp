//go:build !windows

package settings

func PlatformStartup(configPath string) (Startup, error) { return nil, nil }

// NeedsAdmin is false, as only Windows restricts input to such programs.
func NeedsAdmin() bool { return false }
