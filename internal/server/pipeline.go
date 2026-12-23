package server

import (
	"errors"
	"log"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/capture"
	"github.com/kevmo314/urdp/internal/encoder"
)

// pipeline captures and encodes one source and fans the result out to
// every viewer through a shared track.
type pipeline struct {
	id    string
	src   capture.Source
	codec encoder.Codec
	track *webrtc.TrackLocalStaticRTP
	opts  encoder.Options

	keys keyframes
	done chan struct{} // closed when the capture loop exits
	stop chan struct{}
	refs int // guarded by Server.mu

	statsMu sync.Mutex
	stats   pipelineStats

	viewersMu sync.Mutex
	viewers   map[*session]*viewerRate
}

// tailProbes are how long after the last frame of a burst to probe for its
// loss: once promptly, and again in case the first probe was lost too.
var tailProbes = []time.Duration{20 * time.Millisecond, 100 * time.Millisecond}

// minBitrate is the floor congestion control may push the encoder to.
const minBitrate = 500_000

type viewerRate struct {
	bwe  cc.BandwidthEstimator
	rc   *rateControl
	keys *viewerKeyframes
}

func (p *pipeline) addViewer(s *session, bwe cc.BandwidthEstimator, keys *viewerKeyframes) {
	keys.bps = bwe.GetTargetBitrate
	if b, ok := bwe.(*repairBWE); ok {
		b.setKeyframes(&p.keys, keys)
	}
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	p.viewers[s] = &viewerRate{bwe: bwe, rc: newRateControl(minBitrate, p.opts.BitrateKbps*1000), keys: keys}
}

func (p *pipeline) removeViewer(s *session) {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	delete(p.viewers, s)
}

// viewerStats reports each viewer's congestion-control state.
func (p *pipeline) viewerStats() []map[string]any {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	out := []map[string]any{}
	for s, v := range p.viewers {
		st := v.bwe.GetStats()
		st["targetBitrate"] = v.bwe.GetTargetBitrate()
		st["cap"] = v.rc.cap
		p.keys.viewerStats(v.keys, st)
		s.reportMu.Lock()
		if s.report != nil {
			st["viewer"] = s.report
		}
		s.reportMu.Unlock()
		out = append(out, st)
	}
	return out
}

// targetKbps is the bitrate the slowest viewer can currently take, given
// the rate recently sent; all viewers share one encoder.
func (p *pipeline) targetKbps(sentBps int) int {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	target := p.opts.BitrateKbps * 1000
	for _, v := range p.viewers {
		st := v.bwe.GetStats()
		loss, _ := st["averageLoss"].(float64)
		if b, ok := v.bwe.(interface{ setApplicationLimited(bool) }); ok {
			b.setApplicationLimited(float64(sentBps) < appLimitedShare*float64(v.rc.cap))
		}
		// Only excess loss should prevent recovery on a lossy link.
		if st["lossReady"] == true {
			inherent, _ := st["inherentLoss"].(float64)
			loss = max(0, loss-inherent)
		}
		var sample deliverySample
		if b, ok := v.bwe.(*repairBWE); ok && st["cc"] != "loss-v2" {
			sample = b.delivery.snapshot()
		}
		target = min(target, v.rc.withDelivery(time.Now(), sample, v.bwe.GetTargetBitrate(), sentBps, st["usage"] == "overuse", loss))
	}
	return target / 1000
}

type pipelineStats struct {
	Width, Height int
	CaptureMs     float64
	EncodeMs      float64
	SendMs        float64
	Bytes         int
	BitrateKbps   int
	Keyframes     keyframeStats
	// Per second, over the last second: what happened to each capture.
	Rates frameCounts
}

// frameCounts tallies the fate of each pass through the pipeline loop.
type frameCounts struct {
	Captures, Unchanged, CaptureErrors, EncodeErrors, Empty, Sent int
	// Spread of the time between sent frames' timestamps, in ms.
	SendIntervalMs, SendIntervalStdMs float64
	sum, sq                           float64
}

func newPipeline(id string, c encoder.Codec, src capture.Source, opts encoder.Options) (*pipeline, error) {
	v := lookupCodec(c)
	track, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: v.mime, ClockRate: 90000, SDPFmtpLine: v.fmtp},
		"video", "urdp-"+id)
	if err != nil {
		return nil, err
	}
	p := &pipeline{
		id: id, codec: c, src: src, track: track, opts: opts,
		done: make(chan struct{}), stop: make(chan struct{}),
		viewers: map[*session]*viewerRate{},
	}
	go p.run()
	return p, nil
}

