import Foundation

struct StreamOptions: Codable, Equatable {
    var codec = ""
    var lossV2 = false
    var adaptive = false
    var forwardPads = true

    static func load(_ id: UUID) -> Self {
        guard let data = UserDefaults.standard.data(forKey: "stream." + id.uuidString),
              let value = try? JSONDecoder().decode(Self.self, from: data) else { return Self() }
        return value
    }

    func save(_ id: UUID) {
        UserDefaults.standard.set(try? JSONEncoder().encode(self), forKey: "stream." + id.uuidString)
    }

    private static let playoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

    static func hasVideoPlayoutDelay(_ sdp: String) -> Bool {
        var video = false
        for line in sdp.split(whereSeparator: { $0.isNewline }) {
            if line.hasPrefix("m=") { video = line.hasPrefix("m=video ") }
            if video && line.hasPrefix("a=extmap:") && line.contains(playoutDelayURI) { return true }
        }
        return false
    }

    // Omit the zero-delay extension to let WebRTC choose the playout delay.
    func offerSDP(_ sdp: String) -> String {
        guard adaptive else { return sdp }
        return sdp.components(separatedBy: "\r\n").filter {
            !($0.hasPrefix("a=extmap:") && $0.contains(Self.playoutDelayURI))
        }.joined(separator: "\r\n")
    }
}

/// Per-slot transition counters survive unplug until the peer is replaced.
/// Reliable edges must be contiguous, even if motion has been coalesced.
struct PadSender {
    struct State: Equatable {
        var buttons: [Float]
        var axes: [Float]

        static let neutral = State(buttons: Array(repeating: 0, count: 17), axes: Array(repeating: 0, count: 4))

        var keys: [Int] {
            buttons.enumerated().map { i, value in
                if value > 0.5 { return 2 }
                return (i == 6 || i == 7) && value > 0 ? 1 : 0
            }
        }
    }

    private(set) var previous: State?
    private var sequence = 0, edge = 0
    private var sentAt = 0.0, changedAt = 0.0

    mutating func update(_ state: State?, now: Double, congested: Bool, probe: Int? = nil,
                         send: (Data, Bool) -> Bool) {
        let transition = state?.keys != previous?.keys
        let changed = state != previous
        if !transition {
            guard let state, !congested else { return }
            let active = state.buttons.contains { $0 != 0 } || state.axes.contains { $0 != 0 }
            let interval = active || now - changedAt < 0.15 ? 0.05 : 0.25
            guard changed || now - sentAt >= interval else { return }
        }
        let next = edge + (transition ? 1 : 0)
        var message: [String: Any] = ["i": index, "seq": sequence + 1, "edge": next]
        if changed, let probe { message["probe"] = probe }
        if let state {
            message["b"] = state.buttons
            message["a"] = state.axes
        } else {
            message["gone"] = true
        }
        guard let data = try? JSONSerialization.data(withJSONObject: message), send(data, transition) else { return }
        previous = state
        sequence += 1
        edge = next
        sentAt = now
        if changed { changedAt = now }
    }

    let index: Int
    init(index: Int) { self.index = index }
}

/// Main-queue counters. Measure callback to host update and back on one clock.
/// Only a sequence number leaves the client. Old servers ignore the probe.
struct PadTiming {
    private var sequence = 0
    private var last = -1.0
    private var pending = [Int: Double]()
    private var samples = [String: [Double]]()

    func candidate(at now: Double) -> Int? {
        now - last >= 0.25 ? sequence + 1 : nil
    }

    mutating func submitted(event: Double, callback: Double, end: Double, probe: Int?) {
        // This is the framework timestamp, not the physical button contact.
        let age = callback - event
        if event > 0 && age >= 0 && age < 5 {
            record("eventAgeMs", age)
        }
        record("submitMs", end - callback)
        guard let probe else { return }
        last = callback
        sequence = probe
        pending = pending.filter { callback - $0.value < 5 }
        pending[probe] = callback
    }

    mutating func ack(_ id: Int, at now: Double) {
        guard let start = pending.removeValue(forKey: id), now >= start else { return }
        record("appliedRttMs", now - start)
    }

