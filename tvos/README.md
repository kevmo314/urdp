# urdp for Apple TV

A native viewer for tvOS 17 and later. Add a urdp server, then select a display or window. The app uses WebRTC for audio, video and input. It presents decoded frames immediately through `AVSampleBufferDisplayLayer`. With H.265 it asks for 10-bit video, which bands less in dark gradients, and falls back to 8-bit if the host can't encode it.

## HDR10

On a Windows host with an HDR monitor, turn on Windows HDR and select that display
(or a single-monitor desktop). On Apple TV choose **Stream Settings → H265 → HDR10
on compatible displays**. The viewer requests HDR only when the output supports it.
The host probes HEVC Main 10 using AMF or NVENC before connecting. Check
`stats.SourceTransfer` for `pq` under `/api/stats`.

This path converts linear FP16 scRGB to limited-range BT.2020/PQ on the GPU.
The mastering volume has a 1,000-nit ceiling. Brighter highlights clip.
App windows, rotated outputs, stitched desktops and unsupported hardware use the
existing SDR path. Reconnect after changing the display's HDR setting.

## Choosing a session

- **Stream Settings** saves preferences per server on this Apple TV. Choose a codec, GCC or GCC + Loss V2, and whether to forward controllers. Live requests immediate playout. Adaptive buffer lets WebRTC adjust to jitter. Applying changes during playback reconnects the stream.
- **Gamepad Only** sends controller input without receiving audio or video. To watch on Apple TV with a controller paired to a phone, open Input only (`/controller`) on the phone and open the display on the TV. Turn off Forward gamepads on the TV if you only want input from the phone.
- **Active Streams** lists video connections on this host. Select **End Stream** to disconnect one viewer without closing the application. Requires a host with the streams API.
- **Host Settings** changes defaults for everyone using the server. You can edit frame rate, video and audio bitrates, encoder and startup behavior where supported. The app indicates when a host restart is needed.

## Build

```
brew install xcodegen
cd tvos && xcodegen generate && open urdp.xcodeproj
```

WebRTC comes from [livekit/webrtc-xcframework](https://github.com/livekit/webrtc-xcframework) through Swift Package Manager. Its tvOS simulator slice is arm64 only, so simulator builds need an Apple silicon Mac. `scripts/icons.py` regenerates the icon and top shelf images.

## Controls

Controller changes are forwarded on arrival. Display ticks also refresh held state and recover from dropped motion packets. Leaving the player closes its connection. Opening full-screen stream settings keeps it connected.

| Input | Action |
|---|---|
| Siri Remote swipe | move the pointer (with acceleration) |
| Click | left button; hold it to drag |
| Play/Pause | right click |
| Hold Play/Pause and swipe | scroll |
| Back | open the stream menu to change settings, switch sources, send keys, enter text, show stats or disconnect |
| Game controllers | forwarded to the host as gamepads (up to 4) |
| Hold Menu + Options for 1s on a controller | open the menu |
| Bluetooth keyboard | forwarded by physical key position when available |
| Mouse / keyboard via another device | open `/controller` in its browser, select the TV stream and activate the pad |

While forwarding gamepads, URDP asks tvOS to send Select (View or Options) directly to the game. To use the system capture gesture on that button, open the stream menu with Back on the Siri Remote first. URDP restores the previous gesture setting while the menu is open. A dedicated Share button keeps its usual behavior.

A mouse paired directly to Apple TV may not deliver events to tvOS apps. Input only lets you pair it with another device instead.

The host's cursor isn't part of the video, so the app draws it, using the shapes the host sends.

**Display Size** offers Fit, 1:1 device pixels and zoom with pointer panning. For a window, Resize to TV changes the actual host window for all viewers. Choose Larger Controls for easier reading across the room.

**Text and Clipboard** lets you type text or paste Unicode through the host clipboard. Copy Host Selection holds the selected text in app memory for reuse with Paste Copied Text. Backgrounding the app clears the copy. tvOS has no shared system clipboard. Original-stream recording remains available in the web client.

Button transitions use a reliable channel alongside frequent gamepad snapshots, which repeat each transition for 100ms in case packets are lost. After the connection drops, a button that is still held has to be released before it counts again. Sticks and triggers resume by themselves. The viewer reports playback statistics to the server even when the stats overlay is hidden.

### Gamepad rumble

Linux hosts with read and write access to `/dev/uinput` send rumble back to the controller that generated the input. This works in both streaming and Gamepad Only sessions. Compatible controllers play separate strong and weak effects on the left and right handles, or a combined effect if only a shared actuator is available. Opening the stream menu, disconnecting or suspending the app stops playback.

### Gamepad timing

While playing, check the viewer’s `padTiming` in `/api/stats`. Each metric includes a sample count, median, 95th percentile and maximum for the reporting interval.

- `eventAgeMs` estimates the time from the latest Game Controller framework event to the app callback. It excludes any delay before the framework timestamp.
- `submitMs` measures the callback through submission to WebRTC.
- `appliedRttMs` measures the callback through the server’s virtual gamepad update and back to the client. It includes submission time and the return trip. It excludes game polling and display time.

The viewer probes up to four changed updates per second. Only acknowledged samples contribute to round-trip statistics. Older servers omit acknowledgments.

## Testing

Run the controller, SDP and saved preferences checks from `tvos/`.

```sh
swiftc urdp/StreamOptions.swift tests/main.swift -o /tmp/urdp-tests
/tmp/urdp-tests
```

Debug builds accept `-urdpServer http://host:8000 [-urdpSource display1] [-urdpPassword …] [-urdpStats YES]` as launch arguments to connect straight away. Use `-urdpSource controller` for Gamepad Only or `-urdpMenu YES` to open the stream menu on connection.

## Release

The [tvOS TestFlight workflow](../.github/workflows/testflight.yml) runs on pushes to `main` that change the app, tests, build scripts, project or workflow. You can also run it from Actions on `main`. It runs the Swift checks, signs with the dedicated urdp distribution identity and uploads to App Store Connect using the `urdp tvOS TestFlight CI` profile. It runs on the `xcode-27` runner because App Store Connect requires the tvOS 27 SDK from April 2027 (ITMS-90994); build manual releases with Xcode 27 or later too.

The [testflight environment](https://github.com/kevmo314/urdp/settings/environments) is restricted to `main`. Set the `ASC_API_KEY_ID` environment variable to the App Store Connect team key ID and the `ASC_API_PRIVATE_KEY` secret to its original multiline PEM from the `.p8` file. The key needs profile read and build upload access. Set `ASC_API_ISSUER_ID` to override the team's default issuer if needed. After adding credentials, rerun the workflow on `main`.

Store the dedicated Apple Distribution identity as `APPLE_DISTRIBUTION_CERTIFICATE_P12`, a base64-encoded PKCS#12 file with an empty password. Before the certificate expires, renew the identity, regenerate the tvOS App Store profile with the new certificate and replace the secret. The release script imports the identity into a temporary keychain on the runner.

### Manual release

`scripts/release.sh` archives with the Okaeri Communications distribution certificate (imported into a throwaway keychain) and the "urdp tvOS App Store" profile, then exports an `.ipa`, or uploads it to TestFlight with `UPLOAD=1`. It needs an App Store Connect API key and the certificate; see the header of the script. New builds go to the "Internal" TestFlight group automatically.
