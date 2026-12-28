import Foundation
import AVFoundation
import QuartzCore
import LiveKitWebRTC

/// Events a Session reports to its owner, always on the main queue.
protocol SessionDelegate: AnyObject {
    func session(_ s: Session, didReceive video: LKRTCVideoTrack)
    func session(_ s: Session, didChange state: LKRTCPeerConnectionState)
    func session(_ s: Session, didReceiveControl message: [String: Any])
    func sessionInputOpened(_ s: Session)
    /// The host has let go of everything held.
    func sessionInputRestarted(_ s: Session)
    func sessionMoveChannelDrained(_ s: Session)
}

/// A single non-trickle offer negotiates gamepad channels and, for viewers,
/// receive-only media, remote input and viewer statistics.
final class Session: NSObject {
    static let factory: LKRTCPeerConnectionFactory = {
        LKRTCInitializeSSL()
        // AudioEngine playout without voice processing: there is no
        // microphone to cancel echo for, and playback stays full band.
        return LKRTCPeerConnectionFactory(audioDeviceModuleType: .audioEngine,
                                          bypassVoiceProcessing: true,
                                          encoderFactory: LKRTCDefaultVideoEncoderFactory(),
                                          decoderFactory: DecoderFactory(),
                                          audioProcessingModule: nil)
    }()

    weak var delegate: SessionDelegate?
    let api: API
    let source: Source
    let options: StreamOptions

    private var pc: LKRTCPeerConnection?
    private(set) var playoutDelayNegotiated = false
    private(set) var input: LKRTCDataChannel?
    private(set) var move: LKRTCDataChannel?
    private(set) var pads: LKRTCDataChannel?
    private var buttons: LKRTCDataChannel?
    private var fast: LKRTCDataChannel?
    private var inputQueue = InputQueue()
    private var fastAnnounced = false
    private var flushTimer: DispatchWorkItem?
    private var flushDue = Double.infinity
    private enum InputState { case reliable, fast, failed }
    private var inputState = InputState.reliable
    enum Suspension { case inactive, disconnected }
    private var suspensions = Set<Suspension>()
    private(set) var statsChannel: LKRTCDataChannel?
    private var senders: [PadSender]
    /// Per pad, what the session after this one must not press again.
    var heldButtons: [Set<Int>] { senders.map(\.held) }
    private var gathered: CheckedContinuation<Void, Never>?

    init(api: API, source: Source, options: StreamOptions, lostButtons: [Set<Int>]? = nil) {
        senders = (0..<4).map { PadSender(index: $0, lost: lostButtons?[$0] ?? []) }
        self.options = options
        self.api = api
        self.source = source
    }

    @MainActor func connect() async throws {
        if source.kind != .controller {
            let audio = AVAudioSession.sharedInstance()
            try? audio.setCategory(.playback, mode: .moviePlayback)
            // Match the stream where the current output route permits it.
            try? audio.setPreferredSampleRate(48_000)
            try? audio.setPreferredIOBufferDuration(0.010)
            try? audio.setActive(true)
        }

        let cfg = LKRTCConfiguration()
        cfg.sdpSemantics = .unifiedPlan
        cfg.bundlePolicy = .maxBundle
        cfg.continualGatheringPolicy = .gatherOnce
        let constraints = LKRTCMediaConstraints(mandatoryConstraints: nil, optionalConstraints: nil)
        guard let pc = Session.factory.peerConnection(with: cfg, constraints: constraints, delegate: self) else {
            throw APIError(message: "Couldn't create a peer connection")
        }
        self.pc = pc

        let lossy = LKRTCDataChannelConfiguration()
        lossy.isOrdered = false
        lossy.maxRetransmits = 0
        let reliable = LKRTCDataChannelConfiguration()
        reliable.isOrdered = true
        buttons = pc.dataChannel(forLabel: "gamepad-buttons", configuration: reliable)
        pads = pc.dataChannel(forLabel: "gamepad", configuration: lossy)
        buttons?.delegate = self
        pads?.delegate = self
        if source.kind != .controller {
            let recv = LKRTCRtpTransceiverInit()
            recv.direction = .recvOnly
            pc.addTransceiver(of: .video, init: recv)
            pc.addTransceiver(of: .audio, init: recv)
            input = pc.dataChannel(forLabel: "input", configuration: reliable)
            fast = pc.dataChannel(forLabel: "input-fast", configuration: lossy)
            fast?.delegate = self
            move = pc.dataChannel(forLabel: "move", configuration: lossy)
            statsChannel = pc.dataChannel(forLabel: "stats", configuration: lossy)
            input?.delegate = self
            move?.delegate = self
        }

        let offer: LKRTCSessionDescription = try await withCheckedThrowingContinuation { c in
            pc.offer(for: constraints) { sdp, err in
                if let sdp { c.resume(returning: sdp) } else { c.resume(throwing: err ?? APIError(message: "createOffer failed")) }
            }
        }
        try await withCheckedThrowingContinuation { (c: CheckedContinuation<Void, Error>) in
            pc.setLocalDescription(LKRTCSessionDescription(type: .offer, sdp: options.offerSDP(offer.sdp))) { err in
                if let err { c.resume(throwing: err) } else { c.resume() }
            }
        }
        await gatheringComplete()
        guard let local = pc.localDescription else { throw APIError(message: "No local description") }
        guard self.pc === pc else { throw CancellationError() }
        let answer = try await api.offer(source: source, sdp: local.sdp, options: options)
        guard self.pc === pc else { throw CancellationError() }
        try await withCheckedThrowingContinuation { (c: CheckedContinuation<Void, Error>) in
            pc.setRemoteDescription(LKRTCSessionDescription(type: .answer, sdp: answer)) { err in
                if let err { c.resume(throwing: err) } else { c.resume() }
            }
        }
        playoutDelayNegotiated = StreamOptions.hasVideoPlayoutDelay(answer)
        for t in pc.transceivers where t.mediaType == .video {
            if let track = t.receiver.track as? LKRTCVideoTrack {
                DispatchQueue.main.async { self.delegate?.session(self, didReceive: track) }
            }
        }
    }

