<h1 align="center">
  <img src="tvos/urdp/Assets.xcassets/App%20Icon%20%26%20Top%20Shelf%20Image.brandassets/Top%20Shelf%20Image%20Wide.imageset/shelf.png" width="580" alt="urdp — remote desktop">
</h1>

<p align="center">
  <strong>Stream a desktop, monitor or window to your browser or Apple TV.</strong>
</p>

<p align="center">
  <a href="https://github.com/kevmo314/urdp/releases">Download</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#playback-benchmark">Benchmark</a> ·
  <a href="tvos/README.md">Apple TV</a> ·
  <a href="#building">Build</a> ·
  <a href="#security">Security</a>
</p>

A single Go binary runs on Windows, Linux or macOS. It serves the web viewer and streams video and system audio over WebRTC. Send mouse, keyboard and gamepad input back to the host, or share your microphone and webcam. USB passthrough is experimental.

## Quick start

Download a [prebuilt binary](https://github.com/kevmo314/urdp/releases) for your host. The `nightly` release tracks `main`.

```sh
./urdp                 # serves http://<host>:8000
./urdp -addr :9000 -fps 60 -bitrate 20000
./urdp -list           # print capturable windows
URDP_PASSWORD=hunter2 ./urdp -hosts desk.example.com   # require a password; allow that hostname
```

## Using the viewer

- `http://host:8000/` lists every source as a `tree`-style listing: the desktop and its monitors, then windows grouped by application, with their icons. Selecting an app window opens a separate viewer with minimal browser controls. The popup closes when the host window closes. Allow pop-ups for the host if needed. Desktop and monitor streams open in place.
- **Fit** shows the complete picture. **1:1** maps each video pixel to a physical display pixel. **Zoom** lets you scale the picture locally and scroll. At 100%, each video pixel occupies one browser CSS pixel, including on Retina displays.
- For an app window, **Resize to client** adjusts the actual host window for all viewers. It defaults to logical browser dimensions. Raise the percentage for larger controls or select **Device pixels** for full physical resolution. Apps can enforce their own size limits. Leaving Resize stops resizing and keeps the last host size.
- Installed desktop apps can use the title-bar area in browsers that support Window Controls Overlay. Drag the top-center handle to move the viewer. The system buttons remain available.
- Open **Stream** on the top toolbar for display, playback, devices, clipboard and statistics. Click the video to dismiss the panel.
- **Record** saves the incoming video and host audio to an MP4 on this device. Recording starts at a keyframe. Click the red **Stop** timer to download the file before leaving the page. A reconnect or source change ends the clip. The browser keeps the file locally until download, so available storage limits clip length. No screen capture permission, re-encoding or upload is involved. Use HTTPS or localhost with a browser that supports WebRTC encoded transforms. For playback use a player that supports the negotiated video codec and Opus, such as VLC.
- Select **Collapse** to turn off automatic toolbar display. Click **☰** to reopen the controls or drag it to another corner. **Restore hover** switches back to the top-edge trigger. Touch devices always use the draggable menu.
- The desktop stream (the `desktop/` entry) covers all monitors stitched together. `/display1`, `/display2`, … stream one monitor each.
- `http://host:8000/<window-id>` (e.g. `/0x1a00007`) streams one window, and input is mapped into that window.
- Windows 11 24H2 and later can capture overlapping menus and tool windows with the selected app through Windows.Graphics.Capture. Windows clips them to the captured area. An overlapping popup can appear in the stream even if it is a separate window.
- The page uses these JSON APIs: `/api/displays`, `/api/windows` and `/api/windows/<id>/icon`.
- In **Stream**, the **Microphone** and **Camera** buttons share your microphone and camera with the host. Press a gamepad button with the viewer focused to start automatic forwarding. The **Gamepad** button shows the browser’s gamepad status.
- **Copy** transfers selected text from the remote app to this device. **Paste** inserts local text into the remote app and replaces the host clipboard. Use Ctrl+C/V or Command+C/V on a Mac. Clipboard access requires HTTPS or localhost and browser permission. Transfers are on demand, plain text only, up to 32 KiB subject to the encoded message limit. Linux hosts require `xclip`.
- On a phone, open the HTTPS site and use **Share → Add to Home Screen** on iOS or **Install app** in the Android browser menu. The app opens the source list and requires a connection to the host.
- Choose **Input only** on the source list or stream toolbar, or open `/controller` over HTTPS. Pair a mouse, keyboard or gamepad with this device and watch on Apple TV. Select an active stream and click the pad to forward keys and mouse input. Press Escape or leave the pad to release control. On touchscreens, drag to move and tap to click. Gamepads work independently, even before a stream opens. Keep the page visible. Hiding it disconnects input and returning reconnects it. This device receives no audio or video and does not affect the encoder bitrate.
- Tap **☰** for stream controls. **Trackpad** starts enabled on touch devices. Drag anywhere to move the pointer, lift, then tap anywhere to click. Turn Trackpad off to tap targets directly.
- **⌨** opens the device keyboard on touch devices. **Auto keyboard** tries to open it on a trackpad tap over a text cursor or when Windows reports a caret after a tap. Browser restrictions or apps with custom text controls can prevent this. Windows accepts Unicode text. Other hosts use US keyboard mappings.
- Open **⌨** on desktop or **Keys** on mobile in the stream toolbar to type with a mouse or touchscreen. Tap one or more modifiers, then a key to send a shortcut. Tap a modifier again to release it. The keyboard shows Win, Super, or Command and Option based on the host OS. The labels assume US QWERTY and the host applies its active layout.
- Add `?probe` when viewing the same machine's desktop to measure capture→display latency in the browser (see below).

## Find a host on Apple TV

Open **Add Server → Nearby Servers** to pick a computer on the same LAN.
urdp announces its name and HTTP port via Bonjour (`_urdp._tcp`) by default on
multicast interfaces with a private address matching the listener. Use
`-advertise=false` to opt out. Shared Wi-Fi and virtual networks can qualify too.
Only run on trusted networks, since anyone who can reach a passwordless host
can control it. Verify the address before entering a password. Save checks and
stores the numeric address, so add it again if DHCP changes it.

## AI agents (MCP)

urdp serves an [MCP](https://modelcontextprotocol.io) endpoint at `/mcp`, so an agent can see and drive the host. Turn it off with `-mcp=false`.

```
claude mcp add --transport http urdp http://host:8000/mcp
# with -password set:
claude mcp add --transport http urdp http://host:8000/mcp --header "Authorization: Basic $(printf x:PASSWORD | base64)"
```

| Tool | What it does |
|---|---|
| `list_sources` | monitors and windows (ids, titles, apps, sizes) |
| `screenshot` | the desktop, one monitor (`display1`) or a window (`0x…`); PNG or JPEG, downscaled to 1280px wide by default |
| `click`, `move`, `drag`, `scroll` | pointer actions at `(x, y)` in the most recent screenshot's pixels for that source |
| `type_text` | types ASCII text (US layout) |
| `key` | a key or combination: `Enter`, `ctrl+c`, `alt+F4`, `cmd+space` |
| `focus_window` | raises and focuses a window |

## How it works

| Stage | Linux (X11) | Windows | macOS |
|---|---|---|---|
| Desktop capture | XShm on the root window (cropped per monitor via XRandR) | DXGI Desktop Duplication per output, stitched, dirty rects only | ScreenCaptureKit per display, stitched |
| Window capture | XComposite-redirected window + XShm | Windows.Graphics.Capture (PrintWindow fallback) | ScreenCaptureKit window filter |
| Change detection | XDamage | DXGI / WGC frame events | SCFrameStatus |
| Video encode | libx264; libvpx (VP8/VP9), libaom (AV1); VA-API (H.264/HEVC), NVENC (H.264/HEVC/AV1) | AMD AMF (H.264/HEVC/AV1) from GPU textures via a minimal static FFmpeg; libx264 fallback (static) | VideoToolbox H.264/HEVC; libx264 fallback (static) |
| Audio | PulseAudio/PipeWire monitor → Opus | WASAPI loopback → Opus | ScreenCaptureKit audio → Opus |
| Cursor shape | XFixes events | GetCursorInfo at 60 Hz | NSCursor.currentSystemCursor at 60 Hz |
| Input | XTest | `SendInput` (scancodes) | CGEvent |
| Viewer mic | PulseAudio virtual source | VB-Audio Virtual Cable | built-in CoreAudio driver |
| Viewer camera | PipeWire camera node (v4l2loopback fallback) | urdp Camera (Windows 11, opt-in install; OBS Virtual Camera fallback) | — |
| Viewer gamepad | uinput (Xbox 360) | ViGEmBus (Xbox 360) | — |
| USB passthrough | vhci-hcd | bundled usbip-win2 | — |

WebRTC viewers of the same source share a capture and encoder when their codec and bit depth match. Audio is captured once and shared by all viewers.

### Color and bit depth

URDP keeps the configured codec order (H.264 first by default). Within the selected codec it tries 10-bit SDR when the viewer explicitly supports it. The host tests a keyframe at the actual capture size before answering. If that fails, it tries an offered 8-bit format. Check `stats.BitDepth` in `/api/stats` for the stream depth.

- For WebRTC, try `?codec=h265` with a Main 10 offer or `?codec=vp9` with profile 2. VP9 requires a high-bit-depth libvpx build on Linux.
- For WebCodecs over HTTPS or localhost, try `?transport=dc&codec=av1`. This path probes 10-bit AV1, HEVC and VP9 separately. An ordinary WebRTC AV1 profile 0 offer alone leaves the stream at 8 bits.
- For full-resolution color on text and thin edges, use `?transport=dc&codec=av1&chroma=444` on HTTPS or localhost. Linux software AV1 uses High profile at 10 or 8 bits when supported. Otherwise the viewer can negotiate ordinary 4:2:0. Check `stats.FullChroma` in `/api/stats`. This can increase CPU and bandwidth use.
- Software AV1 uses libaom on Linux. Hardware 10-bit encoding uses libav with P010 input or HEVC Main 10 on macOS VideoToolbox. With NVENC on Linux, 24-bit X11 and Vulkan layer frames are converted to P010 on the GPU. The other paths use CPU conversion and upload, which can increase latency compared with 8-bit GPU capture.

The 10-bit path converts RGB directly to limited-range BT.709 4:2:0 without dithering. On 30-bit X11 displays it reads native XR30. Windows and macOS still capture 8-bit RGB. ScreenCaptureKit requests sRGB, and encoders with transfer signaling carry that information. Unknown desktop profiles retain the BT.709 default. This does not provide HDR tone mapping or arbitrary ICC profile conversion. Compression and the receiving display can still introduce banding.

### Latency choices

- **Event-driven capture.** Native capture follows desktop updates. The encoder pulls the newest picture when it and the network are ready. Under load, stale updates are skipped before encoding so video references stay intact. RTP writes run inline, so the slowest viewer can hold up a shared stream. Data channels resume on feedback or buffer drain. The `-fps` flag sets the nominal encoder rate and polling fallback rate. It does not cap event-driven capture.
- **x264 `ultrafast` + `zerolatency`.** No B-frames, no lookahead, sliced threads, one frame in and one frame out. The profile is constrained baseline, so browsers can always hardware-decode it. A VBV cap bounds burst sizes: 100ms of data normally, and about 2.5 frames' worth while a viewer's path is congested (fresh feedback shows queueing or loss, or congestion control holds the encoder below 90% of its limit) and for 10 seconds after. That trades some sharpness right after a scene change for less delay. Only x264 does this: libvpx and libaom ignore the buffer size when a scene changes, and hardware encoders keep whatever buffer they opened with. `BufferMs` in `/api/stats` shows the current size where it can change. IDR frames are sent on PLI/FIR and when a viewer joins, plus every `-keyint` seconds.
- **Send while encoding (x264).** Each slice is sent as soon as it and the slices above it are done, while the rest of the frame is still encoding. x264 encodes slices in parallel, so this mostly matters when a large frame takes time to cross the link: in a benchmark with 107 KB frames and a modelled 50–200 Mbps link, the last packet arrived about 1ms sooner at the median. The packets are the same as for whole frames. A frame that follows a small one is encoded in one go unless a viewer asked for a keyframe, since waking a second thread for another small frame would cost more than it saves.
- **Other codecs (Linux).** `?codec=av1`, `vp9`, `vp8` or `h265` picks the viewer's codec. For software encoding, VP8/VP9 use libvpx and AV1 uses libaom, all in realtime mode: no lag frames, no frame dropping, CBR with a 100ms buffer, and keyframes only on request or every `-keyint` seconds, so each frame comes out of the encoder as it goes in. On a Ryzen 9 3900X, a 1080p frame where everything changes takes about 4ms with x264, 6ms with VP8, 7–8ms with VP9 and 10ms with AV1. SVT-AV1 2.3 in its low-delay mode took 21ms per frame, so libaom is used. A changing desktop is cheaper than that.
- **Fast BGRA→I420.** The conversion is vectorized and split across cores: about 0.6ms for a 1080p frame.
- **Congestion control.** Per viewer, Google Congestion Control (GCC) estimates bandwidth from transport-wide-cc feedback, and the x264 VBV cap is reconfigured on the fly. When several viewers share a source, the slowest one sets the cap. Each viewer's video leaves at 2.5× its bitrate cap instead of in one burst per frame, so a large frame doesn't overflow a short router queue. The price is that large frames arrive a little later on a fast link: at the default 20 Mbit/s, a 100 KB frame takes 16ms to leave. Audio, retransmissions and FlexFEC repair packets aren't paced. GCC can't distinguish an idle screen from a slow link, because its estimate never exceeds 1.5× what was received. So the cap follows GCC only while the stream is actually using the bandwidth or GCC sees congestion. In a test with a 4 Mbit/s link and a busy terminal, this cut latency from about 210ms to about 70ms.
- **Experimental congestion control.** Choose GCC + Loss V2 in the web viewer or append `?cc=loss-v2` to a source URL. This reconnects using the [Pion BWE fork](https://github.com/kevmo314/bwe) with its GCC delay controller and LossBasedBweV2 packet model. Check `lossReady`, `averageLoss`, `inherentLoss` and `lossState` in `/api/stats`. Select GCC to return to the default Pion interceptor controller. Neither mode sends synthetic probes. Default GCC checks its estimate against half-second windows of acknowledged video delivery. A short feedback stall can hold the cap, sustained queueing or loss lowers it, and clean delivery lets the encoder recover gradually. The per-viewer stats include `mediaDeliveryBps`, `mediaLoss`, and `minQueueMs` (estimated forward queuing above the recent baseline).
- **Video repair.** H.264, H.265, AV1, VP9 and VP8 can negotiate FlexFEC-03 and RTX independently. FlexFEC sends XOR parity at frame boundaries or every 48 packets, whichever comes first. The amount is chosen for each frame from the loss, round-trip time and bitrate cap: repair packets have to save more waiting than half the time they take to send. A nearby viewer on a clean link gets almost none, because a retransmission is about as quick; a distant or lossy one gets up to 50%, and more for frames of a few packets. Packets lost while a queue stands count as congestion instead: repair is then held to 10%, at least one packet per group. If the congestion lasts long enough to lower the bitrate or show up in the half-second delivery windows, repair also stays at least that for 10 seconds after it. NACK requests use a separate RTX stream when offered, otherwise the original stream. Check each viewer's `rtxNegotiated`, `flexFecNegotiated`, `rtxPacketsSent` and `flexFecPacketsSent` in `/api/stats`. Receiver support varies. Sent counters alone cannot tell you how many lost packets the browser recovered.
- **Video outside WebRTC (experimental).** `?transport=dc` sends video over an unreliable data channel with our own error correction and decodes it with WebCodecs. After a loss the host predicts the next VP9 frame from one the viewer has, instead of sending a keyframe. Needs a Chromium browser on `localhost` or HTTPS; anything else falls back to WebRTC. Recording and the playback buffer need WebRTC. See [docs/webcodecs.md](docs/webcodecs.md).
- **Zero playout delay.** The server stamps every video packet with the `playout-delay` RTP header extension (min=max=0), and the client sets `jitterBufferTarget = 0`. Chrome then renders each frame as soon as it's decoded.
- **Resolution scaling.** When the bitrate congestion control allows falls below about 0.02 bits per pixel at 30 fps (≈3 Mbps for 3440×1440), the stream drops to half size in each dimension (1/4 of the pixels), and again to 1/16, after 2 seconds. It grows back one step once the larger size would get 0.05 bpp for 10 seconds, since each switch costs a keyframe. The viewer scales the picture up, and input stays mapped to the full screen. On Windows, GPU frames are scaled through the capture texture's mip chain; elsewhere (and for CPU frames) a box filter takes about 3ms for 3440×1440.
- **Playback buffer (optional).** Over a jittery network (e.g. a long intercontinental path), frames arrive in clumps, and rendering each one immediately makes video stutter. The viewer's buffer picker (Live, 50–750ms, or `?smooth=<ms>`) leaves the playout-delay extension out of the offer and sets `jitterBufferTarget` on both tracks instead, so playback is even and audio stays roughly in step, at that much extra latency. Sizes change in place; switching to or from Live reconnects. `/api/stats` shows each viewer's frame-interval spread to judge it.
- **Opus.** 10ms frames in `RESTRICTED_LOWDELAY` mode.
- **Input channels.** The web viewer requests high WebRTC priority for gamepads and keyboard input. Gamepad button transitions and unplug events travel on both a reliable ordered channel and the fast unordered channel. Sequence numbers prevent stale updates from overriding newer input. Stick positions are coalesced during congestion and held state refreshes every 50 ms. Mouse moves use an unordered, no-retransmit data channel: a lost position is simply replaced by the next one. Mouse buttons (with their own coordinates), keys, wheel, text, clipboard and resize requests form one ordered stream on another unordered, no-retransmit channel. Unacknowledged events are sent again after 8–25 ms, depending on the round-trip time, so a lost packet costs milliseconds rather than an SCTP retransmission timeout. Bulk typing has at most about 9 KB outstanding, and all but its oldest packet repeat only once an acknowledgement is late. The host applies each event once, in order, and never skips one. After an interruption or ICE restart, the host has released everything held, so both sides drop what hasn't been applied and start afresh. Keys still down then have to be pressed again. If it makes no progress for 10 seconds, or either channel closes, the host drops what it hasn't applied and releases everything held, and the viewer reconnects. Only replies and pasted text use the reliable channel. An older viewer or host uses it for all input. Keys are sent as physical key codes (`KeyboardEvent.code`).
- **Local cursor.** The cursor is not captured. The browser's own pointer is the cursor, so it never lags. Host shape changes travel over the reliable input channel as CSS names or PNG images with hotspots; each viewer caches shapes by ID. PNGs retain host-pixel sizing, capped at 128 pixels. Windows reports cursor visibility; macOS visibility is best effort. X11 recognizes transparent cursor shapes as hidden, but XFixes does not expose visibility changes made with `XFixesHideCursor`.

### Playback benchmark

When the network paused delivery for 55 ms twice a second, the 60 Hz recorder saw **58.96 fps with a 250 ms buffer** and **54.22 fps in Live mode**. Chrome held frames for about 221 ms on average, up from 5 ms in Live mode. Keep Live for responsive input, or try `?smooth=250` for smoother motion on a jittery connection.

![WebRTC at 1440p with Live, 250 ms and 500 ms playback. Mild jitter measured 54.00, 59.13 and 59.13 fps. Repeated stalls measured 54.22, 58.96 and 54.04 fps.](docs/playback.svg)

The bars count distinct frames in a 60 Hz recording. A second probe read the same on-screen frame IDs every millisecond. With repeated stalls and a 500 ms buffer, that probe saw 59.57 fps while the recording showed 54.04 fps. Two independent 60 Hz clocks can miss updates when a frame appears just after one sample and disappears just before the next. The larger buffer also raised the average wait to 472 ms.

<details>
<summary>Test setup and limitations</summary>

We ran the four-stage [rd-bench workload](https://github.com/LewisOrton/remote-desktop-benchmark/tree/b6200eeb2aa10ffc5d8b37a529b6a8e7a0971fdd) on [urdp 7f8ee81](https://github.com/kevmo314/urdp/commit/7f8ee8142114fa8aa9d913237a1cbe6f18842467) with one 23-second recording per setting. A Windows host captured Chrome with Windows Graphics Capture and encoded H.264 using AMD AMF at a 20 Mbps cap. Chrome on Linux displayed the 2560 × 1440 workload in Xvfb. The recorder downsampled to 1280 × 720 before analysis. All 1,380 barcodes decoded in each run.

A local relay simulated a long-distance link. Each way, the delay in milliseconds was `115 + 3 sin(14t) + 9 max(0, sin(4t))^10`, where `t` is elapsed time in seconds. The stall test also held downstream packets for the first 55 ms of every 500 ms. We injected no packet loss. These measurements cover browser playback on this setup. Hardware, network conditions and recorder timing can change the results.

</details>

### Measuring latency

Open `http://localhost:8000/?probe` on the machine being streamed, with the browser window visible on the captured screen. The page paints a binary timestamp in its corner and finds it again in the decoded video. The HUD then shows p50/p90 of how old each decoded frame is.

That number also includes the probe page's own rendering inside the browser on the host, which is usually a frame or two. To leave that out, run `scripts/xstamp.c` on the host, which draws the timestamp natively at the top-left of the screen, and open `/?probe=native`.

The default probe covers the sender page's paint, capture, encode, network, decode, and the receiving page's next frame callback. On a 1080p Xvfb display, the total is about 50ms p50. Of that, only about 8–10ms is server-side capture and encode. The rest is the browser's own paint and present pipeline, counted on both ends.

## Building

### Linux

```
sudo apt install pkg-config libx11-dev libxfixes-dev libxext-dev libxtst-dev libxcomposite-dev libxdamage-dev libxrandr-dev \
  libx264-dev libopus-dev libpulse-dev libpipewire-0.3-dev libvpx-dev libaom-dev libva-dev
make            # bin/urdp
make test
```

Run it inside an X11 session, with `DISPLAY` set. Wayland sessions are not supported yet. Under XWayland only X11 windows are visible.

`make linux-release` also needs Git and NASM. It links x264, Opus, libvpx, libaom and a minimal FFmpeg statically. libva and the NVIDIA driver libraries load at runtime.

#### NVIDIA hardware encoding

Linux release binaries include NVENC. For the negotiated codec, URDP tries hardware encoders first, then software if available. The log shows which encoder opened. Use `-encoder` only to override automatic selection.

```
./urdp -addr 127.0.0.1:8000
```

HEVC and AV1 use `libav-hevc_nvenc` and `libav-av1_nvenc` on supported GPUs. On an NVIDIA Xorg display, frames also stay on the GPU from capture to encoding; see [GPU capture on Xorg](#gpu-capture-on-xorg).

For a development build, install `libavcodec-dev` and `libavutil-dev` from a distribution that enables NVENC and run `go build -tags libav .`. To test H.264 encoding on the GPU, run `URDP_TEST_NVENC=1 go test -count=1 -tags libav -run TestLinuxNVENC ./internal/encoder`.

#### Hardware encoding (VA-API)

H.264 and HEVC can be encoded on the GPU through VA-API (`vaapi-h264`, `vaapi-hevc`). If the device, driver or profile is missing, URDP tries the next available encoder for the codec. The low-power (fixed-function) entrypoint is used when the driver has one. Frames are IDR and P only, with CBR and a 100ms HRD buffer (or VBR or CQP when that's all the driver offers). urdp writes the parameter sets and slice headers itself, as FFmpeg does.

- urdp needs read/write access to `/dev/dri/renderD128`, which the `render` group normally gives (`sudo usermod -aG render $USER`), and a VA driver such as `intel-media-va-driver` or `mesa-va-drivers`. `vainfo` lists what the driver can encode. Set `URDP_VAAPI_DEVICE` to use a different render node.
- H.264 encoding has been tested on AMD Raphael with Mesa radeonsi. Under WSL2 with kernel 6.18, Mesa's d3d12 VA driver can't initialize, because libdrm doesn't recognize the new `faux` bus that `/dev/dri` sits on.

#### Hosts without a monitor

`-screen` starts an X server, points urdp at it and stops it when urdp exits. Start applications with the `DISPLAY` it logs.

If a graphics driver or codec library crashes urdp on Linux, it logs the crash and starts again. Applications on the `-screen` display keep running, and viewers can reconnect.

```
./urdp -addr 127.0.0.1:8000 -screen 1920x1080
```

If an NVIDIA GPU and its X driver (`nvidia_drv.so`) are present, this is a headless NVIDIA Xorg, which is the one to use for games and other GPU applications. Otherwise it is Xvfb. On Xvfb the NVIDIA driver reads every presented frame back, and `vkQueuePresentKHR` blocks until the frame has finished rendering. The log says which one started and why.

- Install `xserver-xorg-core` (and `xvfb` for the fallback). NVIDIA's container toolkit provides the X driver in containers with the `graphics` and `display` capabilities.
- Xorg usually needs root. In a container without virtual terminals, urdp links `/dev/tty7` to `/dev/ptmx` so that Xorg has one to open.
- No window manager is started. Some games need one, such as `openbox`, to take the focus.
- With several NVIDIA GPUs the first one with a device node (`/dev/nvidia0`, …) is used, so a container streams the GPU it was given.

#### GPU capture on Xorg

Xorg updates drive capture. When the captured drawable reports a Present completion, urdp uses its presentation time for RTP. XDamage covers other updates, including child windows whose Present events are unavailable on the root. With `libxpresent-dev` installed, the `xpresent` build tag also enables presentation timing without GPU capture.

Unscaled desktop, monitor and window frames stay on the GPU after the first CPU frame. Use a local Xorg display at depth 24, with the display and encoder on the same GPU. The server logs `GPU frames` when the path is active. Scaled streams and unsupported configurations use the existing CPU capture path.

- **NVIDIA** is part of the Linux release binaries. It uses GLX texture binding, an OpenGL 4.3 compute shader and CUDA interop. For a development build, install the libav build dependencies, `libxpresent-dev`, OpenGL development headers and NVIDIA's nv-codec-headers (`ffnvcodec.pc`). The FFmpeg build needs CUDA hardware contexts and NVENC.
  ```sh
  go build -tags libav,nvgl -o bin/urdp .
  bin/urdp -addr 127.0.0.1:8000
  ```
  To overlap transmission with encoding, try `-encoder nvenc-slices` on NVIDIA hardware with H.264 subframe readback. This experimental backend polls the driver and sends complete slices with a single RTP timestamp per frame. Polling can cost CPU time, and sliced encoding may exceed the requested bitrate. If initialization fails, URDP tries `libav-h264_nvenc`.
- **Vulkan applications** can hand their frames to urdp directly, without going through the X server. This uses an optional layer loaded into the application; see [hooks/README.md](hooks/README.md).
- **VA-API** (experimental) needs a build tag and `libxpresent-dev`. It imports a single-plane Xorg pixmap through DRI3 1.2 and DMA-BUF, then uses the driver's video processor for NV12 conversion. This requires `libxcb-dri3-dev`, DRM PRIME 2 import and VA video processing support. Tested on AMD Raphael. Intel and discrete Radeon hardware remain unverified.
  ```sh
  go build -tags vadri3 -o bin/urdp .
  bin/urdp -addr 127.0.0.1:8000
  ```

Combine the tags with `-tags libav,nvgl,vadri3` to build both paths. To check the initial frame, GPU handoff and return to CPU capture on a test display, run `URDP_TEST_X11_GPU=vaapi-h264 go test -count=1 -tags vadri3 -run TestX11GPU ./internal/encoder`. Set `URDP_TEST_X11_SOURCE` to a display such as `display1` or a window ID to test that source. For NVIDIA substitute `libav-h264_nvenc` and `-tags libav,nvgl`.

**Only on a disposable Xorg display**, `URDP_TEST_PRESENT=libav-h264_nvenc go test -v -count=1 -tags libav,nvgl -run TestX11PresentPacing ./internal/encoder` draws moving bars over the root desktop. It measures presentation to encoded packet latency with 60 Hz and 120 Hz producers.

#### Viewer devices

The viewer's microphone, webcam and gamepads can appear on the host as virtual devices. Each device needs some host setup:

- **Microphone.** Needs PulseAudio or PipeWire's pulse server. While a viewer shares their mic, urdp loads a null sink and a remapped source. Apps then list it as an input called "urdp Microphone". The modules are unloaded when the last viewer stops.
- **Camera.** If PipeWire is running (the default on current Ubuntu, Fedora and most desktops), urdp publishes a PipeWire camera node, "urdp Camera" (`node.name` `urdp-camera`, `media.class` `Video/Source`, `media.role` `Camera`). No kernel module or root is needed. It offers I420, NV12 and YUY2 at the viewer's frame size and renegotiates when that size changes. Apps that use PipeWire cameras see it: Chrome and Firefox (through the camera portal; in Chrome, enable `chrome://flags/#enable-webrtc-pipewire-camera`), OBS's "Video Capture Device (PipeWire)" source, GStreamer's `pipewiresrc`, and Snapshot/Cheese. You can check it with `pw-cli ls Node`.

  Apps that only speak V4L2 can't see PipeWire cameras. That includes older Zoom and Skype builds, ffmpeg `-f v4l2`, and many Electron apps. For those, install v4l2loopback (an out-of-tree kernel module) instead: `sudo apt install v4l2loopback-dkms`, then `sudo modprobe v4l2loopback exclusive_caps=1 card_label="urdp Camera"`. To load it at boot, put `v4l2loopback` in `/etc/modules-load.d/` and the options in `/etc/modprobe.d/`. urdp uses it when PipeWire isn't reachable, or always with `URDP_CAMERA=v4l2` (`URDP_CAMERA=pipewire` forces PipeWire). It picks the device labelled "urdp Camera", or else any loopback device. Your user needs write access to it, which the `video` group normally gives.
- **Gamepad.** Each pad becomes a virtual Xbox 360 controller through `/dev/uinput`, which is root-only by default. Rumble requires read and write access to this device. Write-only access still supports input. To allow access, add a udev rule and join the `input` group, then log in again:

  ```
  echo 'KERNEL=="uinput", MODE="0660", GROUP="input"' | sudo tee /etc/udev/rules.d/60-urdp-uinput.rules
  sudo udevadm control --reload && sudo udevadm trigger /dev/uinput
  sudo usermod -aG input $USER
  ```

#### Gamepads without a virtual device

Containers and other hosts without `/dev/uinput` can pass gamepads straight to a program that reads them itself. Set `URDP_GAMEPAD_UDP` to the loopback address the program listens on, for example `URDP_GAMEPAD_UDP=127.0.0.1:47800`. This works on every platform. It replaces the virtual controllers while set, and nothing changes without it.

urdp sends one 20-byte datagram per change, and repeats the last one every 250ms. Integers are little endian.

| Offset | Size | Field |
|---|---|---|
| 0 | 4 | `UPAD` |
| 4 | 1 | slot, 0 to 3 |
| 5 | 1 | 1 while connected, 0 once unplugged |
| 6 | 2 | zero |
| 8 | 12 | `XINPUT_GAMEPAD`: buttons (u16), left and right trigger (u8), left X, left Y, right X, right Y (i16, up is positive) |

When a viewer unplugs a pad or leaves, urdp sends a single datagram with the connected byte at 0. Treat a slot as unplugged as well when nothing has arrived for two seconds, in case urdp was killed.

To rumble, answer the sender's address with 12 bytes: `UPAD`, the slot, three zero bytes, then the strong and weak motor speeds (u16). Speeds hold until the next answer. The datagrams carry no authentication, so only loopback addresses are accepted.

### Host settings

Open **Settings → Active streams** to see video connections, including viewers waiting for the encoder. Select **End stream** and confirm to disconnect one viewer. Other viewers and the host application keep running. Anyone with access to the host UI can use this control. The same operations are available through `GET /api/streams` and `DELETE /api/streams/{id}`. Input-only connections are excluded.

Open **Settings** in the web UI (or `/settings`) to save frame rate, maximum
video bitrate, audio bitrate, and encoder defaults. Streaming defaults take
effect after restarting urdp. Explicit `-fps`, `-bitrate`, `-audio`, and
`-encoder` flags override saved values; the page lists any active overrides.
Settings use the same access policy as the rest of the UI, with no separate
admin login. The existing host and cross-site request checks still apply.

The settings file is `%AppData%\urdp\settings.json` on Windows and
`$XDG_CONFIG_HOME/urdp/settings.json` (normally `~/.config/urdp/settings.json`)
on Linux. Use `-config /absolute/path/settings.json` to choose another file.

On Windows, **Start on system startup** installs an automatic Windows service
running as LocalSystem. It starts urdp in the physical console session at boot,
before anyone signs in, and restarts the server if it exits or the console
session changes. Changing the setting requires administrator approval (a UAC
prompt on the host). Enabling takes effect on the next boot, avoiding a second
server competing with the current process for the same port. Disabling prevents
future automatic starts; the current server continues running.

The service preserves the executable location, explicit server arguments and
absolute settings path, including a password supplied through `URDP_PASSWORD`
(recorded as a service argument). Keep the executable and settings file at those
locations.
It replaces the old current-user sign-in registration when enabled; if you used
that version, enable the setting again to migrate. The setting is machine-wide.
Service diagnostics are written to `%ProgramData%\urdp\startup.log`.
Because the service's server runs as SYSTEM, it follows the input desktop: UAC
prompts, the lock screen and Ctrl+Alt+Del's secure desktop are streamed and
take keyboard and mouse input. A server started normally (even "as
administrator") can't reach them: Windows keeps other processes off the secure
desktop and drops their injected input into elevated prompts. Automatic startup
on other platforms is not yet supported.

### Windows

Cross-compile from Linux or WSL with mingw-w64. The result is a single `urdp.exe` with statically linked codecs and an embedded camera DLL:

```
sudo apt install gcc-mingw-w64-x86-64 g++-mingw-w64-x86-64 nasm pkg-config
make windows    # builds codecs and camera source, then bin/urdp.exe
```

#### Hardware encoding (Windows)

`make windows` builds a minimal static FFmpeg 9.1 (only libavcodec/libavutil with the AMF, NVENC and Media Foundation encoders and D3D11 frames; about 10 MB) and links it in. The vendor runtimes are loaded only when an encoder opens, so `urdp.exe` still starts on machines without them.

- **Frame delivery.** Windows Graphics Capture signals new window frames and requests a zero minimum update interval on supported systems. A single-monitor desktop waits directly on Desktop Duplication. Desktop Duplication has no shared wait handle across outputs, so multi-monitor composition still polls. GDI and X11 without XDamage also require polling.
- **Bitrate changes.** The Windows build applies `scripts/ffmpeg-amf-reconf.patch` to FFmpeg 9.1. It adds runtime CBR updates for AMD H.264, HEVC and AV1 through `avcodec_encode_reconfigure`. The patch also guards a missing target object during FFmpeg’s option validation dry run. URDP updates the target, peak and 100 ms VBV together. Verify on AMD hardware with `TestAMFBitrate` and `URDP_TEST_ENCODER` set to `h264_amf`, `hevc_amf` or `av1_amf`.
- **Zero-copy.** Desktop Duplication frames stay on the GPU: monitors on the same adapter share one D3D11 device, dirty rectangles are copied texture-to-texture (also when stitching monitors), and the encoder gets the BGRA texture with one GPU copy into FFmpeg's frame pool; AMF converts it to BT.709 YUV itself. Rotated monitors and the GDI fallback still produce CPU frames, which are uploaded. On an RX 7900 XTX this halves encode time (3440×1440 H.264: 3.6ms vs 7.7ms from CPU memory; 4880×2560 HEVC: 7.6ms vs 18.4ms) and skips the CPU readback of changed frames.
- **No added latency.** Each encoder is forced into its low-latency mode (no B-frames, no lookahead, one frame in flight, forced IDR on request) and must return each frame's packet before the next frame is submitted; one that holds frames back is refused. One hardware session runs at a time.
- **AMD AMF** (`libav-h264_amf`, `libav-hevc_amf`, `libav-av1_amf`) is tested and used automatically. H.264 tops out at 4096 pixels wide, so a wider desktop falls back to x264 (use H.265). RDNA3's AV1 encoder pads widths to a multiple of 64, which WebRTC can't crop, so it is refused at those sizes.
- **NVENC and Media Foundation** (`libav-h264_nvenc`, `libav-hevc_nvenc`, `libav-av1_nvenc`, `libav-h264_mf`, `libav-hevc_mf`) participate in automatic selection. Windows hardware testing is still pending.

`go test -tags libav ./internal/encoder -run TestLibavD3D11` with `URDP_TEST_ENCODER=h264_amf` (and `WSLENV=URDP_TEST_ENCODER` when running from WSL) encodes a texture through the GPU path and the CPU path; `URDP_TEST_DUMP` saves the streams for checking colors with a decoder. `-run TestLibavD3D11Moving` encodes content that changes on every row and every frame (`URDP_TEST_SIZE=3440x1440` to pick a size); check the dumps with `scripts/check-moving.py <dump> h264 <WxH>`. FFmpeg's default D3D11 texture array is avoided: AMF reads BGRA array slices with 32-row blocks swapped.

To measure presentation-to-packet latency on an active Windows desktop, set `URDP_TEST_WINDOWS_PACING=libav-h264_amf` and run `go test -tags libav ./internal/encoder -run TestWindowsPresentPacing -count=1 -v` while moving a window. Set `URDP_TEST_SOURCE=display1` to isolate one monitor. The test encodes in memory for four seconds and excludes network and viewer time.

On Windows x64, run `urdp.exe -install-drivers` once. It requests elevation once,
installs bundled Microsoft-signed gamepad/USB-IP drivers, and prints whether a
reboot is needed. Existing working devices are retained. To remove devices and
packages installed by urdp, run `urdp.exe -uninstall-drivers`; pre-existing
installations are preserved. No separate driver installer, USB/IP CLI, or VC++
runtime is required. The compressed driver bundle adds about 246 KiB.

urdp never installs drivers unless you run these commands. Without them, the server tells the viewer which device is missing and what to run.
See [install testing](docs/windows-drivers.md#install-testing) for exactly what install and uninstall change. Note that USB/IP adds an upper filter driver to every USB 3 root hub.

[Driver versions, licenses, signature evidence, and host test results](docs/windows-drivers.md).
Viewer devices on Windows:

- **Microphone.** Install [VB-Audio Virtual Cable](https://vb-audio.com/Cable/). urdp plays into "CABLE Input", and apps pick "CABLE Output" as their microphone. Set `URDP_MIC_DEVICE` to use a different render endpoint.
- **Camera (Windows 11, build 22000+).** Nothing is installed unless you ask. Run `urdp.exe -install-camera` once from an Administrator terminal to copy the embedded media source to `%ProgramData%\urdp\camera\urdpcam.dll` and register its COM class in HKLM for the Windows Frame Server; `urdp.exe -uninstall-camera` removes both. It is not a driver. Then enable the viewer's 📷 button and pick **urdp Camera** in the host app. The camera device only exists while that viewer camera session is open. Without the install, urdp falls back to an already registered OBS Virtual Camera, and otherwise tells the viewer what to run. See [docs/windows-camera.md](docs/windows-camera.md) for exactly what changes and how to test it.

  The native source accepts incoming I420 frames up to 4096×2160, converts them to NV12 in a shared ring, and scales it, keeping its aspect ratio with black bars, to the app's selected 1280×720, 640×480, or 1920×1080 format at 30 fps. If the viewer pauses, apps keep receiving the last frame (black before the first frame).
- **Gamepad.** The bundled ViGEmBus driver exposes each pad as an Xbox 360 controller. Run `urdp.exe -install-drivers` first, or install [ViGEmBus](https://github.com/nefarius/ViGEmBus/releases) yourself.

When running `urdp.exe` from WSL, Windows may ask whether to allow it through the firewall. Access from the same machine over loopback works either way. Allow it if you want other machines to connect.

### macOS

`make mac` builds static x264 and Opus for macOS 13 and later, then `bin/urdp`. The binary links only system frameworks. The first time it runs, grant permissions in **System Settings → Privacy & Security** to the app that launches it (Terminal, or `sshd-keygen-wrapper` when started over SSH):

- **Screen & System Audio Recording**, for capture and audio.
- **Accessibility**, for mouse and keyboard input.

Then restart urdp.

#### Viewer devices

- **Microphone.** urdp carries its own CoreAudio driver (an AudioServerPlugIn, ad-hoc signed, built by `make mac`). Install it once with `sudo ./urdp -install-audio-driver`. This copies `urdp-audio.driver` into `/Library/Audio/Plug-Ins/HAL` and restarts `coreaudiod`, which interrupts audio for a moment. Apps then list an input called "urdp Microphone" (48kHz stereo). The device is a loopback: urdp plays the viewer's microphone into its output side, and apps record its input side. Because of that, it also shows up in the output list, but it never becomes the default output. To remove it, run `sudo rm -rf /Library/Audio/Plug-Ins/HAL/urdp-audio.driver && sudo killall coreaudiod`. Apps that record from it need the usual Microphone permission.
- **Camera and gamepad.** These aren't possible without Apple-issued signing. A virtual camera must be a CoreMediaIO camera extension, and macOS only activates a system extension from an app signed with a Developer ID and the system extension entitlement. The older DAL plug-ins no longer load. A virtual gamepad needs `IOHIDUserDevice`, which requires the restricted `com.apple.developer.hid.virtual.device` entitlement. Without it, creation fails even as root, and an ad-hoc signed binary that claims the entitlement is killed at launch.

VideoToolbox hardware H.264 (`vt-h264`) and HEVC (`vt-hevc`) are registered only when the hardware encoder probe succeeds. Both run in real time with frame reordering off, no frame delay, and speed prioritized over quality, and each `Encode` waits for that frame's own output before returning Annex B (about 7 ms for 1080p H.264 and 5 ms for HEVC on an M1). Bitrate changes apply on the next frame: they set the average, with a hard limit of 1.5x over any second. Apple's low-latency rate control mode isn't used. On an M1 it ignored the rate limit for keyframes and then dropped most frames to catch up. M1 has no AV1 hardware encoder.

For a single display or window, the pipeline switches ScreenCaptureKit to IOSurface-backed NV12 (BT.709 matrix, sRGB color space) and hands its retained CVPixelBuffer directly to VideoToolbox without a CPU readback or color conversion. Stitched desktops use BGRA and the shared NV12 converter; software fallback keeps BGRA capture.

`go test -v ./internal/encoder -run TestVideoToolbox` checks 1080p CPU and synthetic IOSurface input, the session's low-latency properties, keyframes exactly when forced or at the interval, parameter sets, one output per input, and live bitrate changes. Install `ffmpeg` to also verify that each decoded frame matches its input and that the stream signals BT.709 with no B-frames. `go test -v ./internal/server -run TestVideoToolboxWebRTC` checks H.264 and H.265 negotiation and packet flow with a Mac-local Pion client; set `URDP_TEST_SERVER_URL=http://127.0.0.1:8000` to test a separately running server using its synthetic `test` source. Live capture tests require `URDP_TEST_SCREEN=1` and Screen Recording permission.

### Networking notes

- The answer SDP includes all candidates, so no trickle-ICE signaling is needed. For LAN use no STUN/TURN is required. For NAT traversal, use `-stun stun:stun.l.google.com:19302`.
- The server also advertises loopback candidates. A browser on the same host can then connect even where host-IP UDP is firewalled, for example WSL2 mirrored networking.
- Behind 1:1 NAT (cloud VMs, containers), use `-nat1to1 <public-ip>`.
- When the viewer's network path changes (for example Wi-Fi to Ethernet), the web viewer moves the existing session to the new path with an ICE restart, so a recording, virtual devices and the encoder keep going. It starts after 3 seconds without a packet from the host. The host ends a session 9 seconds after the viewer's last packet, and then the viewer connects afresh. Held keys and buttons are released after 3 seconds without contact, and what you type or click after that is dropped. Input from a shorter freeze still arrives. The tvOS app always reconnects.
- Linux and macOS hosts mark stream packets with DSCP AF41 (interactive video), which can put them in a higher-priority Wi-Fi or router queue. Many internet paths ignore or clear the mark. Use `-dscp 0` to disable it or `-dscp <0-63>` to choose another class. Windows hosts don't mark packets.

## Security

Anyone who can reach the port can see your screen and control your mouse and keyboard.

- Set `-password` (or `$URDP_PASSWORD`) to require HTTP basic auth. Browsers prompt for it, and any username works. Without TLS it is sent in the clear. For use beyond a trusted LAN, put the server behind an HTTPS reverse proxy, or bind to localhost (`-addr 127.0.0.1:8000`) and reach it over SSH or a VPN such as Tailscale.
- The API rejects cross-site requests and any `Host` header that isn't an IP, `localhost`, or a name passed in `-hosts`. This stops other websites from driving it through your browser (CSRF and DNS rebinding).
- A `/<window-id>` stream limits what is *shown*, not what can be *done*. Keyboard input and shortcuts still reach the whole desktop.

## USB passthrough (experimental)

With `-usb`, the viewer can plug a USB device from their own computer into the host. Click **USB** in the HUD, then pick a device. The host then sees it as a real USB device, so its normal drivers bind and `lsusb` lists it. The flag is off by default, because it lets anyone who can view the host attach arbitrary USB devices to it.

- **Browser:** WebUSB opens the device and claims its interfaces. Each device gets its own reliable `usb` data channel. The server translates every URB into one WebUSB call (`controlTransferIn/Out`, `transferIn/Out`, `isochronousTransferIn/Out`, `selectConfiguration`, `selectAlternateInterface`, `clearHalt` or `reset`). See `internal/usbip/wire.go` for the protocol.
- **Linux host:** the server speaks USB/IP to the kernel's `vhci-hcd` directly. It gives the kernel one end of a socket pair through `/sys/devices/platform/vhci_hcd.0/attach`, which is what `usbip attach` does. Run `sudo modprobe vhci-hcd` first. Writing that file needs root, or group write access (`chgrp`/`chmod g+w` on `attach` and `detach`).
- **Windows x64 host:** run `urdp.exe -install-drivers` once. The server starts a one-device USB/IP server on 127.0.0.1 and asks the bundled usbip-win2 driver to attach through its native IOCTL ABI. It uses low-latency receive mode and explicitly detaches the assigned virtual port when the viewer disconnects. No `usbip.exe`, DLLs, PATH changes, or VC++ runtime installation is needed. Kernel attach, descriptor requests, and detach have been tested on a Secure Boot Windows host using a simulated browser USB device; arbitrary physical WebUSB devices remain experimental.
- The device is detached when the viewer unplugs it, the channel closes or the viewer disconnects.

Limits:

- WebUSB needs Chrome or Edge on a secure origin (HTTPS or localhost).
- The browser refuses to claim the protected interface classes, which are HID, mass storage, audio, video, audio/video, smart card and wireless controller, and it blocklists security keys. So in practice this works for vendor-specific and CDC devices.
- The viewer's OS must not have a driver bound to the device. Desktop Linux needs udev read/write access and no kernel driver on the interface. Windows needs the WinUSB driver.
- Isochronous transfers are forwarded, but Chrome doesn't support them on Windows.
- WebUSB can't cancel a transfer. The host's cancelled reads are answered at once. Data that a cancelled read later receives goes to the next read on that endpoint.

## Layout

```
main.go                  flags, embeds web/
internal/capture         Source interface; X11 + Windows backends; synthetic test source
internal/encoder         encoder backends (x264, libvpx, libaom, VA-API) and BGRA→YUV
internal/audio           loopback capture (PulseAudio / WASAPI) and Opus
internal/input           wire protocol, keymap, XTest / SendInput injectors
internal/server          HTTP + signaling, shared pipelines, playout-delay interceptor
internal/usbip           USB passthrough: USB/IP codec, vhci-hcd / usbip-win2 attach, WebUSB bridge
web/                     browser client
```
