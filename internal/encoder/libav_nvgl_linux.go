//go:build libav && nvgl

package encoder

/*
#cgo pkg-config: gl ffnvcodec
#cgo LDFLAGS: -ldl
#include "nvgl_linux.h"
*/
import "C"

import (
	_ "embed"
	"fmt"
	"strings"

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
	d := e.device.(capture.X11Desktop)
	var cpu *C.AVFrame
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
	} else if f.GPU != d.Pixmap() {
		return fmt.Errorf("%w: X11 pixmap changed", ErrReopen)
	}
	if r := C.grab_gl(e.ctx, e.hw, cpu); r != 0 {
		d.Disable()
		return fmt.Errorf("%w: GLX/CUDA capture failed (%d)", ErrReopen, r)
	}
	return e.submit(e.hw, ptsMs, keyframe)
}
