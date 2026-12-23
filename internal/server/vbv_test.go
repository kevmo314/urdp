package server

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor/pkg/cc"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
)

func TestBufferSize(t *testing.T) {
	for _, c := range []struct {
		congested bool
		fps, want int
	}{{false, 60, 100}, {true, 60, 41}, {true, 240, 25}, {true, 15, 100}} {
		if got := bufferSize(c.congested, c.fps); got != c.want {
			t.Errorf("congested=%v at %d fps: %dms, want %d", c.congested, c.fps, got, c.want)
		}
	}
}

// bufferEncoder records the buffer size in force at each keyframe.
type bufferEncoder struct {
	partialEncoder
	w, h, ms int
	keys     chan int
	fail     bool
}

func (e *bufferEncoder) Size() (int, int) { return e.w, e.h }
func (e *bufferEncoder) SetBufferMs(ms int) error {
	if e.fail {
		return errors.New("refused")
	}
	e.ms = ms
	return nil
}
func (e *bufferEncoder) EncodeSlices(f *capture.Frame, pts int64, key bool, emit func([]byte, bool)) (bool, error) {
	if key {
		e.keys <- e.ms
	}
	return e.partialEncoder.EncodeSlices(f, pts, key, emit)
}

var bufferTests atomic.Int32

// An encoder reopened during congestion starts with the small buffer, and
// a size the encoder refused isn't reported as applied.
func TestReopenKeepsBuffer(t *testing.T) {
	bufferKey := func(keys chan int) int {
		t.Helper()
		select {
		case ms := <-keys:
			return ms
		case <-time.After(5 * time.Second):
			t.Fatal("no keyframe")
			return 0
		}
	}
	for _, fail := range []bool{false, true} {
		keys := make(chan int, 100)
		name := fmt.Sprintf("test-buffer-%d", bufferTests.Add(1)) // the registry outlives the test
		encoder.Register(encoder.Backend{Name: name, Codec: encoder.H264, New: func(w, h int, _ encoder.Options) (encoder.Encoder, error) {
			return &bufferEncoder{w: w, h: h, ms: encoder.DefaultBufferMs, keys: keys, fail: fail}, nil
		}})
		src := &resizingSource{TestSource: capture.NewTestSource(64, 64)}
		p, err := newPipeline("test", encoder.H264, src, encoder.Options{FPS: 60, BitrateKbps: 10_000, Backend: name})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		bufferKey(keys) // opened
		p.addViewer(&session{}, &fixedBWE{bps: 10_000_000})
		p.viewersMu.Lock()
		for _, v := range p.viewers {
			v.path.mark(time.Now())
		}
		p.viewersMu.Unlock()
		time.Sleep(600 * time.Millisecond)
		want := 41
		if fail {
			want = encoder.DefaultBufferMs
		}
		if got := p.Stats().BufferMs; got != want {
			t.Errorf("fail=%v: reports %dms, want %d", fail, got, want)
		}
		src.big.Store(true)
		if ms := bufferKey(keys); ms != want {
			t.Errorf("fail=%v: reopened encoder's first keyframe used %dms, want %d", fail, ms, want)
		}
	}
}

type resizingSource struct {
	*capture.TestSource
	big atomic.Bool
}

func (s *resizingSource) Capture(d time.Duration) (*capture.Frame, bool, error) {
	if s.big.CompareAndSwap(true, false) {
		s.TestSource = capture.NewTestSource(128, 64)
	}
	return s.TestSource.Capture(d)
}

type fixedBWE struct {
	cc.BandwidthEstimator
	bps int
}

func (b *fixedBWE) GetTargetBitrate() int    { return b.bps }
func (b *fixedBWE) GetStats() map[string]any { return map[string]any{} }
