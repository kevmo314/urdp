#!/usr/bin/env bash
# Static FFmpeg with only the NVENC encoders. CUDA and NVENC are loaded
# from the user's NVIDIA driver at runtime, including on toolkit-free hosts.
set -euo pipefail
prefix=$1
ffmpeg=n8.1.3
headers=n13.0.19.1
mkdir -p "$prefix/src"
cd "$prefix/src"
if [[ ! -d nv-codec-headers-$headers ]]; then
    git clone --depth 1 --branch "$headers" https://github.com/FFmpeg/nv-codec-headers "nv-codec-headers-$headers"
fi
make -C "nv-codec-headers-$headers" PREFIX="$prefix" install
if [[ ! -d ffmpeg-$ffmpeg ]]; then
    git clone --depth 1 --branch "$ffmpeg" https://github.com/FFmpeg/FFmpeg.git "ffmpeg-$ffmpeg"
fi
cd "ffmpeg-$ffmpeg"
if [[ -f ffbuild/config.mak ]]; then make distclean; fi
PKG_CONFIG_LIBDIR="$prefix/lib/pkgconfig" ./configure --prefix="$prefix" \
    --enable-static --disable-shared --enable-pic --disable-everything --disable-autodetect \
    --disable-programs --disable-doc --disable-network --disable-avformat --disable-avfilter \
    --disable-avdevice --disable-swscale --disable-swresample \
    --enable-ffnvcodec --enable-nvenc --enable-encoder=h264_nvenc,hevc_nvenc,av1_nvenc
for codec in H264 HEVC AV1; do
    grep -q "^#define CONFIG_${codec}_NVENC_ENCODER 1$" config_components.h
done
make -j"$(nproc)"
make install
