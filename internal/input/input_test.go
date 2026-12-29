package input

import (
	"errors"
	"fmt"
	"image"
	"slices"
	"testing"
)

type recorder struct{ calls []string }

func (r *recorder) MouseMove(x, y int) error { r.add("move %d,%d", x, y); return nil }
func (r *recorder) MouseButton(b int, down bool) error {
	r.add("button %d %v", b, down)
	return nil
}
func (r *recorder) Wheel(dx, dy int) error     { r.add("wheel %d,%d", dx, dy); return nil }
func (r *recorder) Key(k Key, down bool) error { r.add("key %#x %v", k.Keysym, down); return nil }
func (r *recorder) Focus(id uint64) error      { r.add("focus %#x", id); return nil }
func (r *recorder) Close() error               { return nil }
func (r *recorder) add(f string, a ...any)     { r.calls = append(r.calls, fmt.Sprintf(f, a...)) }

func TestDispatcher(t *testing.T) {
	rec := &recorder{}
	d := &Dispatcher{Inj: rec, Bounds: func() image.Rectangle { return image.Rect(100, 200, 1101, 701) }, WindowID: 0x42}
	msgs := []string{
		`{"t":"m","x":0,"y":0}`,
		`{"t":"m","x":1,"y":1}`,
		`{"t":"m","x":2,"y":-1}`,
		`{"t":"d","b":2,"x":0.5,"y":0.5}`,
		`{"t":"u","b":2,"x":0.5,"y":0.5}`,
		`{"t":"w","dy":60}`,
		`{"t":"w","dy":60}`,
		`{"t":"w","dx":-250}`,
		`{"t":"kd","c":"ShiftLeft"}`,
		`{"t":"kd","c":"KeyA"}`,
		`{"t":"ku","c":"KeyA"}`,
		`{"t":"kd","c":"NotAKey"}`,
		`{"t":"reset"}`,
	}
	for _, m := range msgs {
		if err := d.Handle([]byte(m)); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	want := []string{
		"move 100,200",
		"move 1100,700",
		"move 1100,200",
		"focus 0x42", "move 600,450", "button 2 true",
		"move 600,450", "button 2 false",
		"wheel 0,1",
		"wheel -2,0",
		"key 0xffe1 true",
		"key 0x61 true",
		"key 0x61 false",
		"key 0xffe1 false", // released by reset
	}
	if !slices.Equal(rec.calls, want) {
		t.Errorf("calls:\n%q\nwant:\n%q", rec.calls, want)
	}
}

func TestKeymapScancodesUnique(t *testing.T) {
	seen := map[uint16]string{}
	for code, k := range Keys {
		if prev, ok := seen[k.Scan]; ok {
			t.Errorf("%s and %s share scancode %#x", code, prev, k.Scan)
		}
		seen[k.Scan] = code
	}
}

func TestWheelClamped(t *testing.T) {
	rec := &recorder{}
	d := &Dispatcher{Inj: rec, Bounds: func() image.Rectangle { return image.Rect(0, 0, 10, 10) }}
	for _, m := range []string{`{"t":"w","dy":1e15}`, `{"t":"w","dy":-1e300}`} {
		if err := d.Handle([]byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"wheel 0,20", "wheel 0,-20"}; !slices.Equal(rec.calls, want) {
		t.Errorf("calls %q, want %q", rec.calls, want)
	}
}

func (r *recorder) Text(ch rune) error { r.add("text %c", ch); return nil }

func TestCommittedText(t *testing.T) {
	rec := &recorder{}
	d := Dispatcher{Inj: rec}
	for _, ch := range []string{"", "é", "😀", "multiple"} {
		if err := d.Apply(Event{Type: "text", Code: ch}); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(rec.calls, []string{"text é", "text 😀"}) {
		t.Fatal(rec.calls)
	}
}

func (r *recorder) ResizeWindow(id uint64, width, height int) error {
	r.add("resize %#x %dx%d", id, width, height)
	return nil
}

func TestResizeStreamedWindow(t *testing.T) {
	rec := &recorder{}
	d := Dispatcher{Inj: rec}
	msg := []byte(`{"t":"resize","width":1280,"height":720,"id":999}`)
	if err := d.Handle(msg); err == nil {
		t.Fatal("desktop accepted window resize")
	}
	d.WindowID = 0x42
	if err := d.Handle(msg); err != nil {
		t.Fatal(err)
	}
	for _, size := range [][2]int{{0, 100}, {1280, -1}, {9000, 720}, {8192, 8192}} {
		if err := d.Apply(Event{Type: "resize", Width: size[0], Height: size[1]}); err == nil {
			t.Errorf("accepted size %v", size)
		}
	}
	if !slices.Equal(rec.calls, []string{"resize 0x42 1280x720"}) {
		t.Fatal(rec.calls)
	}
}

type relativeRecorder struct{ recorder }

func (r *relativeRecorder) MouseRelative(x, y int) error { r.add("delta %d,%d", x, y); return nil }
func TestRelativeWindow(t *testing.T) {
	r := &relativeRecorder{}
	d := Dispatcher{Inj: r, Bounds: func() image.Rectangle { return image.Rect(0, 0, 3840, 2160) }}
	if d.SupportsPointerLock() {
		t.Fatal("desktop should stay absolute")
	}
	d.Apply(Event{Type: "m", Relative: true, DX: 13})
	d.WindowID = 42
	if !d.SupportsPointerLock() {
		t.Fatal("missing relative support")
	}
	for _, msg := range []string{
		`{"t":"m","x":0.75,"y":0.75}`,
		`{"t":"d","b":0,"x":0.5,"y":0.5}`, `{"t":"u","b":0,"x":0.5,"y":0.5}`,
		`{"t":"m","rel":true,"dx":3,"dy":-2}`,
		`{"t":"m","rel":true,"dx":1920,"dy":1080}`,
		`{"t":"d","b":0,"rel":true}`, `{"t":"u","b":0,"rel":true}`,
		`{"t":"m","x":0.25,"y":0.25}`,
	} {
		if err := d.Handle([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"move 2880,1620", "focus 0x2a", "move 1920,1080", "button 0 true", "move 1920,1080", "button 0 false",
		"delta 3,-2", "focus 0x2a", "button 0 true", "button 0 false", "move 960,540",
	}
	if !slices.Equal(r.calls, want) {
		t.Fatalf("got %v want %v", r.calls, want)
	}
}

// stuck can't move the pointer, as when Windows refuses to.
type stuck struct{ recorder }

func (s *stuck) MouseMove(x, y int) error { return errors.New("no") }

func TestButtonsWhenThePointerCannotMove(t *testing.T) {
	rec := &stuck{}
	d := &Dispatcher{Inj: rec, Bounds: func() image.Rectangle { return image.Rect(0, 0, 10, 10) }}
	for _, m := range []string{`{"t":"d","b":0,"x":0.5,"y":0.5}`, `{"t":"u","b":0,"x":0.5,"y":0.5}`} {
		if err := d.Handle([]byte(m)); err == nil {
			t.Errorf("%s: the failed move went unreported", m)
		}
	}
	// A press must not land elsewhere, but a release has to go through.
	if want := []string{"button 0 false"}; !slices.Equal(rec.calls, want) {
		t.Errorf("calls %q, want %q", rec.calls, want)
	}
}
