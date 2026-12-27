package encoder

// Software H.264 with libx264, tuned for interactive latency: no B-frames,
// no lookahead, sliced threads, and one-frame-in/one-frame-out operation.

/*
#cgo pkg-config: x264
#cgo CFLAGS: -O3
#cgo windows LDFLAGS: -static -lpthread
#include <pthread.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <x264.h>

// BT.709 limited range, 8-bit fixed point. Chroma is the 2x2 average.
// Written as simple per-row loops so the compiler auto-vectorizes them.
static void bgra_to_i420(const uint8_t *restrict src, int stride, int w, int h,
		uint8_t *restrict y, int ys, uint8_t *restrict u, int us, uint8_t *restrict v, int vs) {
	for (int j = 0; j < h; j++) {
		const uint8_t *s = src + (size_t)j * stride;
		uint8_t *d = y + (size_t)j * ys;
		for (int i = 0; i < w; i++)
			d[i] = (uint8_t)(((47 * s[4 * i + 2] + 157 * s[4 * i + 1] + 16 * s[4 * i] + 128) >> 8) + 16);
	}
	for (int j = 0; j < h; j += 2) {
		const uint8_t *s0 = src + (size_t)j * stride, *s1 = s0 + stride;
		uint8_t *du = u + (size_t)(j / 2) * us, *dv = v + (size_t)(j / 2) * vs;
		for (int i = 0; i < w / 2; i++) {
			int b = s0[8 * i] + s0[8 * i + 4] + s1[8 * i] + s1[8 * i + 4];
			int g = s0[8 * i + 1] + s0[8 * i + 5] + s1[8 * i + 1] + s1[8 * i + 5];
			int r = s0[8 * i + 2] + s0[8 * i + 6] + s1[8 * i + 2] + s1[8 * i + 6];
			du[i] = (uint8_t)(((-26 * r - 86 * g + 112 * b + 512) >> 10) + 128);
			dv[i] = (uint8_t)(((112 * r - 102 * g - 10 * b + 512) >> 10) + 128);
		}
	}
}

// The VBV buffer bounds how big a burst (e.g. a keyframe) can be, and so how
// long it occupies the link, at some cost to keyframe quality.
static int vbv_buffer(int kbps, int ms) { return (int)((int64_t)kbps * ms / 1000); }

// One finished NAL. x264 runs its slices in parallel, so they arrive from
// several threads in any order; enc_next hands them out in stream order.
typedef struct {
	uint8_t *buf;
	int cap, size, first, last; // macroblock range; first < 0 for headers
} nalu;

#define MAX_NALUS 64

typedef struct {
	x264_t *h;
	x264_picture_t in, out;
	int64_t pts;
	// Sliced output, when enabled at open.
	int mbs;
	pthread_mutex_t mu;
	pthread_cond_t cond;
	nalu q[MAX_NALUS];
	int n, header, next_mb; // queued; next to hand out
	int failed, done;
} enc;

// x264 calls this on the thread that finished the NAL. The escaping it does
// here would otherwise happen serially after the whole frame.
static void on_nalu(x264_t *h, x264_nal_t *nal, void *opaque) {
	enc *e = opaque;
	int vcl = nal->i_type >= NAL_SLICE && nal->i_type <= NAL_SLICE_IDR;
	pthread_mutex_lock(&e->mu);
	nalu *s = e->n < MAX_NALUS ? &e->q[e->n] : NULL;
	int need = nal->i_payload * 3 / 2 + 5 + 64; // per x264_nal_encode
	if (s && s->cap < need) {
		free(s->buf);
		s->buf = malloc(need);
		s->cap = s->buf ? need : 0;
	}
	if (!s || !s->buf) {
		e->failed = 1;
		pthread_cond_signal(&e->cond);
		pthread_mutex_unlock(&e->mu);
		return;
	}
	e->n++;
	s->size = 0; // not ready yet
	pthread_mutex_unlock(&e->mu);

	x264_nal_encode(h, s->buf, nal);

	pthread_mutex_lock(&e->mu);
	s->first = vcl ? nal->i_first_mb : -1;
	s->last = nal->i_last_mb;
	s->size = nal->i_payload;
	pthread_cond_signal(&e->cond);
	pthread_mutex_unlock(&e->mu);
}

static enc *enc_open(int w, int h, int fps, int kbps, int buffer_ms, int keyint, int threads, int sliced, int srgb) {
	x264_param_t p;
	if (x264_param_default_preset(&p, "ultrafast", "zerolatency") < 0) return NULL;
	p.i_width = w;
	p.i_height = h;
	p.i_csp = X264_CSP_I420;
	p.i_fps_num = fps;
	p.i_fps_den = 1;
	p.i_timebase_num = 1;
	p.i_timebase_den = 1000;
	// VFR rate control would hold each frame until the next one arrives
	// to learn its duration: a frame of latency, or worse, since frames are
	// only produced when the screen changes. CFR just under-credits VBV
	// refill across idle gaps, which errs on the safe side.
	p.b_vfr_input = 0;
	p.i_threads = threads;
	p.i_keyint_max = keyint;
	p.b_repeat_headers = 1;
	p.b_annexb = 1;
	p.i_log_level = X264_LOG_WARNING;
	// Quality-targeted with a VBV cap: static desktops cost almost
	// nothing, while bursts are bounded so they don't queue on the wire.
	p.rc.i_rc_method = X264_RC_CRF;
	p.rc.f_rf_constant = 23;
	p.rc.i_vbv_max_bitrate = kbps;
	p.rc.i_vbv_buffer_size = vbv_buffer(kbps, buffer_ms);
	p.vui.b_fullrange = 0;
	p.vui.i_colorprim = 1;
	p.vui.i_transfer = srgb ? 13 : 1;
	p.vui.i_colmatrix = 1;
	if (x264_param_apply_profile(&p, "baseline") < 0) return NULL;
	if (sliced) p.nalu_process = on_nalu;
	enc *e = calloc(1, sizeof(enc));
	if (!e) return NULL;
	e->mbs = ((w + 15) / 16) * ((h + 15) / 16);
	e->h = x264_encoder_open(&p);
	if (!e->h) { free(e); return NULL; }
	if (x264_picture_alloc(&e->in, X264_CSP_I420, w, h) < 0) goto close;
	if (pthread_mutex_init(&e->mu, NULL)) goto clean;
	if (pthread_cond_init(&e->cond, NULL)) goto destroy;
	return e;
destroy:
	pthread_mutex_destroy(&e->mu);
clean:
	x264_picture_clean(&e->in);
close:
	x264_encoder_close(e->h);
	free(e);
	return NULL;
}

static void enc_close(enc *e) {
	x264_picture_clean(&e->in);
	x264_encoder_close(e->h);
	for (int i = 0; i < MAX_NALUS; i++) free(e->q[i].buf);
	pthread_cond_destroy(&e->cond);
	pthread_mutex_destroy(&e->mu);
	free(e);
}

// Converts rows [j0, j1) of src; j0 and j1 must be even.
static void enc_convert(enc *e, const uint8_t *src, int stride, int w, int j0, int j1) {
	x264_image_t *im = &e->in.img;
	bgra_to_i420(src + (size_t)j0 * stride, stride, w, j1 - j0,
		im->plane[0] + (size_t)j0 * im->i_stride[0], im->i_stride[0],
		im->plane[1] + (size_t)(j0 / 2) * im->i_stride[1], im->i_stride[1],
		im->plane[2] + (size_t)(j0 / 2) * im->i_stride[2], im->i_stride[2]);
}

// Converts the rectangle at (x, y) of size w x h; all even.
static void enc_convert_rect(enc *e, const uint8_t *src, int stride, int x, int y, int w, int h) {
	x264_image_t *im = &e->in.img;
	bgra_to_i420(src + (size_t)y * stride + (size_t)x * 4, stride, w, h,
		im->plane[0] + (size_t)y * im->i_stride[0] + x, im->i_stride[0],
		im->plane[1] + (size_t)(y / 2) * im->i_stride[1] + x / 2, im->i_stride[1],
		im->plane[2] + (size_t)(y / 2) * im->i_stride[2] + x / 2, im->i_stride[2]);
}

static uint8_t *enc_plane(enc *e, int i, int *stride) { *stride = e->in.img.i_stride[i]; return e->in.img.plane[i]; }

// Returns encoded byte count (Annex B, all NALs contiguous) or <0 on error.
// Pass NULL for out when on_nalu takes the output: x264's own is invalid then.
static int enc_encode(enc *e, int64_t pts_ms, int idr, uint8_t **out) {
	x264_nal_t *nals;
	int n;
	e->in.i_pts = pts_ms;
	e->in.i_type = idr ? X264_TYPE_IDR : X264_TYPE_AUTO;
	int size = x264_encoder_encode(e->h, &nals, &n, &e->in, &e->out);
	if (size > 0 && out) *out = nals[0].p_payload;
	return size;
}

static void enc_begin(enc *e) {
	e->n = e->header = e->next_mb = e->failed = e->done = 0;
	e->in.opaque = e;
}

// Encodes the frame, feeding enc_next on another thread.
static int enc_encode_sliced(enc *e, int64_t pts_ms, int idr) {
	int size = enc_encode(e, pts_ms, idr, NULL);
	pthread_mutex_lock(&e->mu);
	e->done = 1;
	pthread_cond_signal(&e->cond);
	pthread_mutex_unlock(&e->mu);
	return size;
}

// Waits for the next NAL in stream order: headers as produced, then slices
// by position. Returns its size, 0 after the frame's last slice, or <0 if the
// frame will not complete.
static int enc_next(enc *e, uint8_t **out, int *last) {
	int size = -1;
	pthread_mutex_lock(&e->mu);
	for (;;) {
		if (e->next_mb == e->mbs) { size = 0; break; }
		nalu *s = NULL;
		// Headers precede every slice and come from one thread.
		if (e->header < e->n && e->q[e->header].size && e->q[e->header].first < 0) {
			s = &e->q[e->header++];
		} else {
			for (int i = e->header; i < e->n && !s; i++)
				if (e->q[i].size && e->q[i].first == e->next_mb) s = &e->q[i];
			if (s) e->next_mb = s->last + 1;
		}
		if (s && !e->failed) {
			*out = s->buf;
			*last = e->next_mb == e->mbs;
			size = s->size;
			break;
		}
		if (e->failed || e->done) break;
		pthread_cond_wait(&e->cond, &e->mu);
	}
	pthread_mutex_unlock(&e->mu);
	return size;
}

static int enc_set_rate(enc *e, int kbps, int buffer_ms) {
	x264_param_t p;
	x264_encoder_parameters(e->h, &p);
	p.rc.i_vbv_max_bitrate = kbps;
	p.rc.i_vbv_buffer_size = vbv_buffer(kbps, buffer_ms);
	return x264_encoder_reconfig(e->h, &p);
}

static int enc_last_idr(enc *e) { return e->out.b_keyframe; }
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/kevmo314/urdp/internal/capture"
)

func init() {
	Register(Backend{Name: "x264", Codec: H264, New: func(w, h int, o Options) (Encoder, error) { return newX264(w, h, o) }})
}

// x264Encoder is a single-stream H.264 encoder. Not safe for concurrent use.
type x264Encoder struct {
	e    *C.enc
	w, h int
	opts Options
	// Current rate ceiling and VBV size.
	kbps, bufferMs int
	// primed is set once the input picture holds a complete frame, after
	// which frames with dirty rectangles only need those converted.
	primed bool
	sliced bool
	size   int // of the last frame, in bytes
	buf    []byte
}

// inlineSize is the frame size below which overlapping encoding with sending
// saves less than waking another thread costs. It is judged by the previous
// frame, so the first large one after small ones, including x264's own
// periodic keyframes, isn't overlapped; requested keyframes always are.
const inlineSize = 16 << 10

// newX264 creates an encoder for w x h frames. Dimensions are rounded
// down to even values as required by 4:2:0 chroma subsampling.
func newX264(w, h int, o Options) (*x264Encoder, error) { return openX264(w, h, o, true) }

func openX264(w, h int, o Options, sliced bool) (*x264Encoder, error) {
	w, h, o, err := normalize(w, h, o)
	if err != nil {
		return nil, err
	}
	threads := min(runtime.NumCPU(), 6)
	e := C.enc_open(C.int(w), C.int(h), C.int(o.FPS), C.int(o.BitrateKbps), DefaultBufferMs, C.int(o.FPS*o.KeyintSeconds), C.int(threads), cbool(sliced), cbool(o.SRGB))
	if e == nil {
		return nil, errors.New("encoder: x264_encoder_open failed")
	}
	return &x264Encoder{e: e, w: w, h: h, opts: o, sliced: sliced, kbps: o.BitrateKbps, bufferMs: DefaultBufferMs}, nil
}

// SetBitrate changes the VBV ceiling on the fly, e.g. in response to
// congestion control.
func (e *x264Encoder) SetBitrate(kbps int) error { return e.setRate(kbps, e.bufferMs) }

// SetBufferMs resizes the VBV buffer.
func (e *x264Encoder) SetBufferMs(ms int) error { return e.setRate(e.kbps, ms) }

func (e *x264Encoder) setRate(kbps, bufferMs int) error {
	if C.enc_set_rate(e.e, C.int(kbps), C.int(bufferMs)) < 0 {
		return errors.New("encoder: x264_encoder_reconfig failed")
	}
	e.kbps, e.bufferMs = kbps, bufferMs
	return nil
}

func (e *x264Encoder) Codec() Codec { return H264 }

// Size is the encoded frame size.
func (e *x264Encoder) Size() (int, int) { return e.w, e.h }

// Encode converts and compresses f, returning Annex B NAL units that
// remain valid until the next call. keyframe forces an IDR frame. A nil
// result with no error means the encoder produced no output for f.
func (e *x264Encoder) Encode(f *capture.Frame, ptsMs int64, keyframe bool) ([]byte, bool, error) {
	if e.sliced {
		e.buf = e.buf[:0]
		key, err := e.EncodeSlices(f, ptsMs, keyframe, func(nal []byte, _ bool) { e.buf = append(e.buf, nal...) })
		if err != nil {
			return nil, false, err
		}
		return e.buf, key, nil
	}
	if err := e.prepare(f); err != nil {
		return nil, false, err
	}
	var out *C.uint8_t
	n := C.enc_encode(e.e, C.int64_t(ptsMs), cbool(keyframe), &out)
	if n < 0 {
		return nil, false, errors.New("encoder: x264_encoder_encode failed")
	}
	if n == 0 {
		return nil, false, nil
	}
	e.buf = append(e.buf[:0], unsafe.Slice((*byte)(unsafe.Pointer(out)), int(n))...)
	return e.buf, C.enc_last_idr(e.e) != 0, nil
}

// EncodeSlices is Encode, but hands each NAL unit to emit as soon as it and
// everything before it is done, while later slices are still encoding. The
// data is valid only during the call. If it fails after emitting part of a
// frame, the encoder must be reopened: its next frame would refer to one the
// viewer never got.
func (e *x264Encoder) EncodeSlices(f *capture.Frame, ptsMs int64, keyframe bool, emit func([]byte, bool)) (bool, error) {
	if err := e.prepare(f); err != nil {
		return false, err
	}
	C.enc_begin(e.e)
	var result C.int
	done := make(chan struct{})
	encode := func() {
		defer close(done)
		result = C.enc_encode_sliced(e.e, C.int64_t(ptsMs), cbool(keyframe))
	}
	// Even if emit panics, x264 must be finished before the caller can close it.
	defer func() { <-done }()
	if keyframe || e.size >= inlineSize {
		go encode()
	} else {
		encode()
	}
	e.size = 0
	n := C.int(0)
	for {
		var out *C.uint8_t
		var last C.int
		if n = C.enc_next(e.e, &out, &last); n <= 0 {
			break
		}
		e.size += int(n)
		emit(unsafe.Slice((*byte)(unsafe.Pointer(out)), int(n)), last != 0)
	}
	if <-done; result < 0 || n < 0 {
		return false, fmt.Errorf("%w: x264_encoder_encode failed", ErrReopen)
	}
	return C.enc_last_idr(e.e) != 0, nil
}

// prepare checks f and converts it into the encoder's input picture.
func (e *x264Encoder) prepare(f *capture.Frame) error {
	if f.Width < e.w || f.Height < e.h {
		return errors.New("encoder: frame smaller than encoder")
	}
	if len(f.Pix) < f.Stride*(e.h-1)+e.w*4 {
		return errors.New("encoder: frame has no CPU pixels")
	}
	if e.primed && f.Dirty != nil {
		e.convertDirty(f)
	} else {
		e.convert(f)
		e.primed = true
	}
	return nil
}

// convert fills the encoder's input picture from f, splitting the rows
// across goroutines; it's memory bound, so a few bands are enough.
// convertDirty converts only f's changed regions, falling back to a full
// conversion when they cover most of the frame anyway.
func (e *x264Encoder) convertDirty(f *capture.Frame) {
	bounds := image.Rect(0, 0, e.w, e.h)
	area := 0
	for _, r := range f.Dirty {
		area += r.Intersect(bounds).Dx() * r.Intersect(bounds).Dy()
	}
	if area > e.w*e.h/2 {
		e.convert(f)
		return
	}
	src := (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(f.Pix)))
	for _, r := range f.Dirty {
		// 4:2:0 chroma covers 2x2 blocks, so widen to even coordinates.
		r = image.Rect(r.Min.X&^1, r.Min.Y&^1, (r.Max.X+1)&^1, (r.Max.Y+1)&^1).Intersect(bounds)
		if r.Empty() {
			continue
		}
		C.enc_convert_rect(e.e, src, C.int(f.Stride), C.int(r.Min.X), C.int(r.Min.Y), C.int(r.Dx()), C.int(r.Dy()))
	}
}

func (e *x264Encoder) convert(f *capture.Frame) {
	src := (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(f.Pix)))
	bands := min(4, runtime.NumCPU())
	step := (e.h/bands + 1) &^ 1
	var wg sync.WaitGroup
	for j := 0; j < e.h; j += step {
		wg.Add(1)
		go func(j0, j1 int) {
			defer wg.Done()
			C.enc_convert(e.e, src, C.int(f.Stride), C.int(e.w), C.int(j0), C.int(j1))
		}(j, min(j+step, e.h))
	}
	wg.Wait()
}

// plane exposes input picture plane i (0=Y, 1=U, 2=V) for tests.
func (e *x264Encoder) plane(i int) ([]byte, int) {
	var stride C.int
	p := C.enc_plane(e.e, C.int(i), &stride)
	rows := e.h
	if i > 0 {
		rows /= 2
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), int(stride)*rows), int(stride)
}

func (e *x264Encoder) Close() {
	if e.e != nil {
		C.enc_close(e.e)
		e.e = nil
	}
}

func cbool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
