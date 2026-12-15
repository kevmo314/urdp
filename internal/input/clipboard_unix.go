//go:build !windows

package input

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func clipboardCommand(write bool) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	if runtime.GOOS == "darwin" {
		if write {
			return exec.CommandContext(ctx, "/usr/bin/pbcopy"), cancel
		}
		return exec.CommandContext(ctx, "/usr/bin/pbpaste"), cancel
	}
	mode := "-out"
	if write {
		mode = "-in"
	}
	return exec.CommandContext(ctx, "xclip", "-selection", "clipboard", mode), cancel
}

func readClipboard() (string, error) {
	cmd, cancel := clipboardCommand(false)
	defer cancel()
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return "", errClipboard
	}
	b, err := io.ReadAll(io.LimitReader(out, maxClipboard+1))
	out.Close()
	if cmd.Wait() != nil || err != nil {
		return "", errClipboard
	}
	return string(b), nil
}

func writeClipboard(text string) error {
	cmd, cancel := clipboardCommand(true)
	defer cancel()
	cmd.Stdin = strings.NewReader(text)
	if errors.Is(cmd.Err, exec.ErrNotFound) {
		return errors.New("install xclip on the host to use the clipboard")
	}
	if cmd.Run() != nil {
		return errClipboard
	}
	return nil
}
