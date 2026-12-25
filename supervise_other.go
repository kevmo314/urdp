//go:build !linux

package main

const servingEnv = "URDP_SERVING"

func supervise() {}
