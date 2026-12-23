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

/// The viewer's input as one ordered stream on the lossy "input-fast"
/// channel. Events are repeated until the host acknowledges them, and none are
/// ever skipped. This is the same protocol as web/assets/input.js, which
/// explains it. Main queue only.
struct InputQueue {
    static let maxPacket = 1100, window = 8 * maxPacket
    static let batch = 0.002, motion = 0.008, maxWheel = 2000.0, stall = 10.0

    private struct Item {
        let seq: Int
        var event: [String: Any]
        var json: String
        var at: Double?
    }
    private var queue = [Item]()
    private var sequence = 0, packet = 0
    private var sentAt = [Int: Double]()
    private var lastSend = -Double.infinity
    private var progress = 0.0, tries = 0
    private(set) var rtt = 0.1
    var pending: Bool { !queue.isEmpty }

    /// Returns when to flush: at once, or shortly if more may share a packet.
    mutating func push(_ event: [String: Any], at now: Double) -> Double {
        if queue.isEmpty {
            progress = now
            tries = 0
        }
        let wheel = event["t"] as? String == "w"
        if !(wheel && merge(event)), let json = Self.encode(event) {
            sequence += 1
            queue.append(Item(seq: sequence, event: event, json: json, at: nil))
        }
        let share = !wheel ? Self.batch : rtt < 0.06 ? Self.motion : 2 * Self.motion
        return max(now, lastSend + share)
    }

    /// Fold wheel motion into the last event if that hasn't been sent yet, up
    /// to what the host applies from one event.
    private mutating func merge(_ event: [String: Any]) -> Bool {
        guard let tail = queue.last, tail.at == nil, tail.event["t"] as? String == "w",
              let dx = event["dx"] as? Double, let dy = event["dy"] as? Double,
              let x = tail.event["dx"] as? Double, let y = tail.event["dy"] as? Double,
              max(abs(x + dx), abs(y + dy)) <= Self.maxWheel else { return false }
        var merged = event
        merged["dx"] = x + dx
        merged["dy"] = y + dy
        guard let json = Self.encode(merged) else { return false }
        queue[queue.count - 1].event = merged
        queue[queue.count - 1].json = json
        return true
    }

    private static func encode(_ event: [String: Any]) -> String? {
        guard let data = try? JSONSerialization.data(withJSONObject: event) else { return nil }
        return String(decoding: data, as: UTF8.self)
    }

    /// Splits the window into packets. After the first, sent and unsent events
    /// don't mix: repeating a part of an earlier packet has no use there.
    private func ranges() -> [Range<Int>] {
        var list = [Range<Int>](), start = 0, size = 0, total = 0, end = 0
        while end < queue.count {
            let count = queue[end].json.utf8.count + 1
            total += count
            if total > Self.window && total > count { break }
            let split = !list.isEmpty && (queue[end].at == nil) != (queue[start].at == nil)
            if end > start && (size + count > Self.maxPacket || split) {
                list.append(start..<end)
                start = end
                size = 0
            }
            size += count
            end += 1
        }
        if end > start { list.append(start..<end) }
        return list
    }

    /// Sends each packet's worth of events that has a new one or is overdue.
    /// Returns when to call again, or nil if the host has stopped making
    /// progress. Counts tries too, so waking from sleep isn't a stall.
    mutating func flush(at now: Double, congested: Bool, send: (Data) -> Bool) -> Double? {
        let stalled = now - progress
        if stalled >= Self.stall && tries > 20 { return nil }
        let quick = max(stalled > 2 * rtt + 0.1 ? 0.1 : 0, min(0.025, max(0.008, rtt / 4)))
        let late = max(quick, rtt * 1.25 + 0.008)
        if congested { return now + quick }
        var next = Double.infinity, retried = false
        for range in ranges() {
            let wait = range.lowerBound == 0 ? quick : late
            let fresh = queue[range].contains { $0.at == nil }
            let oldest = queue[range].compactMap { $0.at }.min() ?? now
            if !fresh && now < oldest + wait {
                next = min(next, oldest + wait)
                continue
            }
            let events = queue[range].map { $0.json }.joined(separator: ",")
            let data = Data("{\"p\":\(packet + 1),\"s\":\(queue[range.lowerBound].seq),\"e\":[\(events)]}".utf8)
            guard send(data) else {
                next = now + quick
                break
            }
            packet += 1
            sentAt[packet] = now
            lastSend = now
            for i in range { queue[i].at = now }
            retried = retried || !fresh
            next = min(next, now + wait)
        }
        if retried { tries += 1 }
        if sentAt.count > 256 { sentAt = sentAt.filter { now - $0.value < 2 } }
        return next
    }

    /// Returns true if that acknowledged something new.
    mutating func ack(_ message: [String: Any], at now: Double) -> Bool {
        guard let id = message["p"] as? Int, let acked = message["ack"] as? Int else { return false }
        if let sent = sentAt[id] {
            rtt += (now - sent - rtt) / 4
            sentAt = sentAt.filter { $0.key > id }
        }
        guard let first = queue.first, acked >= first.seq else { return false }
        queue.removeFirst(min(queue.count, acked - first.seq + 1))
        progress = now
        tries = 0
        return true
    }

    mutating func close() { queue.removeAll() }
}