func (p *pipeline) run() {
	defer close(p.done)
	defer p.src.Close()

	var enc encoder.Encoder
	var lastOpenErr string
	defer func() {
		if enc != nil {
			enc.Close()
		}
	}()

	interval := time.Second / time.Duration(p.opts.FPS)
	sourcePaced := false
	if src, ok := p.src.(interface{ SetFrameInterval(time.Duration) bool }); ok {
		sourcePaced = src.SetFrameInterval(interval)
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	start := time.Now()
	kbps := p.opts.BitrateKbps
	lastRate := start
	var rateError bool
	sentBytes := 0 // since lastRate

	// Packetize here rather than via TrackLocalStaticSample so each frame
	// carries its own capture time as RTP timestamp. (The sample track
	// advances the timestamp after a frame, which shifts idle gaps onto
	// the wrong frame and inflates the receiver's jitter estimate.)
	packetizer := rtp.NewPacketizer(1200, 0, 0, lookupCodec(p.codec).payloader(), rtp.NewRandomSequencer(), 90000)
	tsBase := rand.Uint32()
	var res resScaler
	scale, srcScale := 1, 1 // chosen divisor; the one the source applies to GPU frames
	var scaled capture.Frame
	// applyCapture picks the capture format for the encoder and scale: GPU
	// frames (zero-copy) only once a backend that takes them is open, so a
	// software fallback keeps getting CPU pixels, and only if the source can
	// also scale them on the GPU; otherwise CPU frames scaled here.
	// Switching formats may release the current frame on Windows.
	var pendingFormat bool
	applyCapture := func() {
		gs, hasGPU := p.src.(interface{ SetGPUOutput(bool) error })
		sc, hasScale := p.src.(interface{ SetScale(int) bool })
		gpu := hasGPU && enc != nil && acceptsGPU(enc)
		if gpu {
			// On failure capture keeps its old format: GPU-capable
			// encoders take CPU frames too, and GPU-only frames are
			// skipped below for the rest.
			if err := gs.SetGPUOutput(true); err != nil {
				log.Printf("source %s: capture format: %v", p.id, err)
				gpu = false
			}
		}
		srcScale = 1
		if hasScale {
			if sc.SetScale(scale) && gpu {
				srcScale = scale
			} else if scale > 1 {
				sc.SetScale(1)
				gpu = false // GPU frames can't be scaled here: use CPU frames
			}
		} else if scale > 1 {
			gpu = false
		}
		if hasGPU && !gpu {
			if err := gs.SetGPUOutput(false); err != nil {
				log.Printf("source %s: capture format: %v", p.id, err)
			}
		}
	}
	var counts, rates frameCounts
	var lastStamp, lastSent, deadline time.Time // lastStamp includes frames that failed partway
	var lastSend time.Time                      // when it left; lastSent is a capture time
	var lastTS uint32
	probes := len(tailProbes) // sent since lastSend
	countStart := time.Now()
	tally := func() {
		if elapsed := time.Since(countStart); elapsed >= time.Second {
			res.observeFPS(counts.Sent, elapsed)
			if next := p.captureInterval(time.Now()); next != interval {
				interval = next
				deadline = time.Time{}
				if src, ok := p.src.(interface{ SetFrameInterval(time.Duration) bool }); ok {
					sourcePaced = src.SetFrameInterval(interval)
				}
			}
			if n := float64(counts.Sent - 1); n > 0 {
				mean := counts.sum / n
				counts.SendIntervalMs = mean
				counts.SendIntervalStdMs = math.Sqrt(max(0, counts.sq/n-mean*mean))
			}
			rates, counts, countStart = counts, frameCounts{}, time.Now()
			p.statsMu.Lock()
			p.stats.Rates = rates
			p.statsMu.Unlock()
		}
	}

	for {
		select {
		case <-p.stop:
			return
		case <-timer.C:
		}

		// Sources that block in Capture until the screen updates hand
		// frames over the moment they're presented; the timer below only
		// enforces the frame-rate cap after a frame has been produced.
		tally()
		if pendingFormat {
			applyCapture()
			pendingFormat = false
		}
		captureStart := time.Now()
		f, changed, err := p.src.Capture(interval)
		t0 := time.Now()
		counts.Captures++
		if errors.Is(err, capture.ErrNotFound) {
			log.Printf("source %s: window gone", p.id)
			return
		}
		if err != nil {
			log.Printf("source %s: capture: %v", p.id, err)
			counts.CaptureErrors++
			timer.Reset(interval)
			continue
		}
		// Nothing new on screen: send nothing rather than re-encode an
		// identical picture, unless a viewer needs a keyframe.
		if !changed && (f.Pending || (enc != nil && p.keys.due(t0) == "")) {
			counts.Unchanged++
			// A receiver only notices loss when a later packet arrives, so
			// follow the last frame with probes: a lost one is then
			// requested again instead of staying missing until the next change.
			if probes < len(tailProbes) && time.Since(lastSend) >= tailProbes[probes] {
				probes++
				for _, pkt := range packetizer.GeneratePadding(1) {
					pkt.Timestamp, pkt.PaddingSize = lastTS, 1
					_ = p.track.WriteRTP(pkt)
				}
			}
			timer.Reset(0)
			continue
		}
		if sourcePaced {
			timer.Reset(0)
		} else {
			deadline = nextCapture(deadline, captureStart, t0, interval)
			timer.Reset(time.Until(deadline))
		}
		t1 := time.Now()

		// Resolution scaling: when the bitrate can't carry the full
		// picture, send 1/4 or 1/16 of the pixels and let the viewer scale
		// it up (see resScaler).
		fs := 1 // how much smaller than the source this frame already is
		if f.GPU != nil {
			fs = srcScale
		}
		if next := res.update(t1, f.Width*fs, f.Height*fs, kbps*1000); next != scale {
			log.Printf("source %s: resolution 1/%d (%d kbps for %dx%d)", p.id, next*next, kbps, f.Width*fs, f.Height*fs)
			scale = next
			applyCapture()
			p.keys.request(keyScale)
			continue // this frame is at the old scale
		}
		switch {
		case f.GPU != nil && fs != scale:
			continue // captured before the source switched scale
		case f.Pix != nil && scale > 1:
			capture.Downscale(f, scale, &scaled)
			f = &scaled
		}
		if enc != nil {
			if ew, eh := enc.Size(); ew != f.Width&^1 || eh != f.Height&^1 {
				enc.Close()
				enc = nil
			}
		}
		if enc == nil {
			opts := p.opts
			opts.BitrateKbps = kbps // keep the congestion-controlled cap
			// Offer the capture's GPU device so a hardware encoder can take
			// frames without a round trip through the CPU.
			if d, ok := p.src.(interface{ GPUDevice() any }); ok {
				opts.GPUDevice = d.GPUDevice()
			}
			if enc, err = encoder.New(p.codec, f.Width, f.Height, opts); err != nil {
				// Usually permanent (no backend for this codec at this
				// size): say so once and retry slowly, e.g. after a resize.
				if msg := err.Error(); msg != lastOpenErr {
					log.Printf("source %s: %v", p.id, err)
					lastOpenErr = msg
				}
				enc = nil
				if errors.Is(err, encoder.ErrHardwareBusy) {
					// On a codec switch the old peer may still be closing.
					timer.Reset(250 * time.Millisecond)
				} else {
					timer.Reset(time.Second)
				}
				continue
			}
			lastOpenErr = ""
			pendingFormat = true
			p.keys.request(keyOpen)
		}
		// Right after switching back from GPU output the source may still
		// hold a GPU-only frame; wait for the next one.
		if f.Pix == nil && !acceptsGPU(enc) {
			continue
		}
		if elapsed := t1.Sub(lastRate); elapsed >= 250*time.Millisecond {
			sent := int(float64(sentBytes*8) / elapsed.Seconds())
			lastRate, sentBytes = t1, 0
			// Only reconfigure on meaningful changes; it isn't free.
			if k := p.targetKbps(sent); k < kbps*9/10 || k > kbps*11/10 {
				if err := enc.SetBitrate(k); err == nil {
					kbps = k
					rateError = false
				} else if !rateError {
					log.Printf("source %s: change bitrate to %d kbps: %v", p.id, k, err)
					rateError = true
				}
			}
		}

		// Stamp the frame with when it was on screen when the source says
		// (the grab can lag that by up to an interval of pacing), kept
		// increasing by enough that no two frames share an RTP timestamp.
		stamp := t0
		if !f.Time.IsZero() && f.Time.Before(t0) && t0.Sub(f.Time) < time.Second {
			stamp = f.Time
		}
		if stamp.Sub(lastStamp) < time.Millisecond {
			stamp = lastStamp.Add(time.Millisecond)
		}
		ts := tsBase + uint32(stamp.Sub(start)*90000/time.Second)
		size := 0
		var sending time.Duration
		pts, key := t0.Sub(start).Milliseconds(), p.keys.take(time.Now())
		isKey, begun := key != "", false // begun: some of the keyframe was sent
		emit := func(data []byte, last bool) {
			started := time.Now()
			pkts := packetizer.Packetize(data, 0)
			if isKey && len(pkts) > 0 {
				p.keys.sending(started, pkts[0].SequenceNumber, pkts[len(pkts)-1].SequenceNumber, len(data), !begun)
				begun = true // parameter sets alone make no packets
			}
			size += len(data)
			for _, pkt := range pkts {
				pkt.Timestamp = ts
				pkt.Marker = pkt.Marker && last
				_ = p.track.WriteRTP(pkt)
			}
			sending += time.Since(started)
		}
		if slices, ok := enc.(interface {
			EncodeSlices(*capture.Frame, int64, bool, func([]byte, bool)) (bool, error)
		}); ok {
			isKey, err = slices.EncodeSlices(f, pts, isKey, emit)
		} else {
			var data []byte
			data, isKey, err = enc.Encode(f, pts, isKey)
			if err == nil && len(data) > 0 {
				emit(data, true)
			}
		}
		if key != "" && (err != nil || size == 0) {
			p.keys.request(key) // still owed
		}
		if err != nil {
			log.Printf("source %s: encode: %v", p.id, err)
			counts.EncodeErrors++
			if size > 0 {
				// Part of the frame went out: its timestamp is taken, even if
				// the retry captures the same picture.
				lastStamp = stamp
			}
			if errors.Is(err, encoder.ErrReopen) {
				enc.Close()
				enc = nil
			}
			continue
		}
		encodeTime := time.Since(t1) - sending
		if size == 0 {
			counts.Empty++
			continue
		}
		if isKey {
			p.keys.sent(key, size)
		}
		lastSend, lastTS, probes = time.Now(), ts, 0
		counts.Sent++
		sentBytes += size
		if !lastSent.IsZero() && counts.Sent > 1 {
			d := float64(stamp.Sub(lastSent).Microseconds()) / 1000
			counts.sum += d
			counts.sq += d * d
		}
		lastStamp, lastSent = stamp, stamp

		ew, eh := enc.Size()
		p.statsMu.Lock()
		p.stats = pipelineStats{
			Width: ew, Height: eh, Rates: rates,
			SendMs:      float64(sending.Microseconds()) / 1000,
			CaptureMs:   float64(t0.Sub(captureStart).Microseconds()) / 1000, // includes waiting for an update
			EncodeMs:    float64(encodeTime.Microseconds()) / 1000,
			Bytes:       size,
			BitrateKbps: kbps,
			Keyframes:   p.keys.snapshot(),
		}
		p.statsMu.Unlock()
	}
}

// acceptsGPU reports whether enc encodes capture.Frame.GPU handles directly.
func acceptsGPU(enc encoder.Encoder) bool {
	g, ok := enc.(interface{ AcceptsGPUFrames() bool })
	return ok && g.AcceptsGPUFrames()
}

func (p *pipeline) Stats() pipelineStats {
	p.statsMu.Lock()
	defer p.statsMu.Unlock()
	return p.stats
}

func (p *pipeline) Close() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
	<-p.done
}

// nextCapture keeps a steady cadence despite small timer wakeup delays.
// Rebase after a stall so we never send a burst to catch up. A capture
// that blocked waiting for changes counts from near the end of the wait.
func nextCapture(deadline, start, end time.Time, interval time.Duration) time.Time {
	grabbed := start
	if g := end.Add(-interval / 4); g.After(start) {
		grabbed = g
	}
	if late := grabbed.Sub(deadline); deadline.IsZero() || late < 0 || late > min(2*time.Millisecond, interval/4) {
		deadline = grabbed
	}
	return deadline.Add(interval)
}
