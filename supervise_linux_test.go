package main

import (
	"os/exec"
	"testing"
)

func TestCrashed(t *testing.T) {
	for script, want := range map[string]bool{
		"exit 0": false, "exit 1": false, "exit 2": true,
		"kill -SEGV $$": true, "kill -ABRT $$": true, "kill -TERM $$": false, "kill -KILL $$": false,
	} {
		cmd := exec.Command("sh", "-c", script)
		cmd.Run()
		if got := crashed(cmd.ProcessState); got != want {
			t.Errorf("%s: %v, want %v", script, got, want)
		}
	}
}
