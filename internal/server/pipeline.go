package server

import (
	"bytes"
	"errors"
	"log"
	"math"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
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
	id           string
	key          string // in Server.pipelines
	src          capture.Source
	codec        encoder.Codec
	track        *webrtc.TrackLocalStaticRTP
	opts         encoder.Options
	profileReady chan struct{} // closed after the first successful profile keyframe

	wakeMu    sync.Mutex // serializes native wakeups with source destruction
	interrupt func()
	keyframe  atomic.Bool
	done      chan struct{} // closed when the capture loop exits
	stop      chan struct{}
	refs      int // guarded by Server.mu

	statsMu sync.Mutex
	stats   pipelineStats
	sampled time.Time

	viewersMu sync.Mutex
	viewers   map[*session]*viewerRate

	// link, if set, carries this pipeline's only viewer instead of track.
	link *frameLink
}

// minBitrate is the floor congestion control may push the encoder to.
const minBitrate = 500_000

type viewerRate struct {
	bwe  cc.BandwidthEstimator
	rc   *rateControl
	path pathCongestion

	budget int // for video, out of rc.cap; 0 before the first
}

func (p *pipeline) addViewer(s *session, bwe cc.BandwidthEstimator) {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	p.viewers[s] = &viewerRate{bwe: bwe, rc: newRateControl(minBitrate, p.opts.BitrateKbps*1000)}
}

func (p *pipeline) removeViewer(s *session) {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	if v := p.viewers[s]; v != nil {
		if b, ok := v.bwe.(*repairBWE); ok && b.pacer != nil {
			b.pacer.cancel()
		}
	}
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
		st["pathCongested"] = v.path.active(time.Now())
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
	limit := p.opts.BitrateKbps * 1000
	target := limit
	for _, v := range p.viewers {
		st := v.bwe.GetStats()
		loss, _ := st["averageLoss"].(float64)
		// Video that fills its budget fills the cap: repair takes the rest.
		sent := sentBps
		if v.budget > 0 {
			sent = int(float64(sentBps) * float64(v.rc.cap) / float64(v.budget))
		}
		if b, ok := v.bwe.(interface{ setApplicationLimited(bool) }); ok {
			b.setApplicationLimited(float64(sent) < appLimitedShare*float64(v.rc.cap))
		}
		// Only excess loss should prevent recovery on a lossy link.
		if st["lossReady"] == true {
			inherent, _ := st["inherentLoss"].(float64)
			loss = max(0, loss-inherent)
		}
		var delivery, sample deliverySample
		if b, ok := v.bwe.(interface{ monitor() *deliveryMonitor }); ok {
			delivery = b.monitor().snapshot()
			v.path.mark(b.monitor().lastLoss())
		}
		if st["cc"] != "loss-v2" { // which weighs delivery itself
			sample = delivery
		}
		now, overuse := time.Now(), st["usage"] == "overuse"
		c := v.rc.withDelivery(now, sample, v.bwe.GetTargetBitrate(), sent, overuse, loss)
		v.path.observe(delivery, overuse, v.rc.cap < limit*9/10)
		if b, ok := v.bwe.(*repairBWE); ok {
			c = b.delivery.budget(c, limit, overuse, v.path.active(now))
			// Allow for encoders that overshoot their bitrate target.
			b.setPace(max(v.rc.cap, sentBps))
		}
		v.budget = c
		target = min(target, c)
	}
	return target / 1000
}

// congested reports whether any viewer's path has no room for bursts.
func (p *pipeline) congested(now time.Time) bool {
	p.viewersMu.Lock()
	defer p.viewersMu.Unlock()
	for _, v := range p.viewers {
		if v.path.active(now) {
			return true
		}
	}
	return false
}

type pipelineStats struct {
	FullChroma     bool
	BitDepth       int
	SourceTransfer string
	Width, Height  int
	CaptureMs      float64
	EncodeMs       float64 // excludes SendMs, even where a sliced encoder overlaps them
	SendMs         float64
	Bytes          int
	BitrateKbps    int
	BufferMs       int `json:",omitempty"` // rate buffer, of encoders that can resize it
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
	return newLinkPipeline(id, c, src, opts, nil)
}