    private mutating func record(_ key: String, _ seconds: Double) {
        if (samples[key]?.count ?? 0) < 1024 {
            samples[key, default: []].append(seconds * 1000)
        }
    }

    mutating func report() -> [String: [String: Double]]? {
        guard !samples.isEmpty else { return nil }
        defer { samples.removeAll() }
        return samples.mapValues { values in
            let sorted = values.sorted()
            return ["n": Double(sorted.count), "p50": sorted[(sorted.count - 1) / 2],
                    "p95": sorted[(sorted.count * 95 - 1) / 100], "max": sorted.last!]
        }
    }
}

/// Xbox-style low and high frequency motors, normalized for Core Haptics.
struct PadRumble {
    let index: Int
    let strong, weak: Float
    var mixed: Float { max(strong, weak) }

    init?(_ message: [String: Any]) {
        guard let index = message["i"] as? Int, (0..<4).contains(index),
              let low = message["strong"] as? Int, let high = message["weak"] as? Int,
              let l = UInt16(exactly: low), let h = UInt16(exactly: high) else { return nil }
        self.index = index
        strong = Float(l) / 65535
        weak = Float(h) / 65535
    }
}

/// Keys, buttons and wheel events on the lossy "input-fast" channel. Every
/// packet repeats the events the host hasn't acknowledged. This is the same
/// protocol as web/assets/input.js, which explains it. Main queue only.
struct InputQueue {
    static let fast: Set<String> = ["kd", "ku", "d", "u", "w", "text", "reset"]
    static let maxPacket = 1100, maxQueue = 256

    private var queue = [(seq: Int, json: String, sent: Double?)]()
    private var sequence = 0, ordinal = 0, barrier = 0, packet = 0
    private var sentAt = [Int: Double]()
    private(set) var rtt = 0.1
    var pending: Bool { !queue.isEmpty }

    /// Place a reliable message among the fast events.
    mutating func stamp(_ message: [String: Any]) -> [String: Any] {
        var m = message
        if m["t"] as? String != "resize" && m["t"] as? String != "caret" {
            ordinal += 1
            m["n"] = ordinal
        }
        if pending { m["f"] = sequence }
        return m
    }

    mutating func push(_ message: [String: Any]) {
        if queue.count >= Self.maxQueue {
            // The host sees the gap in the sequence and releases what's held.
            queue.removeAll()
            barrier = 0
        }
        var m = message
        if barrier != ordinal {
            m["n"] = ordinal
            barrier = ordinal
        }
        guard let data = try? JSONSerialization.data(withJSONObject: m) else { return }
        sequence += 1
        queue.append((sequence, String(decoding: data, as: UTF8.self), nil))
    }

    mutating func next(at now: Double) -> Data? {
        guard let first = queue.first else { return nil }
        var events = [String](), size = 0
        for i in queue.indices {
            let count = queue[i].json.utf8.count
            if size > 0 && size + count > Self.maxPacket { break }
            size += count + 1
            events.append(queue[i].json)
            if queue[i].sent == nil { queue[i].sent = now }
        }
        packet += 1
        sentAt = sentAt.filter { now - $0.value < 5 }
        sentAt[packet] = now
        return Data("{\"p\":\(packet),\"s\":\(first.seq),\"e\":[\(events.joined(separator: ","))]}".utf8)
    }

    /// Seconds until the next copy. Slows down once the path looks dead.
    func resendDelay(at now: Double) -> Double {
        now - (queue.first?.sent ?? now) > 2 * rtt + 0.1 ? 0.1 : min(0.025, max(0.008, rtt / 4))
    }

    /// Returns true if events that didn't fit should be sent now.
    mutating func ack(_ message: [String: Any], at now: Double) -> Bool {
        guard let id = message["p"] as? Int, let acked = message["ack"] as? Int else { return false }
        if let sent = sentAt[id] {
            rtt += (now - sent - rtt) / 4
            sentAt = sentAt.filter { $0.key > id }
        }
        let unsent = queue.contains { $0.sent == nil }
        let before = queue.count
        queue.removeAll { $0.seq <= acked }
        return unsent && pending && queue.count < before
    }

    /// The host may or may not have applied these; it releases what's held.
    mutating func close() { queue.removeAll() }
}
