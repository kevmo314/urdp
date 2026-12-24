//go:build !linux

package main

import "errors"

func startScreen(string) error { return errors.New("-screen is only available on Linux") }
