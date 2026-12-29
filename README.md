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

### Run as a Windows service

Windows keeps the clicks and keys of ordinary programs from apps that run as administrator. To control those, UAC prompts and the lock screen, install urdp as a service:

```sh
urdp.exe install -addr :8000    # flags after "install" are the server's
urdp.exe uninstall              # settings are kept
```

This asks for administrator approval, copies urdp to `%ProgramFiles%\urdp`, and starts it now and at every boot, before sign-in. Quit any urdp that is already running first. To update, run `install` again from the new `urdp.exe` with the same flags. The log is `%ProgramData%\urdp\startup.log`. Windows doesn't ask about firewall access for services, so allow `%ProgramFiles%\urdp\urdp.exe` yourself if viewers can't connect.

The service runs as SYSTEM: anyone who can open the viewer controls the whole machine. Set `-password`, or only expose it to people you trust.

When streaming a Linux window, clicks go to the position you point at, even if the app hides its cursor. For games that use relative mouse movement, choose **Stream → Input & devices → Capture mouse** in a supported browser. Press **Esc** to release the mouse.

## Playback benchmark

urdp averaged **59.79 fps with zero freezes** across two 23-second [rd-bench](https://github.com/LewisOrton/remote-desktop-benchmark/tree/b6200eeb2aa10ffc5d8b37a529b6a8e7a0971fdd) runs from New York to Vietnam. Round-trip time averaged 239.7 ms.

![Delivered fps and freezes in separate tests. urdp averaged 59.79 fps with zero freezes. TailRemote led the nine published Belgium-to-Japan runs at 53.22 fps.](docs/playback.svg)

These results measure playback smoothness. [TailRemote tested nine apps](https://tailremote.com/blog/fastest-remote-desktop-benchmark) on different hardware and a different network route, so the scores aren’t directly comparable.

<details>
<summary>Method and data sources</summary>

- **Host** — On Windows in New York, [urdp at f2354ea](https://github.com/kevmo314/urdp/commit/f2354ea8a10449744ad303496920d947b585e3a6) captured the 1440p Chrome workload with Windows Graphics Capture and encoded H.264 with AMD AMF at a 6 Mbps cap.
- **Viewer** — Chrome on Linux in Vietnam used [WebCodecs](docs/webcodecs.md) with `?transport=dc&smooth=250` and GPU-accelerated Canvas on a GTX 1660 Super. The default Live mode favors lower input latency but can add playback jitter that conflicts with the benchmark’s fixed 60 Hz sampling clock.
- **Recording** — We sampled the 2560 × 1440 desktop at 60 Hz and downsampled to 1280 × 720. With default settings, `rd-bench analyze` identified 1,379 and 1,371 distinct frames in 1,380 samples per run. The two runs delivered **59.97 fps** and **59.61 fps**. The corresponding mean round-trip times were 241.2 ms and 238.3 ms. Neither run had a gap longer than 200 ms between distinct frames.
- **Other apps** use the [published rd-bench v1.0 results](https://github.com/LewisOrton/remote-desktop-benchmark/tree/b6200eeb2aa10ffc5d8b37a529b6a8e7a0971fdd/results/v1.0/eu240) from a Windows NVIDIA T4 host and a MacBook Pro viewer. Recording durations vary, so freeze counts cover different amounts of time.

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

## AI Disclosure

The code is essentially all written by AI, but I wouldn't say it's vibe coded. I make regular contributions to [Pion](https://github.com/pion) and have worked in the live video space for many years now, so I still have strong opinions about how the entire stack works. Feel free to peruse my GitHub or email me at kevmo314@gmail.com if you'd like, I love talking about live video.
