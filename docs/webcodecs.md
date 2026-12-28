# Video outside WebRTC (experimental)

`?transport=dc` sends video in our own datagram format and decodes it with WebCodecs in a worker. The datagrams use an unordered data channel that retransmits at most once, on the page's WebRTC connection, so there is no extra port. Audio, input, gamepads, clipboard, microphone and camera stay on that connection as usual.

The point is control over both ends. After a loss, a browser's WebRTC receiver waits for a retransmission or a keyframe. Here the viewer reports which frames it decoded, and the host predicts the next frame from one of those.

## Requirements

WebCodecs only exists in secure contexts: `localhost` or HTTPS. A page at `http://<LAN address>` can't use it. The viewer needs `VideoDecoder` and a canvas transferable to a worker. The page says why and uses WebRTC if anything is missing, the host is too old, no picture arrives within 10 seconds, the video output can't be started, or the decoder keeps failing.

## Playback

The worker decodes complete frames as soon as their references are available and reports them immediately. Live draws each decoded frame directly to the canvas. With `?transport=dc&smooth=250`, the worker follows the host capture timeline with a 250 ms delay. Each refresh draws one due frame. If a second frame is at least 5 ms overdue, the worker catches up to the newest due frame. This avoids alternating skips and repeats near a refresh boundary. The queue holds at most 240 decoded frames and shortens the delay under memory pressure (a 256 MiB estimate at four bytes per pixel). Changing the hint takes effect without reconnecting. Switching to Live shows the newest queued picture and releases the rest.

Chrome can accelerate the worker’s 2D canvas. When benchmarking, check Canvas and Compositing in `chrome://gpu` and use a GPU-backed display. A WebGL renderer name alone does not tell you how fast the desktop presents frames. To identify the decoder, inspect `kVideoDecoderName` in the worker’s DevTools Protocol `Media.playerPropertiesChanged` events.

## Packets

Integers are little-endian. A frame is split into 1100-byte payloads, each behind this header:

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
| 26 | 2 | distance back to the latest keyframe or recovery frame; frames before that one are no longer sent |

Data packet `i` belongs to block `i mod blocks`; so does parity packet `i`, counting from the first. Each block is Reed-Solomon coded with the Cauchy matrix of `klauspost/reedsolomon`. Parity is 10–50% depending on loss, and at least one packet per block.

The viewer reports when a frame is decoded or a packet is missing, or every few milliseconds, in one datagram of at most 1100 bytes:

| Offset | Size | Field |
|---|---|---|
| 0 | 1 | 2 (feedback) |
| 1 | 1 | bit 0: the decoder failed and needs a keyframe |
| 2 | 2 | first sequence number covered |
| 4 | 4 | newest complete frame accepted for playback |
| 8 | 4 | newest frame the decoder returned; 0 for none |
| 12 | 8 | bit `i`: it returned the frame `i + 1` before that too |
| 20 | 4 | viewer clock, 100µs |
| 24 | 2 | time since the latest packet arrived, 100µs |
| 26 | 2 | packets covered |
| 28 | 1 | incomplete frames listed |
| 29 | 1 | frames in the decoder queue, excluding the playback buffer |
| 32 | 2 each | how long ago each packet arrived, 100µs; 0xffff if it hasn't |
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

The GCC + Loss V2 estimator runs on the feedback. Arrival times use the viewer's clock, restarted from the host's if it's more than a second from where it should be. SCTP's own congestion window halves on any loss, so its minimum is raised to 4 MiB and the estimator decides instead.

The data channel counts bytes in flight as part of its backlog. Before capturing, the host allows one round trip plus 150 ms of video at the encoder's current bitrate, with 64 KiB of headroom. After a quiet scene the bandwidth estimate can fall far below that bitrate. Using the estimate here would stall capture just as motion resumes.

The host doesn't capture while the oldest unacknowledged packet has waited 150 ms longer than the path's lowest recent round trip, while more than 3 frames wait for the viewer's decoder, or after feedback stops. Frames, repairs and probes together keep at most 1 MiB outstanding in the data channel, which also bounds how long clipboard and cursor messages can wait behind video. A frame that can't be sent within half a second is given up, and the next one is a recovery frame. Keyframes a viewer causes, however it asks, are at least 200 ms apart.

The channel allows one SCTP retransmission instead of none. With none, pion counts every packet as abandoned as soon as it's sent and answers each acknowledgement with a FORWARD-TSN. The browser acknowledges those at once, and that echo can fill a slow link.

## Why not WebTransport

An earlier version could also use WebTransport datagrams. quic-go only offers congestion control that cuts its window on every loss, and QUIC applies it to datagrams too. In two 20-second runs with 3% random loss and a 20ms round trip it delivered 40 and 46 fps where the data channel kept 60, though that was before later fixes to this protocol. It also needed a second listening port, a certificate, and 2 MB more binary.

## Temporal scalability

The data channel uses two temporal layers with Linux libvpx VP9 and Windows AMF H.264, HEVC and AV1. At 60 fps the base layer carries about 30 fps. The intervening frames use the same references without replacing any of them. Losing an entire enhancement frame therefore costs one picture. The next base picture can decode without waiting for feedback. The sender still repairs the last desktop update until a newer picture supersedes it.

AMF selects each frame’s layer internally. The sender reads the AVC and HEVC output layer from the driver and the AV1 temporal ID from the frame header. If the driver rejects two layers, the encoder retries with one. Standard WebRTC video keeps its existing settings.

Loss of a base picture can still stall playback. Parity, retransmissions and prediction from a confirmed reference remain available. The longer interval between base pictures can reduce compression efficiency during motion.
