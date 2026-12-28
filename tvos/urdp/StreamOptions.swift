import Foundation

struct StreamOptions: Codable, Equatable {
    var codec = ""
    var hdr10: Bool? // absent on previously saved servers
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
    private var sentAt = 0.0, changedAt = 0.0, transitionAt = -1.0
    /// Buttons held when the previous connection was lost. The player has to
    /// release them first, or the host would see one press as two.
    private(set) var lost = Set<Int>()

    /// Buttons that a new connection must not press again. Triggers resume,
    /// like the sticks.
    var held: Set<Int> {
        let down = (previous?.keys ?? []).enumerated().filter { $1 == 2 && $0 != 6 && $0 != 7 }.map(\.offset)
        return lost.union(down)
    }

    /// Call this with every state, even while nothing can be sent.
    mutating func observe(_ state: State?) {
        lost = lost.filter { i in state.map { i < $0.buttons.count && $0.buttons[i] > 0.5 } ?? false }
    }

    mutating func update(_ state: State?, now: Double, congested: Bool, probe: Int? = nil,
                         send: (Data, Bool) -> Bool) {
        var state = state
        for i in lost where i < state?.buttons.count ?? 0 { state?.buttons[i] = 0 }
        let transition = state?.keys != previous?.keys
        let changed = state != previous
        if !transition {
            guard let state, !congested else { return }
            let active = state.buttons.contains { $0 != 0 } || state.axes.contains { $0 != 0 }
            // Repeat a transition on every tick at first. The next one can't
            // be applied before it, and SCTP takes long to repeat a lost one.
            let interval = now - transitionAt < 0.1 ? 0.01 : active || now - changedAt < 0.15 ? 0.05 : 0.25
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
        if transition { transitionAt = now }
    }

    let index: Int
    init(index: Int, lost: Set<Int> = []) {
        self.index = index
        self.lost = lost
    }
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
    static let maxQueue = 50000, maxPastes = 8 // the host's limit
    static let generationStep = 1000
    /// Numbers in acknowledgements. The limit leaves room for generationStep.
    static let valid = 0...(1 << 52)
    enum Ack { case nothing, progress, restarted }

    private struct Item {
        let seq: Int
        var event: [String: Any]
        var json: String
        var at: Double?
    }
    private var queue = [Item]()
    private(set) var generation = 0
    private var sequence = 0, sentSequence = 0, packet = 0
    private var sentAt = [Int: Double]()
    private var lastSend = -Double.infinity
    private var progressAt = 0.0
    private var waited = 0.0, checked = 0.0 // time awake without progress
    private var full = false // nothing new can be sent before an ack or the next resend
    private(set) var rtt = 0.1
    var pending: Bool { !queue.isEmpty }
    var canPaste: Bool { queue.filter { $0.event["t"] as? String == "paste" }.count < Self.maxPastes }

    /// Discards what the host hasn't acknowledged, applied or not. The host
    /// lets go of everything held when it hears of a newer generation. It may
    /// move on by several itself while it can't tell us, so stay ahead.
    mutating func restart(_ next: Int? = nil) {
        generation = next ?? generation + Self.generationStep
        queue.removeAll()
        sentAt.removeAll()
        sequence = 0
        sentSequence = 0
        lastSend = -.infinity // send the next event at once
        full = false
    }

    /// Returns when to flush: at once, shortly if more may share a packet, or
    /// not before what's already scheduled if the window is full. Returns nil
    /// if too much is waiting.
    mutating func push(_ event: [String: Any], at now: Double) -> Double? {
        if queue.isEmpty { progress(at: now) }
        if queue.count >= Self.maxQueue { return nil }
        let wheel = event["t"] as? String == "w"
        if !(wheel && merge(event)), let json = Self.encode(event) {
            sequence += 1
            queue.append(Item(seq: sequence, event: event, json: json, at: nil))
        }
        if full { return .infinity }
        let share = !wheel ? Self.batch : rtt < 0.06 ? Self.motion : 2 * Self.motion
        return max(now, lastSend + share)
    }

    private mutating func progress(at now: Double) {
        progressAt = now
        checked = now
        waited = 0
    }

    /// Fold wheel motion into the last event if that hasn't been sent yet, up
    /// to what the host applies from one event. The host scrolls by whole
    /// notches, so turning back isn't the same as not having scrolled.
    private mutating func merge(_ event: [String: Any]) -> Bool {
        guard let tail = queue.last, tail.at == nil, tail.event["t"] as? String == "w",
              let dx = event["dx"] as? Double, let dy = event["dy"] as? Double,
              let x = tail.event["dx"] as? Double, let y = tail.event["dy"] as? Double,
              x * dx >= 0, y * dy >= 0,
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
    private mutating func ranges() -> [Range<Int>] {
        full = false
        var list = [Range<Int>](), start = 0, size = 0, total = 0, end = 0
        while end < queue.count {
            let count = queue[end].json.utf8.count + 1
            total += count
            if total > Self.window && total > count {
                full = true
                break
            }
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
    /// progress. This runs many times a second while anything is pending, even
    /// if it can't send, so a long gap means that the app was suspended.
    mutating func flush(at now: Double, congested: Bool, send: (Data) -> Bool) -> Double? {
        waited += min(now - checked, 1)
        checked = now
        if waited >= Self.stall { return nil }
        let quick = max(waited > 2 * rtt + 0.1 ? 0.1 : 0, min(0.025, max(0.008, rtt / 4)))
        let late = max(quick, rtt * 1.25 + 0.008)
        if congested {
            full = true
            return now + quick
        }
        var next = Double.infinity
        for range in ranges() {
            let first = range.lowerBound == 0
            let fresh = queue[range].contains { $0.at == nil }
            let oldest = queue[range].compactMap { $0.at }.min() ?? now
            // A packet that has only just become the first was sent along with
            // the one before it, so its acknowledgement is about to arrive.
            let due = first ? min(max(oldest, progressAt) + quick, oldest + late) : oldest + late
            if !fresh && now < due {
                next = min(next, due)
                continue
            }
            let events = queue[range].map { $0.json }.joined(separator: ",")
            let data = Data("{\"p\":\(packet + 1),\"g\":\(generation),\"s\":\(queue[range.lowerBound].seq),\"e\":[\(events)]}".utf8)
            guard send(data) else {
                full = true
                next = now + quick
                break
            }
            packet += 1
            sentAt[packet] = now
            lastSend = now
            sentSequence = max(sentSequence, queue[range.upperBound - 1].seq)
            for i in range { queue[i].at = now }
            next = min(next, now + (first ? quick : late))
        }
        if sentAt.count > 256 { sentAt = sentAt.filter { now - $0.value < 2 } }
        return next
    }

    /// Reports whether that acknowledged something new, or the host has let go
    /// of everything held and moved to a new generation.
    mutating func ack(_ message: [String: Any], at now: Double) -> Ack {
        guard let id = message["p"] as? Int, let acked = message["ack"] as? Int,
              let current = (message["g"] ?? 0) as? Int,
              [id, acked, current].allSatisfy(Self.valid.contains), id > 0, id <= packet else { return .nothing }
        if current > generation {
            guard acked == 0 else { return .nothing } // the host has nothing of ours in it yet
            restart(current)
            return .restarted
        }
        guard current == generation, acked <= sentSequence else { return .nothing }
        if let sent = sentAt[id] {
            rtt += (min(now - sent, 1) - rtt) / 4 // longer samples come from suspension
            sentAt = sentAt.filter { $0.key > id }
        }
        guard let first = queue.first, acked >= first.seq else { return .nothing }
        queue.removeFirst(min(queue.count, acked - first.seq + 1))
        progress(at: now)
        if queue.isEmpty { full = false }
        return .progress
    }

    mutating func close() { queue.removeAll() }
}