    /// Waits for ICE gathering, but no more than a second: host candidates
    /// arrive almost at once, and slow STUN shouldn't hold up the offer.
    @MainActor private func gatheringComplete() async {
        if pc?.iceGatheringState == .complete { return }
        await withCheckedContinuation { (c: CheckedContinuation<Void, Never>) in
            gathered = c
            DispatchQueue.main.asyncAfter(deadline: .now() + 1) { self.finishGathering() }
        }
    }

    private func finishGathering() {
        gathered?.resume()
        gathered = nil
    }

    func close() {
        pads?.delegate = nil
        buttons?.delegate = nil
        input?.delegate = nil
        fast?.delegate = nil
        inputState = .failed
        cancelFlush()
        inputQueue.close()
        move?.delegate = nil
        pc?.close()
        pc = nil
        DispatchQueue.main.async { self.finishGathering() }
    }

    // MARK: sending

    /// Input uses the fast channel once the host has announced that it reads
    /// it, which older hosts never do. Pasted text stays reliable, and the
    /// paste event waits for it on the host.
    func send(_ channel: LKRTCDataChannel?, _ message: [String: Any]) {
        guard let channel, channel.readyState == .open else { return }
        if channel === input {
            if suspensions.isEmpty { sendInput(message) }
        } else if channel !== move || suspensions.isEmpty {
            _ = write(channel, message)
        }
    }

    private func sendInput(_ message: [String: Any]) {
        guard let input, input.readyState == .open else { return }
        guard inputState != .reliable else {
            _ = write(input, message)
            return
        }
        guard inputState == .fast else { return }
        var event = message
        if message["t"] as? String == "paste" {
            guard inputQueue.canPaste else { return } // the request times out
            var text = message
            text["t"] = "paste-text"
            text["g"] = inputQueue.generation
            guard write(input, text) else { return failInput() }
            event["c"] = nil
        }
        let now = CACurrentMediaTime()
        guard let due = inputQueue.push(event, at: now) else { return failInput() }
        scheduleFlush(at: due, now: now)
    }

    /// Drops what's still queued, so that it doesn't run later at a different
    /// screen, and all input until it's resumed. Packets that WebRTC already
    /// has can still arrive. While the app is inactive, a reset still goes out
    /// so that the host lets go of held keys. Nothing does while disconnected.
    func suspendInput(_ reason: Suspension) {
        suspensions.insert(reason)
        restartInput()
    }

    /// The host may have let go of everything meanwhile, so start again.
    func resumeInput(_ reason: Suspension) {
        if suspensions.remove(reason) != nil { restartInput() }
    }

    private func restartInput() {
        if inputState == .fast {
            cancelFlush()
            inputQueue.restart()
        }
        if !suspensions.contains(.disconnected) { sendInput(["t": "reset"]) }
    }

    private func write(_ channel: LKRTCDataChannel, _ message: [String: Any]) -> Bool {
        guard let data = try? JSONSerialization.data(withJSONObject: message) else { return false }
        return channel.sendData(LKRTCDataBuffer(data: data, isBinary: false))
    }

    /// Input already sent on the reliable channel comes before the stream.
    private func startFastInput() {
        guard fastAnnounced, inputState == .reliable, fast?.readyState == .open,
              let input, input.readyState == .open, write(input, ["t": "input-start"]) else { return }
        inputState = .fast
    }

