package input

import (
	"errors"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// Limit plain text before the transport applies its encoded message limit.
const maxClipboard = 32 << 10

var errClipboard = errors.New("clipboard unavailable or not plain text")
var errClipboardSize = errors.New("clipboard text must be at most 32 KiB")

func checkText(text string) error {
	if len(text) > maxClipboard {
		return errClipboardSize
	}
	if text == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errClipboard
	}
	return nil
}

// Clipboard acts on the foreground selection. An unchanged clipboard must
// never send a previous selection when an application ignores Copy.
func (d *Dispatcher) Clipboard(copySelection bool, text string) (string, error) {
	if d.WindowID != 0 {
		if err := d.Inj.Focus(d.WindowID); err != nil {
			return "", err
		}
	}
	code := "KeyV"
	var before string
	if copySelection {
		code = "KeyC"
		before = clipboardVersion()
	} else {
		if err := checkText(text); err != nil {
			return "", err
		}
		if err := writeClipboard(text); err != nil {
			return "", err
		}
	}
	if err := d.shortcut(code); err != nil {
		return "", err
	}
	if !copySelection {
		return "", nil
	}
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		if v := clipboardVersion(); v != "" && v != before {
			result, err := readClipboard()
			if err != nil {
				return "", err
			}
			return result, checkText(result)
		}
	}
	return "", errors.New("no new text copied on the host")
}

func (d *Dispatcher) shortcut(code string) error {
	mod := "Control"
	if runtime.GOOS == "darwin" {
		mod = "Meta"
	}
	if !d.pressed[mod+"Left"] && !d.pressed[mod+"Right"] {
		if err := d.Inj.Key(Keys[mod+"Left"], true); err != nil {
			return err
		}
		defer d.Inj.Key(Keys[mod+"Left"], false)
	}
	if err := d.Inj.Key(Keys[code], true); err != nil {
		return err
	}
	if err := d.Inj.Key(Keys[code], false); err != nil {
		return err
	}
	return nil
}
