//go:build !windows

package main

import (
	"log"

	"github.com/kevmo314/urdp/internal/settings"
)

func platformCommand() bool {
	handled, err := settings.StartupCommand()
	if err != nil {
		log.Fatal(err)
	}
	return handled
}