    /// The host drops what it hasn't applied. Reconnect rather than skip it.
    private func failInput() {
        guard inputState != .failed else { return }
        inputState = .failed
        cancelFlush()
        inputQueue.close()
        delegate?.session(self, didChange: .failed)
    }

    private func cancelFlush() {
        flushTimer?.cancel()
        flushTimer = nil
        flushDue = .infinity
    }

    /// Brings the next flush forward if needed, but never puts it off.
    private func scheduleFlush(at due: Double, now: Double) {
        guard due < flushDue else { return }
        if due <= now { return flushInput() }
        cancelFlush()
        flushDue = due
        let work = DispatchWorkItem { [weak self] in self?.flushInput() }
        flushTimer = work
        DispatchQueue.main.asyncAfter(deadline: .now() + max(0.001, due - now), execute: work)
    }

    private func flushInput() {
        cancelFlush()
        guard inputState == .fast, inputQueue.pending else { return }
        // While suspended there's only a reset to deliver. Resuming sends another
        // and notices if the channel is gone, so don't reconnect meanwhile.
        guard let fast, fast.readyState == .open else {
            if suspensions.isEmpty { failInput() }
            return
        }
        let now = CACurrentMediaTime()
        let congested = fast.bufferedAmount >= UInt64(2 * InputQueue.maxPacket)
        guard let next = inputQueue.flush(at: now, congested: congested, send: {
            fast.sendData(LKRTCDataBuffer(data: $0, isBinary: false))
        }) else {
            if suspensions.isEmpty { failInput() }
            return
        }
        scheduleFlush(at: max(next, now + 0.001), now: now)
    }

    var padTiming = PadTiming()

    func gamepad(_ index: Int, _ state: PadSender.State?, at now: Double, event: Double? = nil) {
        senders[index].observe(state)
        guard let pads, let buttons, pads.readyState == .open, buttons.readyState == .open else { return }
        let congested = pads.bufferedAmount >= 256
        let changed = senders[index].previous != state
        let probe = changed && event != nil ? padTiming.candidate(at: now) : nil
        var submitted = false
        senders[index].update(state, now: now, congested: congested, probe: probe) { data, transition in
            let packet = LKRTCDataBuffer(data: data, isBinary: false)
            if transition && !buttons.sendData(packet) { return false }
            submitted = (!congested && pads.sendData(packet)) || transition
            return submitted
        }
        if submitted, changed, let event {
            padTiming.submitted(event: event, callback: now, end: CACurrentMediaTime(), probe: probe)
        }
    }

    var connectionState: LKRTCPeerConnectionState? { pc?.connectionState }

    // MARK: stats

    struct Stats {
        var fec = 0, rtx = 0, nacks = 0, plis = 0, dropped = 0
        var audioDelay = 0.0, audioEmitted = 0.0, concealed = 0
        var inserted = 0, removed = 0
        var codec = "", width = 0, height = 0
        var decoderImplementation: String?
        var powerEfficientDecoder: Bool?
        var framesDecoded = 0.0, bytes = 0.0, timestamp = 0.0
        var lost = 0, rtt = Double.nan, jitterBuffer = 0.0, emitted = 0.0, decodeTime = 0.0
    }

    func stats() async -> Stats? {
        guard let pc else { return nil }
        let report: LKRTCStatisticsReport = await withCheckedContinuation { c in
            pc.statistics { c.resume(returning: $0) }
        }
        var s = Stats()
        var codecId: String?
        var found = false
        for (_, st) in report.statistics {
            let v = st.values
            if st.type == "inbound-rtp", v["kind"] as? String == "video" {
                found = true
                s.decoderImplementation = v["decoderImplementation"] as? String
                s.powerEfficientDecoder = (v["powerEfficientDecoder"] as? NSNumber)?.boolValue
                s.fec = (v["fecPacketsReceived"] as? NSNumber)?.intValue ?? 0
                s.rtx = (v["retransmittedPacketsReceived"] as? NSNumber)?.intValue ?? 0
                s.nacks = (v["nackCount"] as? NSNumber)?.intValue ?? 0
                s.plis = (v["pliCount"] as? NSNumber)?.intValue ?? 0
                s.dropped = (v["framesDropped"] as? NSNumber)?.intValue ?? 0
                s.width = (v["frameWidth"] as? NSNumber)?.intValue ?? 0
                s.height = (v["frameHeight"] as? NSNumber)?.intValue ?? 0
                s.framesDecoded = (v["framesDecoded"] as? NSNumber)?.doubleValue ?? 0
                s.bytes = (v["bytesReceived"] as? NSNumber)?.doubleValue ?? 0
                s.lost = (v["packetsLost"] as? NSNumber)?.intValue ?? 0
                s.jitterBuffer = (v["jitterBufferDelay"] as? NSNumber)?.doubleValue ?? 0
                s.emitted = (v["jitterBufferEmittedCount"] as? NSNumber)?.doubleValue ?? 0
                s.decodeTime = (v["totalDecodeTime"] as? NSNumber)?.doubleValue ?? 0
                s.timestamp = st.timestamp_us / 1e6
                codecId = v["codecId"] as? String
            }
            if st.type == "inbound-rtp", v["kind"] as? String == "audio" {
                s.audioDelay = (v["jitterBufferDelay"] as? NSNumber)?.doubleValue ?? 0
                s.audioEmitted = (v["jitterBufferEmittedCount"] as? NSNumber)?.doubleValue ?? 0
                s.inserted = (v["insertedSamplesForDeceleration"] as? NSNumber)?.intValue ?? 0
                s.removed = (v["removedSamplesForAcceleration"] as? NSNumber)?.intValue ?? 0
                s.concealed = (v["concealedSamples"] as? NSNumber)?.intValue ?? 0
            }
            if st.type == "candidate-pair", v["nominated"] as? Bool == true, v["state"] as? String == "succeeded",
               let r = v["currentRoundTripTime"] as? NSNumber {
                s.rtt = r.doubleValue * 1000
            }
        }
        if let codecId, let c = report.statistics[codecId], let mime = c.values["mimeType"] as? String {
            s.codec = mime.replacingOccurrences(of: "video/", with: "")
        }
        return found ? s : nil
    }
}

