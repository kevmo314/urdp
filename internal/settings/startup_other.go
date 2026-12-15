//go:build !windows

package settings

func PlatformStartup(configPath string) (Startup, error) { return nil, nil }
