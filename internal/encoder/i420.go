package encoder

/*
#cgo CFLAGS: -O3
#include <stdint.h>
#include "yuv10.h"
#include <stddef.h>
#include <stdlib.h>

// Full-resolution BT.709 chroma. Keep XR30 precision until the final rounding.
static void i444_rect(int ten, int packed, const uint8_t *src, int stride, int x, int y, int w, int h,
        uint8_t *yp, uint8_t *up, uint8_t *vp, int pitch) {
    for (int j = y; j < y+h; j++) {
        const uint8_t *s = src + (size_t)j * stride + 4*x;
        size_t row = (size_t)j * pitch;
        for (int i = x; i < x+w; i++, s += 4) {
            if (ten) {
                int b = packed ? xr30(s,0) : s[0], g = packed ? xr30(s,1) : s[1], r = packed ? xr30(s,2) : s[2];
                int l = packed ? 11931*r + 40136*g + 4052*b : 47864*r + 161017*g + 16255*b;
                int u = packed ? -6576*r - 22124*g + 28700*b : -26383*r - 88755*g + 115138*b;
                int v = packed ? 28700*r - 26068*g - 2632*b : 115138*r - 104580*g - 10558*b;
                ((uint16_t *)(yp+row))[i] = 64 + ((l+32768)>>16);
                ((uint16_t *)(up+row))[i] = 512 + ((u+32768)>>16);
                ((uint16_t *)(vp+row))[i] = 512 + ((v+32768)>>16);
            } else {
                int b=s[0], g=s[1], r=s[2];
                yp[row+i] = 16 + ((47*r + 157*g + 16*b + 128)>>8);
                up[row+i] = 128 + ((-26*r - 86*g + 112*b + 128)>>8);
                vp[row+i] = 128 + ((112*r - 102*g - 10*b + 128)>>8);
            }
        }
    }
}

// BT.709 limited range BGRA -> I420; the same math as bgra_to_nv12.
static void i420_rect(const uint8_t *restrict src, int stride, int x, int y, int w, int h,
		uint8_t *restrict yp, int ys, uint8_t *restrict up, uint8_t *restrict vp, int cs) {
	src += (size_t)y * stride + (size_t)x * 4;
	yp += (size_t)y * ys + x;
	up += (size_t)(y / 2) * cs + x / 2;
	vp += (size_t)(y / 2) * cs + x / 2;
	for (int j = 0; j < h; j++) {
		const uint8_t *s = src + (size_t)j * stride;
		uint8_t *d = yp + (size_t)j * ys;
		for (int i = 0; i < w; i++)
			d[i] = (uint8_t)(((47 * s[4 * i + 2] + 157 * s[4 * i + 1] + 16 * s[4 * i] + 128) >> 8) + 16);
	}
	for (int j = 0; j < h; j += 2) {
		const uint8_t *s0 = src + (size_t)j * stride, *s1 = s0 + stride;
		uint8_t *du = up + (size_t)(j / 2) * cs, *dv = vp + (size_t)(j / 2) * cs;
		for (int i = 0; i < w / 2; i++) {
			int b = s0[8 * i] + s0[8 * i + 4] + s1[8 * i] + s1[8 * i + 4];
			int g = s0[8 * i + 1] + s0[8 * i + 5] + s1[8 * i + 1] + s1[8 * i + 5];
			int r = s0[8 * i + 2] + s0[8 * i + 6] + s1[8 * i + 2] + s1[8 * i + 6];
			du[i] = (uint8_t)(((-26 * r - 86 * g + 112 * b + 512) >> 10) + 128);
			dv[i] = (uint8_t)(((112 * r - 102 * g - 10 * b + 512) >> 10) + 128);
		}
	}
}
*/
import "C"

import (
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/kevmo314/urdp/internal/capture"
)

// I420 is a planar 4:2:0 picture for the software encoders that take it
// (libvpx, libaom). It lives in C memory so encoders can reference it
// directly, and persists between frames so only dirty regions need
// converting. Call Free when done.
type I420 struct {
	fullChroma    bool
	tenBit        bool // I010, strides in bytes
	Width, Height int
	Y, U, V       []byte
	YStride       int
	CStride       int
	primed        bool
	mem           unsafe.Pointer
}