extension Session: LKRTCPeerConnectionDelegate {
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didChange stateChanged: LKRTCSignalingState) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didAdd stream: LKRTCMediaStream) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didRemove stream: LKRTCMediaStream) {}
    func peerConnectionShouldNegotiate(_ peerConnection: LKRTCPeerConnection) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didChange newState: LKRTCIceConnectionState) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didChange newState: LKRTCIceGatheringState) {
        if newState == .complete { DispatchQueue.main.async { self.finishGathering() } }
    }
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didGenerate candidate: LKRTCIceCandidate) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didRemove candidates: [LKRTCIceCandidate]) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didOpen dataChannel: LKRTCDataChannel) {}
    func peerConnection(_ peerConnection: LKRTCPeerConnection, didChange newState: LKRTCPeerConnectionState) {
        DispatchQueue.main.async { self.delegate?.session(self, didChange: newState) }
    }
}

extension Session: LKRTCDataChannelDelegate {
    func dataChannelDidChangeState(_ dataChannel: LKRTCDataChannel) {
        if dataChannel === input, dataChannel.readyState == .open {
            DispatchQueue.main.async { self.delegate?.sessionInputOpened(self) }
        }
        if dataChannel === fast {
            let state = dataChannel.readyState
            DispatchQueue.main.async {
                if state == .open { self.startFastInput() }
                // An old host may refuse the channel. Input stays reliable then.
                if state == .closed && self.inputState == .fast { self.failInput() }
            }
        }
        if dataChannel === input, dataChannel.readyState == .closed {
            DispatchQueue.main.async { self.failInput() }
        }
    }

    func dataChannel(_ dataChannel: LKRTCDataChannel, didReceiveMessageWith buffer: LKRTCDataBuffer) {
        if dataChannel === pads || dataChannel === buttons {
            let received = CACurrentMediaTime()
            if let msg = try? JSONSerialization.jsonObject(with: buffer.data) as? [String: Any],
               let id = msg["padAck"] as? Int {
                DispatchQueue.main.async { self.padTiming.ack(id, at: received) }
                return
            }
        }
        if dataChannel === fast {
            let received = CACurrentMediaTime()
            guard let msg = try? JSONSerialization.jsonObject(with: buffer.data) as? [String: Any] else { return }
            DispatchQueue.main.async {
                guard self.inputState == .fast else { return }
                switch self.inputQueue.ack(msg, at: received) {
                case .nothing: break
                // Drops a stale deadline if that was all, and moves the window.
                case .progress: self.flushInput()
                case .restarted:
                    self.cancelFlush()
                    if self.suspensions.isEmpty { self.delegate?.sessionInputRestarted(self) }
                }
            }
            return
        }
        guard dataChannel === input || (source.kind == .controller && dataChannel === buttons),
              let obj = try? JSONSerialization.jsonObject(with: buffer.data) as? [String: Any] else { return }
        if obj["t"] as? String == "input-ready" {
            DispatchQueue.main.async {
                self.fastAnnounced = true
                self.startFastInput()
            }
            return
        }
        DispatchQueue.main.async { self.delegate?.session(self, didReceiveControl: obj) }
    }

    func dataChannel(_ dataChannel: LKRTCDataChannel, didChangeBufferedAmount amount: UInt64) {
        guard dataChannel === move else { return }
        DispatchQueue.main.async { self.delegate?.sessionMoveChannelDrained(self) }
    }
}
