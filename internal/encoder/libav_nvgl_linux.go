//go:build libav && nvgl

package encoder

/*
#cgo pkg-config: gl ffnvcodec
#cgo LDFLAGS: -ldl
#include "nvgl_linux.h"
#include "nvslice_linux.h"
*/
import "C"

import (
	_ "embed"
	"fmt"
	"log"
	"strings"
	"unsafe"

	"github.com/kevmo314/urdp/internal/capture"
)

//go:embed nvgl.comp
var nvglShader string

func libavGPUSetup(ctx *C.AVCodecContext, device any, w, h int) error {
	d, ok := device.(capture.X11Desktop)
	if !ok || d.Width != w || d.Height != h || !strings.HasSuffix(C.GoString(ctx.codec.name), "_nvenc") {
		return fmt.Errorf("requires unscaled X11 desktop and NVENC")
	}
	pix := d.Pixmap()
	if pix == 0 {
		return fmt.Errorf("no compatible X11 pixmap")
	}
	if r := C.setup_gl(ctx, C.Pixmap(pix), cstr(nvglShader)); r != 0 {
		step := map[int]string{-1: "GLX 4.3 texture binding", -2: "CUDA device matching", -3: "FFmpeg CUDA device", -4: "shader or CUDA registration", -5: "CUDA frame pool"}[int(r)]
		if step == "" {
			return averr("CUDA frames", r)
		}
		return fmt.Errorf("nvgl: %s failed", step)
	}
	return nil
}

func (e *libavEncoder) sendGPU(f *capture.Frame, ptsMs int64, keyframe bool) error {
	if err := e.prepareGPU(f); err != nil {
		return err
	}
	return e.submit(e.hw, ptsMs, keyframe)
}
func (e *libavEncoder) prepareGPU(f *capture.Frame) error {
	d := e.device.(capture.X11Desktop)
	var cpu *C.AVFrame
	vk, external := f.GPU.(capture.VulkanBuffer)
	var bgra C.int
	if vk.BGRA {
		bgra = 1
	}
	if f.GPU == nil {
		// The pipeline opens the encoder after capturing its first CPU frame.
		if f.Pix == nil {
			return fmt.Errorf("nvgl: empty frame")
		}
		if e.frame == nil {
			if err := e.allocCPU(); err != nil {
				return err
			}
		}
		e.nv12.primed = false
		if err := e.convertCPU(f); err != nil {
			return err
		}
		cpu = e.frame
	} else if !external && f.GPU != d.Pixmap() {
		return fmt.Errorf("%w: X11 pixmap changed", ErrReopen)
	}
	if r := C.grab_gl(e.ctx, e.hw, cpu, C.uint64_t(vk.Generation), C.int(vk.FD), C.uint64_t(vk.Bytes), bgra); r != 0 {
		if external {
			d.DisableVulkan()
		} else {
			d.Disable()
		}
		return fmt.Errorf("%w: GLX/CUDA capture failed (%d)", ErrReopen, r)
	}
	return nil
}

type sliceEncoder struct {
	*libavEncoder
	s *C.nv_slices
}

func init() {
	Register(Backend{Name: "nvenc-slices", Codec: H264, Hardware: true, Experimental: true, New: func(w, h int, o Options) (Encoder, error) {
		if o.GPUDevice != nil && h >= 256 {
			e, err := newSlices(w, h, o)
			if err == nil {
				return e, nil
			}
			if err == ErrHardwareBusy {
				return nil, err
			}
			log.Printf("NVENC subframe readback unavailable, using libav: %v", err)
		}
		for _, backend := range libavEncoders {
			if backend.name == "h264_nvenc" {
				return newLibav(backend.name, H264, backend.opts, w, h, o)
			}
		}
		return nil, fmt.Errorf("no H264 encoder")
	}})
}

func newSlices(w, h int, o Options) (*sliceEncoder, error) {
	w, h, o, err := normalize(w, h, o)
	if err != nil {
		return nil, err
	}
	hwSession.Lock()
	if hwBusy {
		hwSession.Unlock()
		return nil, ErrHardwareBusy
	}
	hwBusy = true
	hwSession.Unlock()
	ctx := C.avcodec_alloc_context3(nil)
	if ctx == nil {
		hwSession.Lock()
		hwBusy = false
		hwSession.Unlock()
		return nil, fmt.Errorf("allocate CUDA context")
	}
	e := &sliceEncoder{libavEncoder: &libavEncoder{ctx: ctx, w: w, h: h, gpu: true, device: o.GPUDevice, codec: H264}}
	ctx.width = C.int(w)
	ctx.height = C.int(h)
	d, ok := o.GPUDevice.(capture.X11Desktop)
	if !ok || d.Width != w || d.Height != h {
		e.Close()
		return nil, fmt.Errorf("requires unscaled X11 capture")
	}
	pix := d.Pixmap()
	if pix == 0 || C.setup_gl(ctx, C.Pixmap(pix), cstr(nvglShader)) != 0 {
		e.Close()
		return nil, fmt.Errorf("GLX setup failed")
	}
	e.hw = C.av_frame_alloc()
	e.s = (*C.nv_slices)(C.calloc(1, C.sizeof_nv_slices))
	if e.hw == nil || e.s == nil {
		e.Close()
		return nil, fmt.Errorf("allocate NVENC resources")
	}
	if r := C.slices_open(e.s, ctx, C.int(o.FPS), C.int(o.KeyintSeconds*o.FPS), C.int(o.BitrateKbps)); r != 0 {
		e.Close()
		return nil, fmt.Errorf("open slices: %d", r)
	}
	return e, nil
}

func (e *sliceEncoder) Close() {
	C.slices_close(e.s)
	e.s = nil
	e.libavEncoder.Close()
}

func (e *sliceEncoder) SetBitrate(k int) error {
	if r := C.slices_rate(e.s, C.int(k)); r != 0 {
		return fmt.Errorf("NVENC bitrate: %d", r)
	}
	return nil
}

func (e *sliceEncoder) Encode(f *capture.Frame, pts int64, key bool) ([]byte, bool, error) {
	e.buf = e.buf[:0]
	idr, err := e.EncodeSlices(f, pts, key, func(data []byte, last bool) { e.buf = append(e.buf, data...) })
	return e.buf, idr, err
}

func (e *sliceEncoder) EncodeSlices(f *capture.Frame, pts int64, key bool, emit func([]byte, bool)) (bool, error) {
	if err := e.prepareGPU(f); err != nil {
		return false, err
	}
	defer C.slices_release(e.s)
	if r := C.slices_start(e.s, e.hw, C.int64_t(pts), cbool(key)); r != 0 {
		return false, fmt.Errorf("%w: submit slices: %d", ErrReopen, r)
	}
	for {
		var out C.NV_ENC_LOCK_BITSTREAM
		if r := C.slices_next(e.s, &out); r != 0 {
			return false, fmt.Errorf("%w: read slices: %d", ErrReopen, r)
		}
		data := C.GoBytes(unsafe.Add(out.bitstreamBufferPtr, uintptr(e.s.emitted)), C.int(out.bitstreamSizeInBytes-e.s.emitted))
		e.s.emitted = out.bitstreamSizeInBytes
		if r := C.slices_unlock(e.s); r != 0 {
			return false, fmt.Errorf("%w: unlock slices: %d", ErrReopen, r)
		}
		last := C.slices_last(e.s, &out) != 0
		emit(data, last)
		if last {
			return out.pictureType == C.NV_ENC_PIC_TYPE_IDR, nil
		}
	}
}
