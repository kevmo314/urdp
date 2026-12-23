package server

import (
	"fmt"
	"image"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
)

// idleSource repeats one frame with the time it was first on screen, as
// capture does while nothing changes.
type idleSource struct {
	ready chan struct{}
	frame *capture.Frame
	step  time.Duration // how much the reported time drifts per capture
	first sync.Once
}

func (s *idleSource) Capture(time.Duration) (*capture.Frame, bool, error) {
	<-s.ready
	changed := false
	s.first.Do(func() { s.frame.Time, changed = time.Now(), true })
	s.frame.Time = s.frame.Time.Add(s.step)
	return s.frame, changed, nil
}
func (s *idleSource) Bounds() image.Rectangle { return image.Rect(0, 0, 64, 64) }
func (s *idleSource) WindowID() uint64        { return 0 }
func (s *idleSource) Close() error            { return nil }

// partialEncoder sends the first slice of a frame, then fails.
type partialEncoder struct{ fail bool }

func (e *partialEncoder) EncodeSlices(_ *capture.Frame, _ int64, key bool, emit func([]byte, bool)) (bool, error) {
	emit([]byte{0, 0, 1, 0x65, 0x80, 1, 2, 3}, false)
	if e.fail {
		return false, fmt.Errorf("%w: test", encoder.ErrReopen)
	}
	emit([]byte{0, 0, 1, 0x65, 0x40, 1, 2, 3}, true)
	return key, nil
}
func (e *partialEncoder) Encode(*capture.Frame, int64, bool) ([]byte, bool, error) {
	panic("EncodeSlices should be preferred")
}
func (e *partialEncoder) SetBitrate(int) error { return nil }
func (e *partialEncoder) Size() (int, int)     { return 64, 64 }
func (e *partialEncoder) Codec() encoder.Codec { return encoder.H264 }
func (e *partialEncoder) Close()               {}

var partialOpens atomic.Int32

// The first encoder a test opens fails; its replacement works.
var registerPartial = sync.OnceFunc(func() {
	encoder.Register(encoder.Backend{Name: "test-partial", Codec: encoder.H264, New: func(int, int, encoder.Options) (encoder.Encoder, error) {
		return &partialEncoder{fail: partialOpens.Add(1) == 1}, nil
	}})
})

// rtpSink is a bound track's transport.
type rtpSink struct {
	webrtc.TrackLocalContext
	packets chan rtp.Header
}

func (s *rtpSink) CodecParameters() []webrtc.RTPCodecParameters {
	v := lookupCodec(encoder.H264)
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: v.mime, ClockRate: 90000, SDPFmtpLine: v.fmtp}, PayloadType: v.pt}}
}
func (s *rtpSink) HeaderExtensions() []webrtc.RTPHeaderExtensionParameter { return nil }
func (s *rtpSink) SSRCRetransmission() webrtc.SSRC                        { return 0 }
func (s *rtpSink) SSRCForwardErrorCorrection() webrtc.SSRC                { return 0 }
func (s *rtpSink) SSRC() webrtc.SSRC                                      { return 1 }
func (s *rtpSink) ID() string                                             { return "sink" }
func (s *rtpSink) RTCPReader() interceptor.RTCPReader                     { return nil }
func (s *rtpSink) WriteStream() webrtc.TrackLocalWriter                   { return s }
func (s *rtpSink) Write(b []byte) (int, error)                            { return len(b), nil }
func (s *rtpSink) WriteRTP(h *rtp.Header, p []byte) (int, error) {
	select {
	case s.packets <- *h:
	default:
	}
	return len(p), nil
}

// A frame that fails after some of it was sent must not share its RTP
// timestamp with the keyframe that replaces it: with no marker and no
// sequence gap between them, a receiver would join the two.
func TestPartialFrameKeepsItsTimestamp(t *testing.T) {
	t.Run("same time", func(t *testing.T) { testPartialFrame(t, 0) })
	// Less than one tick of the 90 kHz RTP clock later.
	t.Run("same tick", func(t *testing.T) { testPartialFrame(t, time.Nanosecond) })
}

func testPartialFrame(t *testing.T, step time.Duration) {
	partialOpens.Store(0)
	registerPartial()
	src := &idleSource{step: step, ready: make(chan struct{}), frame: &capture.Frame{Pix: make([]byte, 64*64*4), Stride: 256, Width: 64, Height: 64}}
	p, err := newPipeline("test", encoder.H264, src, encoder.Options{FPS: 60, BitrateKbps: 1000, Backend: "test-partial"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	sink := &rtpSink{packets: make(chan rtp.Header, 16)}
	if _, err := p.track.Bind(sink); err != nil {
		t.Fatal(err)
	}
	close(src.ready)
	var got []rtp.Header
	for len(got) < 3 {
		select {
		case h := <-sink.packets:
			got = append(got, h)
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d packets", len(got))
		}
	}
	if got[0].Marker || got[1].Marker || !got[2].Marker {
		t.Fatalf("markers %v %v %v, want only the last", got[0].Marker, got[1].Marker, got[2].Marker)
	}
	if got[1].Timestamp == got[0].Timestamp || got[1].Timestamp != got[2].Timestamp {
		t.Fatalf("timestamps %d (partial), %d, %d", got[0].Timestamp, got[1].Timestamp, got[2].Timestamp)
	}
}
