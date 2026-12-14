# urdp for Apple TV

A native viewer for tvOS 17 and later. Add a urdp server, then select a display or window. The app uses WebRTC for audio, video and input. It presents decoded frames immediately through `AVSampleBufferDisplayLayer`.

## Choosing a session

- **Stream Settings** saves preferences per server on this Apple TV. Choose a codec, GCC or GCC + Loss V2, and whether to forward controllers. Live requests immediate playout. Adaptive buffer lets WebRTC adjust to jitter. Applying changes during playback reconnects the stream.
- **Gamepad Only** sends controller input without receiving audio or video. To watch on Apple TV with a controller paired to a phone, start Gamepad Only on the phone and open the display on the TV. Turn off Forward gamepads on the TV if you only want input from the phone.
- **Host Settings** changes defaults for everyone using the server. You can edit frame rate, video and audio bitrates, encoder and startup behavior where supported. The app indicates when a host restart is needed.

## Build

```
brew install xcodegen
cd tvos && xcodegen generate && open urdp.xcodeproj
```

WebRTC comes from [livekit/webrtc-xcframework](https://github.com/livekit/webrtc-xcframework) through Swift Package Manager. Its tvOS simulator slice is arm64 only, so simulator builds need an Apple silicon Mac. `scripts/icons.py` regenerates the icon and top shelf images.

## Controls

| Input | Action |
|---|---|
| Siri Remote swipe | move the pointer (with acceleration) |
| Click | left button; hold it to drag |
| Play/Pause | right click |
| Hold Play/Pause and swipe | scroll |
| Back | open the stream menu to change settings, switch sources, send keys, enter text, show stats or disconnect |
| Game controllers | forwarded to the host as gamepads (up to 4) |
| Hold Menu + Options for 1s on a controller | open the menu |
| Bluetooth keyboard / mouse | forwarded as is (keys by physical position) |

The host's cursor isn't part of the video, so the app draws it, using the shapes the host sends.

**Display Size** offers Fit, 1:1 device pixels and zoom with pointer panning. For a window, Resize to TV changes the actual host window for all viewers. Choose Larger Controls for easier reading across the room.

**Text and Clipboard** lets you type text or paste Unicode through the host clipboard. Copy Host Selection holds the selected text in app memory for reuse with Paste Copied Text. Backgrounding the app clears the copy. tvOS has no shared system clipboard. Original-stream recording remains available in the web client.

Button transitions use a reliable channel alongside frequent gamepad snapshots. The viewer reports playback statistics to the server even when the stats overlay is hidden.

## Testing

Run the controller, SDP and saved preferences checks from `tvos/`.

```sh
swiftc urdp/StreamOptions.swift tests/main.swift -o /tmp/urdp-tests
/tmp/urdp-tests
```

Debug builds accept `-urdpServer http://host:8000 [-urdpSource display1] [-urdpPassword …] [-urdpStats YES]` as launch arguments to connect straight away. Use `-urdpSource controller` for Gamepad Only or `-urdpMenu YES` to open the stream menu on connection.

## Release

The [tvOS TestFlight workflow](../.github/workflows/testflight.yml) runs on pushes to `main` that change the app, tests, build scripts, project or workflow. You can also run it from Actions on `main`. It runs the Swift checks, signs the app and uploads it to App Store Connect. If credentials are missing, it checks an unsigned release build and fails the run so the missing upload is visible.

Configure these secrets in the [testflight environment](https://github.com/kevmo314/urdp/settings/environments), restricted to the `main` branch.

- `ASC_API_PRIVATE_KEY` holds the original multiline App Store Connect API key in PEM format from the `.p8` file.
- `APPLE_DISTRIBUTION_CERTIFICATE_P12` holds the base64-encoded Apple Distribution certificate and private key in an empty-password PKCS#12 file. The active provisioning profile must include this certificate.

For a replacement key, set the environment variables `ASC_API_KEY_ID` and `ASC_API_ISSUER_ID` to override the workflow defaults. After adding credentials, rerun the workflow on `main`.

### Manual release

`scripts/release.sh` archives with the Okaeri Communications distribution certificate (imported into a throwaway keychain) and the "urdp tvOS App Store" profile, then exports an `.ipa`, or uploads it to TestFlight with `UPLOAD=1`. It needs an App Store Connect API key and the certificate; see the header of the script. New builds go to the "Internal" TestFlight group automatically.