// newLinkPipeline sends to link's viewer alone, if link is set.
func newLinkPipeline(id string, c encoder.Codec, src capture.Source, opts encoder.Options, link *frameLink) (*pipeline, error) {
	v := (videoFormat{codec: c, ten: opts.TenBit}).rtp()
	track, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: v.mime, ClockRate: 90000, SDPFmtpLine: v.fmtp},
		"video", "urdp-"+id)
	if err != nil {
		return nil, err
	}
	p := &pipeline{
		id: id, codec: c, src: src, track: track, opts: opts,
		done: make(chan struct{}), stop: make(chan struct{}),
		viewers: map[*session]*viewerRate{}, link: link,
	}
	if opts.TenBit || opts.FullChroma {
		p.profileReady = make(chan struct{})
	}
	if src, ok := src.(interface{ Wake() }); ok {
		p.interrupt = src.Wake
	}
	if link != nil {
		link.mu.Lock()
		link.wakeCapture = p.wake
		link.mu.Unlock()
	}
	go p.run()
	return p, nil
}

// Hardware registration alone does not guarantee support at this size.
// Confirm the profile before committing it to the answer.
func (p *pipeline) confirmProfile() bool {
	select {
	case <-p.profileReady:
		return true
	case <-p.done:
		return false
	case <-time.After(3 * time.Second):
		return false
	}
}

// Some HEVC drivers accept a P010 input but still emit Main. Check
// general_profile_idc in the first Annex B sequence parameter set.
func hevcMain10(data []byte) bool {
	for nal := range bytes.SplitSeq(data, []byte{0, 0, 1}) {
		if len(nal) >= 4 && (nal[0]>>1)&63 == 33 {
			return nal[3]&31 == 2
		}
	}
	return false
}

