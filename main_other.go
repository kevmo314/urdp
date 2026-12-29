//go:build !windows

package main

import "log"

func platformArgs(args []string) []string {
	if len(args) > 1 && (args[1] == "install" || args[1] == "uninstall") {
		log.Fatalf("urdp %s is only supported on Windows", args[1])
	}
	return args
}

func platformCommand() bool { return false }
