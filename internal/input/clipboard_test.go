package input

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestClipboardText(t *testing.T) {
	for _, text := range []string{"", "a\x00b", "\xff", strings.Repeat("é", maxClipboard/2+1)} {
		if checkText(text) == nil {
			t.Fatalf("accepted invalid clipboard of length %d", len(text))
		}
	}
	if err := checkText("Unicode 😄\n中文"); err != nil {
		t.Fatal(err)
	}
}

func TestClipboardShortcutPreservesHeldModifier(t *testing.T) {
	mod := "ControlLeft"
	if runtime.GOOS == "darwin" {
		mod = "MetaLeft"
	}
	rec := &recorder{}
	d := Dispatcher{Inj: rec, pressed: map[string]bool{mod: true}}
	if err := d.shortcut("KeyC"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.calls, []string{"key 0x63 true", "key 0x63 false"}) {
		t.Fatal(rec.calls)
	}
	rec.calls = nil
	d.pressed[mod] = false
	if err := d.shortcut("KeyV"); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 4 || !strings.HasSuffix(rec.calls[3], " false") {
		t.Fatal(rec.calls)
	}
}
