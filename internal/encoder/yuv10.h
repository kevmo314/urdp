#include <stddef.h>
#include <stdint.h>

// Convert directly from full-range BGRA to limited BT.709. Coefficients
// include 876/255 (Y) or 896/255 (C) and 16 fractional bits. Average
// chroma before rounding. I010 stores low bits, P010 stores high bits.
// X11 XR30 samples already span 0..1023. Use the same matrix scaled
// by 876/1023 or 896/1023, without rounding to 8 bits along the way.
static inline int xr30(const uint8_t *s, int channel) {
  return ((s[channel] | (s[channel + 1] << 8)) >> (2 * channel)) & 1023;
}
static inline void yuv10_rect(int packed, const uint8_t *src, int stride, int x,
                              int y, int w, int h, uint8_t *yp, int ys,
                              uint8_t *up, uint8_t *vp, int cs) {
  int shift = vp ? 0 : 6;
  src += (size_t)y * stride + 4 * x;
  for (int j = 0; j < h; j++) {
    const uint8_t *s = src + (size_t)j * stride;
    uint16_t *d = (uint16_t *)(yp + (size_t)(y + j) * ys) + x;
    for (int i = 0; i < w; i++, s += 4) {
      int luma =
          packed ? 11931 * xr30(s, 2) + 40136 * xr30(s, 1) + 4052 * xr30(s, 0)
                 : 47864 * s[2] + 161017 * s[1] + 16255 * s[0];
      d[i] = (64 + ((luma + 32768) >> 16)) << shift;
    }
  }
  for (int j = 0; j < h; j += 2) {
    const uint8_t *s = src + (size_t)j * stride, *t = s + stride;
    size_t row = (size_t)((y + j) / 2) * cs;
    uint16_t *u = (uint16_t *)(up + row) + (vp ? x / 2 : x);
    uint16_t *v = vp ? (uint16_t *)(vp + row) + x / 2 : u + 1;
    for (int i = 0; i < w; i += 2, s += 8, t += 8) {
      int cb, cr;
      if (packed) {
        int b = xr30(s, 0) + xr30(s + 4, 0) + xr30(t, 0) + xr30(t + 4, 0);
        int g = xr30(s, 1) + xr30(s + 4, 1) + xr30(t, 1) + xr30(t + 4, 1);
        int r = xr30(s, 2) + xr30(s + 4, 2) + xr30(t, 2) + xr30(t + 4, 2);
        cb = -6576 * r - 22124 * g + 28700 * b;
        cr = 28700 * r - 26068 * g - 2632 * b;
      } else {
        int b = s[0] + s[4] + t[0] + t[4], g = s[1] + s[5] + t[1] + t[5],
            r = s[2] + s[6] + t[2] + t[6];
        cb = -26383 * r - 88755 * g + 115138 * b;
        cr = 115138 * r - 104580 * g - 10558 * b;
      }
      int k = vp ? i / 2 : i;
      u[k] = (512 + ((cb + 131072) >> 18)) << shift;
      v[k] = (512 + ((cr + 131072) >> 18)) << shift;
    }
  }
}