// NewI420 allocates a picture; w and h must be even. Strides are padded
// to 64 bytes for aligned SIMD loads in the encoders.
func NewI420(w, h int) *I420 {
	return newPlanar(w, h, false)
}

func newPlanar(w, h int, ten bool) *I420 {
	return newYUV(w, h, ten, false)
}

func newYUV(w, h int, ten, full bool) *I420 {
	width := w
	if ten {
		width *= 2
	}
	ys := (width + 63) &^ 63
	cs := (width/2 + 63) &^ 63
	ySize, cSize := ys*h, cs*h/2
	if full {
		cs, cSize = ys, ySize
	}
	mem := C.calloc(C.size_t(ySize+2*cSize), 1)
	buf := unsafe.Slice((*byte)(mem), ySize+2*cSize)
	return &I420{
		fullChroma: full, tenBit: ten, Width: w, Height: h, YStride: ys, CStride: cs, mem: mem,
		Y: buf[:ySize], U: buf[ySize : ySize+cSize], V: buf[ySize+cSize:],
	}
}

// Free releases the picture's memory.
func (p *I420) Free() {
	if p.mem != nil {
		C.free(p.mem)
		p.mem, p.Y, p.U, p.V = nil, nil, nil, nil
	}
}

// Convert updates the picture from f: just its dirty rectangles when
// possible, otherwise the whole frame split across cores.
func (p *I420) Convert(f *capture.Frame) {
	bounds := image.Rect(0, 0, p.Width, p.Height)
	src := (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(f.Pix)))
	rect := func(r image.Rectangle) {
		if p.fullChroma {
			C.i444_rect(cbool(p.tenBit), cbool(f.XR30), src, C.int(f.Stride), C.int(r.Min.X), C.int(r.Min.Y), C.int(r.Dx()), C.int(r.Dy()),
				(*C.uint8_t)(unsafe.Pointer(&p.Y[0])), (*C.uint8_t)(unsafe.Pointer(&p.U[0])), (*C.uint8_t)(unsafe.Pointer(&p.V[0])), C.int(p.YStride))
			return
		}
		if p.tenBit {
			C.yuv10_rect(cbool(f.XR30), src, C.int(f.Stride), C.int(r.Min.X), C.int(r.Min.Y), C.int(r.Dx()), C.int(r.Dy()),
				(*C.uint8_t)(unsafe.Pointer(&p.Y[0])), C.int(p.YStride),
				(*C.uint8_t)(unsafe.Pointer(&p.U[0])), (*C.uint8_t)(unsafe.Pointer(&p.V[0])), C.int(p.CStride))
			return
		}
		C.i420_rect(src, C.int(f.Stride), C.int(r.Min.X), C.int(r.Min.Y), C.int(r.Dx()), C.int(r.Dy()),
			(*C.uint8_t)(unsafe.Pointer(&p.Y[0])), C.int(p.YStride),
			(*C.uint8_t)(unsafe.Pointer(&p.U[0])), (*C.uint8_t)(unsafe.Pointer(&p.V[0])), C.int(p.CStride))
	}
	if p.primed && f.Dirty != nil {
		area := 0
		for _, r := range f.Dirty {
			area += r.Intersect(bounds).Dx() * r.Intersect(bounds).Dy()
		}
		if area <= p.Width*p.Height/2 {
			for _, r := range f.Dirty {
				// 4:2:0 chroma covers 2x2 blocks, so widen to even coordinates.
				r = image.Rect(r.Min.X&^1, r.Min.Y&^1, (r.Max.X+1)&^1, (r.Max.Y+1)&^1).Intersect(bounds)
				if !r.Empty() {
					rect(r)
				}
			}
			return
		}
	}
	bands := min(4, runtime.NumCPU())
	step := (p.Height/bands + 1) &^ 1
	var wg sync.WaitGroup
	for y := 0; y < p.Height; y += step {
		wg.Add(1)
		go func(r image.Rectangle) {
			defer wg.Done()
			rect(r)
		}(image.Rect(0, y, p.Width, min(y+step, p.Height)))
	}
	wg.Wait()
	p.primed = true
}
