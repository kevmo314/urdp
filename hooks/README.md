# Presentation capture

These hooks take frames from an application as it presents them, for a window
source and a hardware encoder on the same GPU. Desktop capture stays unchanged,
and a window goes back to the normal capture path when its frames can't be used.
Only enable them for applications and local accounts you trust: the shared
handles expose uncompressed frames to the receiving process.

## Vulkan on Linux

The layer needs a 64-bit Vulkan application on X11 (Xlib or XCB) and a urdp built
with the `libav nvgl` tags, such as the Linux release, on an NVIDIA GPU. Build it with a C++17
compiler and the Vulkan, Xlib and XCB development headers:

```sh
make vulkan-layer
export URDP_VK_DIR=$(mktemp -d)
VK_ADD_LAYER_PATH="$PWD/bin/vulkan" VK_INSTANCE_LAYERS=VK_LAYER_URDP_capture your-vulkan-app &
./bin/urdp -addr 127.0.0.1:8000
```

Select the application's window and check for `Vulkan GPU capture` in the log.
Scope the layer to the application's launcher. Without the layer variables the
application runs exactly as before.

Each window has its own socket in `$URDP_VK_DIR`, or in `$XDG_RUNTIME_DIR/urdp-vk`
if that is unset, so several windows and applications can be captured. Both
processes need the same directory and the same `DISPLAY`. The directory must be
private to the accounts that run them; sockets have mode 0660. For separate
accounts, create it with the setgid bit and group access for urdp's account.
A socket left by an application that crashed is taken over when its window id is
used again.

**Supported:** 8-bit RGBA and BGRA swapchains, one swapchain per present, and a
surface that fills its X window or a direct child of it.

**Not supported, and captured the normal way instead:** HDR and 10-bit formats,
Wayland surfaces, protected surfaces, device groups, and swapchains whose images
can't be copied from.

The layer copies a frame to one of four exportable buffers after the
application's own rendering, and passes its descriptor over the socket once the
GPU is done with it. If urdp holds or the GPU is still filling all of them,
presents go through without a copy. No pixels travel over the socket. urdp imports the buffer through `GL_EXT_memory_object_fd` and converts it
for NVENC.

`TestVulkanLayer` in `internal/capture` runs a small application with the layer
and checks its frames, two windows at once, a resize and a crash. It works with
Mesa's software driver. To measure a window that presents continuously, set
`URDP_TEST_VK_WINDOW` to its X11 id and `URDP_TEST_VK_LAYER=1`, then run
`go test -count=1 -v -tags 'libav nvgl' ./internal/encoder -run TestVulkanHEVC`.
Leave out `URDP_TEST_VK_LAYER` and the layer for the X11 baseline.
`URDP_TEST_HEVC_OUTPUT` saves the stream to a new file.

## DirectX on Windows (experimental)

Build the Windows host with the normal libav configuration. Start it with
`URDP_DXGI_PRESENT=1` in its environment. Use the matching application window
in the same Windows session. The producer publishes an NT shared texture named
by process and window ID. A keyed mutex arbitrates access. The host copies the
image on its capture device, converting RGBA to BGRA when needed. If no producer
is present it falls back to the regular window capture path.

For an application with ReShade add-on support, build the optional adapter
against the ReShade SDK headers (tested compilation with API 21, revision
dc744a0c73d8a0b98e99e88199b9b341f0830833). Load urdp.addon64 using that
application's add-on manager. ReShade is not bundled. For MinGW on a
case-sensitive filesystem provide a Windows.h forwarding header that includes
`<windows.h>` in the compiler search path.

```sh
x86_64-w64-mingw32-g++ -O2 -std=c++17 -static -shared -I"$RESHADE_INCLUDE" \
    hooks/dxgi/addon.cpp hooks/dxgi/present.cpp -ld3d11 -ldxgi -ldxguid -o urdp.addon64
```

Alternatively, compile present.cpp into a cooperating application. Keep one
zero-initialized UrdpPresent pointer per swapchain. Call urdpBeforePresent on
the rendering thread immediately before Present or Present1, supplying the
D3D12 direct queue or nullptr for D3D11. The D3D12 back buffer must be in
PRESENT state. Always forward the original present, including on capture failure.
Call urdpResetPresent before resizing or destroying the swapchain. Supported
formats are single-sample RGBA8 and BGRA8, including their sRGB variants.

Build the standalone test from the repository root and run it on Windows.
It checks alternating pixel values on separate producer and receiver devices
for D3D11 and D3D12. It does not exercise ReShade or WebRTC.

```sh
x86_64-w64-mingw32-g++ -std=c++17 -O2 -static hooks/dxgi/tests/smoke.cpp \
    hooks/dxgi/present.cpp internal/capture/dxgi_present_windows.cpp \
    -ld3d11 -ld3d12 -ldxgi -ldxguid -ld3dcompiler -o smoke.exe
```