func (p *pipeline) run() {
	// Graphics drivers keep the current context per thread. Never unlocked,
	// so the thread ends with the stream and none finds another's, freed.
	runtime.LockOSThread()
	defer close(p.done)
	defer func() {
		p.wakeMu.Lock()
		p.interrupt = nil
		p.wakeMu.Unlock()
		p.src.Close()
	}()

	probing := p.opts.TenBit || p.opts.FullChroma
	var srgb bool
	depth := 8
	if p.opts.TenBit {
		depth = 10
		if src, ok := p.src.(interface{ EnableTenBit() }); ok {
			src.EnableTenBit()
		}
	}

	if p.opts.HDR10 {
		src, ok := p.src.(interface{ EnableHDR10() bool })
		if !ok || !src.EnableHDR10() {
			return
		}
	}
	var enc encoder.Encoder
	var lastOpenErr string
	defer func() {
		if enc != nil {
			enc.Close()
		}
	}()

	interval := time.Second / time.Duration(p.opts.FPS)
	var retry <-chan time.Time
	start := time.Now()
	kbps := p.opts.BitrateKbps
	lastRate := start
	var rateError bool
	var bufferMs, badBufferMs int // the running encoder's, 0 if unknown; a size it refused
	setBuffer := func(ms int) {
		b, ok := enc.(encoder.BufferSizer)
		if !ok || ms == bufferMs || ms == badBufferMs {
			return
		}
		if err := b.SetBufferMs(ms); err != nil {
			log.Printf("source %s: rate buffer: %v", p.id, err)
			badBufferMs = ms
			return
		}
		bufferMs, badBufferMs = ms, 0
	}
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
		gpu := hasGPU && (p.opts.HDR10 || enc != nil && acceptsGPU(enc))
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
	var lastStamp, lastSent time.Time // lastStamp includes frames that failed partway
	countStart := time.Now()
	tally := func() {
		if elapsed := time.Since(countStart); elapsed >= time.Second {
			res.observeFPS(counts.Sent, elapsed)
			if n := float64(counts.Sent - 1); n > 0 {
				mean := counts.sum / n
				counts.SendIntervalMs = mean
				counts.SendIntervalStdMs = math.Sqrt(max(0, counts.sq/n-mean*mean))
			}
			rates, counts, countStart = counts, frameCounts{}, time.Now()
			p.statsMu.Lock()
			p.stats.Rates, p.sampled = rates, countStart
			p.statsMu.Unlock()
		}
	}

	for {
		if retry != nil {
			select {
			case <-p.stop:
				return
			case <-retry:
			}
			retry = nil
		}
		select {
		case <-p.stop:
			return
		default:
		}

		// Only pull when both stages have capacity. During Encode or a network
		// stall the native capture queue replaces stale pictures with fresh ones.
		tally()
		if pendingFormat {
			applyCapture()
			pendingFormat = false
		}
		if !probing && p.link != nil && !p.link.waitReady(p.stop, kbps*1000) {
			return
		}
		captureStart := time.Now()
		wait := interval
		// Native waits are interruptible. A keyframe on a still screen uses the
		// held image without waiting for an unrelated desktop update.
		if enc != nil && capture.EventDriven(p.src) {
			wait = time.Duration(math.MaxInt64) // until an update or Wake
			if p.keyframe.Load() || (p.link != nil && p.link.recovering()) {
				wait = 0
			}
		}
		f, changed, err := p.src.Capture(wait)
		t0 := time.Now()
		counts.Captures++
		if errors.Is(err, capture.ErrNotFound) {
			log.Printf("source %s: window gone", p.id)
			return
		}
		if err != nil {
			log.Printf("source %s: capture: %v", p.id, err)
			counts.CaptureErrors++
			retry = time.After(interval)
			continue
		}
		if !capture.EventDriven(p.src) {
			retry = time.After(time.Until(captureStart.Add(interval)))
		}
		// Nothing new on screen: send nothing rather than re-encode an
		// identical picture, unless a viewer needs a keyframe.
		if !changed && (f.Pending || (enc != nil && !p.keyframe.Load() && (p.link == nil || !p.link.recovering()))) {
			counts.Unchanged++
			continue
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
			p.keyframe.Store(true)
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
			if ew, eh := enc.Size(); ew != f.Width&^1 || eh != f.Height&^1 || srgb != f.SRGB {
				enc.Close()
				enc = nil
			}
		}
		if enc == nil {
			opts := p.opts
			opts.TemporalLayers = p.link != nil
			srgb = f.SRGB
			opts.SRGB = srgb
			opts.BitrateKbps = kbps // keep the congestion-controlled cap
			// Offer the capture's GPU device so a hardware encoder can take
			// frames without a round trip through the CPU.
			if d, ok := p.src.(interface{ GPUDevice() any }); ok {
				opts.GPUDevice = d.GPUDevice()
			}
			if enc, err = encoder.New(p.codec, f.Width, f.Height, opts); err != nil {
				if probing && !errors.Is(err, encoder.ErrHardwareBusy) {
					log.Printf("source %s: %v", p.id, err)
					return
				}
				// Usually permanent (no backend for this codec at this
				// size): say so once and retry slowly, e.g. after a resize.
				if msg := err.Error(); msg != lastOpenErr {
					log.Printf("source %s: %v", p.id, err)
					lastOpenErr = msg
				}
				enc = nil
				if errors.Is(err, encoder.ErrHardwareBusy) {
					// On a codec switch the old peer may still be closing.
					retry = time.After(250 * time.Millisecond)
				} else {
					retry = time.After(time.Second)
				}
				continue
			}
			if probing {
				data, key, err := enc.Encode(f, 0, true)
				if err != nil || !key || len(data) == 0 {
					log.Printf("source %s: profile keyframe failed (%v)", p.id, err)
					return
				}
				if p.codec == encoder.H265 && !hevcMain10(data) {
					log.Printf("source %s: expected HEVC Main 10 sequence header", p.id)
					return
				}
				close(p.profileReady)
			}
			lastOpenErr = ""
			bufferMs, badBufferMs = 0, 0
			if _, ok := enc.(encoder.BufferSizer); ok {
				bufferMs = encoder.DefaultBufferMs
			}
			// Before the first keyframe, the biggest burst of all.
			setBuffer(bufferSize(p.congested(t1), p.opts.FPS))
			pendingFormat = true
			p.keyframe.Store(true)
			if probing {
				// Discard the probe. Send a fresh keyframe once the viewer connects.
				probing = false
				continue
			}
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
			k := p.targetKbps(sent)
			setBuffer(bufferSize(p.congested(t1), p.opts.FPS))
			if k < kbps*9/10 || k > kbps*11/10 {
				if err := enc.SetBitrate(k); err == nil {
					kbps = k
					rateError = false
				} else if !rateError {
					log.Printf("source %s: change bitrate to %d kbps: %v", p.id, k, err)
					rateError = true
				}
			}
		}

		// Prefer the presentation time. Keep RTP timestamps increasing even
		// when two captures report the same presentation.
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
		emit := func(data []byte, last bool) {
			started := time.Now()
			size += len(data)
			for _, pkt := range packetizer.Packetize(data, 0) {
				pkt.Timestamp = ts
				pkt.Marker = pkt.Marker && last
				_ = p.track.WriteRTP(pkt)
			}
			sending += time.Since(started)
		}
		pts, key := t0.Sub(start).Milliseconds(), p.keyframe.Swap(false)
		if p.link != nil {
			err = p.encodeLink(enc, f, pts, key, stamp, &size, &sending)
		} else if slices, ok := enc.(interface {
			EncodeSlices(*capture.Frame, int64, bool, func([]byte, bool)) (bool, error)
		}); ok {
			_, err = slices.EncodeSlices(f, pts, key, emit)
		} else {
			var data []byte
			data, _, err = enc.Encode(f, pts, key)
			if err == nil && len(data) > 0 {
				emit(data, true)
			}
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
		transfer := "unknown"
		if p.opts.HDR10 {
			transfer = "pq"
		} else if srgb {
			transfer = "srgb"
		}
		p.stats = pipelineStats{FullChroma: p.opts.FullChroma, BitDepth: depth, SourceTransfer: transfer,
			Width: ew, Height: eh, Rates: rates,
			SendMs:      float64(sending.Microseconds()) / 1000,
			CaptureMs:   float64(t0.Sub(captureStart).Microseconds()) / 1000, // includes waiting for an update
			EncodeMs:    float64(encodeTime.Microseconds()) / 1000,
			Bytes:       size,
			BitrateKbps: kbps,
			BufferMs:    bufferMs,
		}
		p.statsMu.Unlock()
	}
}

// encodeLink encodes one frame for the pipeline's frame link and sends it.
func (p *pipeline) encodeLink(enc encoder.Encoder, f *capture.Frame, pts int64, key bool, stamp time.Time, size *int, sending *time.Duration) error {
	re, ok := enc.(encoder.ReferenceEncoder)
	ok = ok && re.SupportsReferences()
	refs, key := p.link.plan(ok, key)
	var data []byte
	var isKey bool
	var err error
	if ok {
		data, isKey, err = re.EncodeReferences(f, pts, key, refs)
	} else {
		data, isKey, err = enc.Encode(f, pts, key)
	}
	if err != nil || len(data) == 0 {
		if key {
			p.keyframe.Store(true)
		}
		return err
	}
	started := time.Now()
	layered, native := enc.(interface{ Disposable() bool })
	if err := p.link.send(data, isKey, native && layered.Disposable(), stamp); errors.Is(err, errLinkClosed) {
		return nil // the viewer left; its session cleans up
	} else if err != nil {
		return err
	}
	*size, *sending = len(data), time.Since(started)
	return nil
}

// acceptsGPU reports whether enc encodes capture.Frame.GPU handles directly.
func acceptsGPU(enc encoder.Encoder) bool {
	g, ok := enc.(interface{ AcceptsGPUFrames() bool })
	return ok && g.AcceptsGPUFrames()
}

func (p *pipeline) Stats() pipelineStats {
	p.statsMu.Lock()
	defer p.statsMu.Unlock()
	st := p.stats
	if time.Since(p.sampled) > 2*time.Second {
		st.Rates = frameCounts{}
	}
	return st
}

func (p *pipeline) wake() {
	p.wakeMu.Lock()
	defer p.wakeMu.Unlock()
	if p.interrupt != nil {
		p.interrupt()
	}
}

func (p *pipeline) requestKeyframe() {
	p.keyframe.Store(true)
	p.wake()
}

func (p *pipeline) Close() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
		p.wake()
	}
	<-p.done
}
