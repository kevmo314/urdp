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

## Playback benchmark

When the network paused delivery for 55 ms twice a second, the 60 Hz recorder saw **58.96 fps with a 250 ms buffer** and **54.22 fps in Live mode**. Chrome held frames for about 221 ms on average, up from 5 ms in Live mode. Keep Live for responsive input, or try `?smooth=250` for smoother motion on a jittery connection.

![WebRTC Live, 250 ms, 500 ms and WebCodecs Live at 1440p. Mild jitter measured 54.00, 59.13, 59.13 and 54.57 fps. Repeated stalls measured 54.22, 58.96, 54.04 and 44.30 fps.](docs/playback.svg)

The experimental [WebCodecs viewer](docs/webcodecs.md) (`?transport=dc`) sends video over a WebRTC data channel. With mild jitter the 1 kHz probe saw 59.61 fps. With repeated stalls it saw 44.74 fps, and the recorder logged four freezes longer than 200 ms. Both runs used live playback.

The bars count distinct frames in a 60 Hz recording. A second probe read the same on-screen frame IDs every millisecond. With repeated stalls and a 500 ms buffer, that probe saw 59.57 fps while the recording showed 54.04 fps. Two independent 60 Hz clocks can miss updates when a frame appears just after one sample and disappears just before the next. The larger buffer also raised the average wait to 472 ms.

<details>
<summary>Test setup and limitations</summary>

We ran the four-stage [rd-bench workload](https://github.com/LewisOrton/remote-desktop-benchmark/tree/b6200eeb2aa10ffc5d8b37a529b6a8e7a0971fdd) using [7f8ee81](https://github.com/kevmo314/urdp/commit/7f8ee8142114fa8aa9d913237a1cbe6f18842467) for WebRTC and [cedf43d](https://github.com/kevmo314/urdp/commit/cedf43d23547aec95f78fd6b483d28cbe4169881) for WebCodecs, with one 23-second recording per setting. A Windows host captured Chrome with Windows Graphics Capture and encoded H.264 using AMD AMF at a 20 Mbps cap. Chrome on Linux displayed the 2560 × 1440 workload in Xvfb. The recorder downsampled to 1280 × 720 before analysis. All 1,380 barcodes decoded in each run.

A local relay simulated a long-distance link. Each way, the delay in milliseconds was `115 + 3 sin(14t) + 9 max(0, sin(4t))^10`, where `t` is elapsed time in seconds. The stall test also held downstream packets for the first 55 ms of every 500 ms. We injected no packet loss. These measurements cover browser playback on this setup. Hardware, network conditions and recorder timing can change the results.

</details>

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
