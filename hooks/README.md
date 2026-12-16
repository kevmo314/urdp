# Experimental presentation capture

Use a window source and a hardware encoder on the same GPU as the application.
Desktop capture stays unchanged. Keep the existing capture paths available for
startup, unsupported formats and lost producers. Only enable these integrations
for applications and local accounts you trust. The shared handles expose
uncompressed frames to the receiving process.

## Vulkan on Linux

The layer targets 64-bit Vulkan on Xlib or XCB. It exports a single device-local
buffer to one local URDP pipeline. The capture submission waits on the original
render semaphores and signals a per-image semaphore for presentation. A worker
waits for the copy fence and sends the memory descriptor over a private Unix
socket. While the consumer holds the frame, new presents pass through without
another copy. The encoder imports the buffer through GL_EXT_memory_object_fd
and converts it to NV12 for CUDA and NVENC. No pixel data travels over the socket.

Build the host using the repository's Linux NVENC instructions with the
`libav nvgl` tags. Build the layer with a C++17 compiler, Vulkan loader headers,
Xlib and XCB development headers. From the repository root, in a private
directory owned by the user who launches both processes, run

```sh
dir=$(mktemp -d)
g++ -O2 -std=c++17 -fPIC -shared -fvisibility=hidden -pthread \
    hooks/vulkan/layer.cpp -o "$dir/liburdp-vk.so"
cp hooks/vulkan/urdp.json "$dir/"
export URDP_VK_SOCKET="$dir/game.sock"
VK_ADD_LAYER_PATH="$dir" VK_INSTANCE_LAYERS=VK_LAYER_URDP_capture your-vulkan-app &
./bin/urdp -addr 127.0.0.1:8000 -encoder libav-hevc_nvenc
```

For separate service accounts use a directory owned by the producer, with setgid
and group traverse permission for the URDP account only. The socket mode is 0660.
Use a fresh socket path for each application. Keep layer activation scoped to the
application launcher. The host alone needs URDP_VK_SOCKET. Unset this variable
and restart URDP to switch back to X11. Restart the application without the layer
to remove it entirely.

Select the application's window and check for `Vulkan GPU capture` in the logs.
The surface must match that X window or its direct child, with the same dimensions.
Only single-swapchain presents with wait semaphores, graphics queues, transfer
source support, and 8-bit RGBA/BGRA are supported. Multi-GPU, HDR, Wayland,
protected surfaces and multiple simultaneous producers are outside this trial.

To benchmark a continuously presenting window, disconnect the viewer first.
Set URDP_TEST_VK_WINDOW to the X11 window ID and optionally set
URDP_TEST_HEVC_OUTPUT to a new private file. Run
`go test -count=1 -v -tags 'libav nvgl' ./internal/encoder -run TestVulkanHEVC`.
Repeat without URDP_VK_SOCKET for the X11 encoder baseline. GPU submission can
precede actual render completion. The reported ready timestamp is taken when
the copy fence has been observed by the worker.

## DirectX on Windows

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
