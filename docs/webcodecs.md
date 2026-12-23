# Video outside WebRTC (experimental)

`?transport=wt` or `?transport=dc` sends video in our own datagram format and decodes it with WebCodecs in a worker. Audio, input, gamepads, clipboard, microphone and camera stay on the page's WebRTC connection.

- `wt` uses WebTransport datagrams (QUIC, UDP port of `-addr`, opened when a viewer first asks for it).
- `dc` uses an unordered data channel without retransmissions on the existing WebRTC connection, so it needs no extra port.

The point is control over both ends. After a loss, a browser's WebRTC receiver waits for a retransmission or a keyframe. Here the viewer reports which frames it decoded, and the host predicts the next frame from one of those.

## Requirements

WebCodecs only exists in secure contexts: `localhost` or HTTPS. A page at `http://<LAN address>` can't use it. The viewer needs `VideoDecoder` and `MediaStreamTrackGenerator` (Chromium). If anything is missing or the link can't open, the page says why and uses WebRTC.

WebTransport needs a certificate. The host makes a self-signed ECDSA one in memory, valid for 13 days and replaced daily, and gives its hash to the page in the `/api/offer` answer. The answer also has a random token, valid once for 15 seconds. A session must present it from the same origin that asked for it, so the page's password and host checks apply to it too. A proxy in front of the HTTP port must also pass UDP through on the same hostname; otherwise use `dc`.

## Packets

Integers are little-endian. A frame is split into 1150-byte payloads, each behind this header:

| Offset | Size | Field |
|---|---|---|
| 0 | 1 | 1 (frame) |
| 1 | 1 | bit 0: keyframe |
| 2 | 2 | transport sequence number, new for each transmission |
| 4 | 4 | frame id, from 1 |
| 8 | 4 | capture time, ms |
| 12 | 2 | packet index: data, then parity |
| 14 | 2 | number of data packets |
| 16 | 4 | frame length |
| 20 | 2 + 2 | distances back to the frames this one is predicted from; 0 for none |
| 24 | 1 | parity packets per block |
| 25 | 1 | number of blocks |

Data packet `i` belongs to block `i mod blocks`; so does parity packet `i`, counting from the first. Each block is Reed-Solomon coded with the Cauchy matrix of `klauspost/reedsolomon`. Parity is 10–50% depending on loss, as for WebRTC viewers.

The viewer answers each frame, or every few milliseconds, with one feedback datagram:

| Offset | Size | Field |
|---|---|---|
| 0 | 1 | 2 (feedback) |
| 1 | 1 | bit 0: the decoder failed and needs a keyframe |
| 2 | 2 | first sequence number covered |
| 4 | 4 | newest frame decoded |
| 8 | 8 | bit `i`: frame `newest - 1 - i` was decoded too |
| 16 | 4 | viewer clock, 100µs |
| 20 | 2 | time since the latest packet arrived, 100µs |
| 22 | 2 | packets covered |
| 24 | 1 | incomplete frames listed |
| 28 | 2 each | how long ago each packet arrived, 100µs; 0xffff if it hasn't |
| … | 5 + 2n | per incomplete frame: id, count, packet indexes needed (none: all) |

It covers what the previous one did too, so losing one is harmless.

## Recovery

- The host retransmits what is reported missing, at most once per round trip.
- With a round trip over 60ms, or if the retransmission fails, the next frame is predicted from a frame known to be decoded. The viewer skips the frames in between.
- The encoder always keeps such a frame: of its two spare reference slots, one holds a decoded frame while the other waits to hear about a newer one.
- The viewer never decodes a frame unless it decoded everything that frame is predicted from.
- If the last packets before the screen goes still are lost, the host probes until they're acknowledged.

Only libvpx VP9 (Linux) can choose references so far, so it's the default codec here. Other codecs work, with a keyframe in place of the recovery frame. Each viewer has its own capture and encoder, because what is encoded depends on what that viewer received.

## Rate control

The GCC + Loss V2 estimator runs on the feedback. If feedback stops, the host stops capturing until it resumes.

QUIC adds its own congestion control, which quic-go doesn't let us replace. NewReno cuts its window on every loss, whatever the cause. The host keeps its bitrate within that window and doesn't capture while a full window is outstanding, so nothing queues inside QUIC, but on a long lossy path the window rather than the link sets the quality. `dc` avoids this by raising SCTP's minimum window.
