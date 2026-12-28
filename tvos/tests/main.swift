// Run with swiftc urdp/StreamOptions.swift tests/main.swift -o /tmp/urdp-tests && /tmp/urdp-tests
import Foundation

var pad = PadSender(index: 2)
var sent = [(Int, Int, Bool, Bool)]()
func update(_ time: Double, _ button: Float?, axis: Float = 0, busy: Bool = false, accepted: Bool = true) {
    let state = button.map { PadSender.State(buttons: [0, 0, 0, 0, 0, 0, $0], axes: [axis]) }
    pad.update(state, now: time, congested: busy) { data, reliable in
        let m = try! JSONSerialization.jsonObject(with: data) as! [String: Any]
        precondition(m["i"] as? Int == 2)
        if accepted { sent.append((m["seq"] as! Int, m["edge"] as! Int, reliable, m["gone"] as? Bool ?? false)) }
        return accepted
    }
}

update(0, 0)
update(0.02, 0, axis: 1, busy: true)
update(0.03, 0.1, busy: true)
update(0.04, 0.2, busy: true)
update(0.05, 1, busy: true)
update(0.06, 0, busy: true, accepted: false)
update(0.07, 0, busy: true)
precondition(sent.count == 4 && sent.last! == (4, 4, true, false))
update(0.10, 0) // repeats the transition
precondition(sent.count == 5 && sent.last! == (5, 4, false, false))
update(0.13, 0)
precondition(sent.count == 6 && sent.last! == (6, 4, false, false))
update(0.26, 0)
precondition(sent.count == 6)
update(0.39, 0)
precondition(sent.last! == (7, 4, false, false))
update(0.41, nil, busy: true)
precondition(sent.last! == (8, 5, true, true))
update(0.42, nil)
update(0.43, 0)
precondition(sent.last! == (9, 6, true, false))

let header = "a=extmap:7 http://www.webrtc.org/experiments/rtp-hdrext/playout-delay\r\n"
let base = "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H264/90000\r\n"
let offer = base + header + "a=rtcp-fb:96 nack\r\n"
let oldSettings = Data(#"{"codec":"H265","lossV2":false,"adaptive":false,"forwardPads":true}"#.utf8)
let oldOptions = try! JSONDecoder().decode(StreamOptions.self, from: oldSettings)
precondition(oldOptions.hdr10 == nil && oldOptions.codec == "H265")
var options = StreamOptions()
options.hdr10 = true
precondition(options.offerSDP(offer) == offer)
options.adaptive = true
precondition(options.offerSDP(offer) == base + "a=rtcp-fb:96 nack\r\n")
let host = UUID()
options.codec = "H265"
options.lossV2 = true
options.forwardPads = false
options.save(host)
precondition(StreamOptions.load(host) == options && StreamOptions.load(UUID()) == StreamOptions())
UserDefaults.standard.removeObject(forKey: "stream." + host.uuidString)
print("Controller, SDP and per-host settings checks passed")

precondition(StreamOptions.hasVideoPlayoutDelay(offer))
precondition(!StreamOptions.hasVideoPlayoutDelay(options.offerSDP(offer)))
precondition(!StreamOptions.hasVideoPlayoutDelay(base + "m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" + header))

// Two edge notifications and a display tick, all within one 60 Hz frame.
var quick = PadSender(index: 0)
var edges: [Int] = []
for (time, value) in [(0.0, Float(0)), (0.002, Float(1)), (0.008, Float(0)), (0.016, Float(0))] {
    var state = PadSender.State.neutral
    state.buttons[0] = value
    quick.update(state, now: time, congested: false) { data, reliable in
        let m = try! JSONSerialization.jsonObject(with: data) as! [String: Any]
        precondition(reliable)
        edges.append(m["edge"] as! Int)
        return true
    }
}
precondition(edges == [1, 2, 3])

// A transition repeats on every tick at first, then the refresh slows down.
var repeats = PadSender(index: 0)
var tap = PadSender.State.neutral
tap.buttons[0] = 1
var repeatedAt: [Int] = []
for tick in 0..<20 {
    repeats.update(tap, now: Double(tick) / 60, congested: false) { _, _ in
        repeatedAt.append(tick)
        return true
    }
}
precondition(repeatedAt.prefix(6) == [0, 1, 2, 3, 4, 5] && repeatedAt.count < 14)

// A button held across a reconnect isn't pressed again until it's released,
// even if that happens before the new connection opens. Triggers resume.
tap.buttons[7] = 1
repeats.update(tap, now: 1, congested: false) { _, _ in true }
precondition(repeats.held == [0])
var next = PadSender(index: 0, lost: repeats.held)
var pressed: [[Float]] = []
func forward(_ state: PadSender.State, _ now: Double) {
    next.observe(state)
    next.update(state, now: now, congested: false) { _, _ in true }
    pressed.append([next.previous!.buttons[0], next.previous!.buttons[7]])
}
forward(tap, 2)
precondition(next.held == [0])
forward(.neutral, 2.1)
forward(tap, 2.2)
precondition(pressed == [[0, 1], [0, 0], [1, 1]])
next = PadSender(index: 0, lost: [0])
next.observe(.neutral)
precondition(next.held.isEmpty)

var timing = PadTiming()
let probe = timing.candidate(at: 10)!
var sampled = PadSender(index: 0)
sampled.update(.neutral, now: 10, congested: false, probe: probe) { data, _ in
    let message = try! JSONSerialization.jsonObject(with: data) as! [String: Any]
    precondition(message["probe"] as? Int == probe)
    return true
}
timing.submitted(event: 9.997, callback: 10, end: 10.001, probe: probe)
precondition(timing.candidate(at: 10.1) == nil && timing.candidate(at: 10.25) == probe + 1)
let submitted = timing.report()!
precondition(abs(submitted["eventAgeMs"]!["p50"]! - 3) < 0.001)
precondition(abs(submitted["submitMs"]!["max"]! - 1) < 0.001)
timing.ack(probe, at: 10.056)
timing.ack(probe, at: 10.070)
let applied = timing.report()!["appliedRttMs"]!
precondition(applied["n"] == 1 && abs(applied["p50"]! - 56) < 0.001)
precondition(timing.report() == nil)

let rumble = PadRumble(["i": 2, "strong": 65535, "weak": 32768])!
precondition(rumble.index == 2 && rumble.strong == 1 && abs(rumble.weak - 0.5) < 0.0001)
precondition(PadRumble(["i": 0, "strong": 0, "weak": 0])?.mixed == 0)
precondition(PadRumble(["i": 1, "strong": 0, "weak": 65535])?.mixed == 1)
precondition(PadRumble(["i": 4, "strong": 0, "weak": 1]) == nil)
precondition(PadRumble(["i": 0, "strong": -1, "weak": 0]) == nil)
precondition(PadRumble(["i": 0, "strong": 0, "weak": 65536]) == nil)

// Unacknowledged events repeat, in order, until the host has applied them.
struct Packet { let id, first: Int, events: [[String: Any]] }
var inputs = InputQueue()
var due: Double? = 0
func flush(_ now: Double, congested: Bool = false, accept: Bool = true) -> [Packet] {
    var list = [Packet]()
    due = inputs.flush(at: now, congested: congested) {
        precondition($0.count < 1200)
        let m = try! JSONSerialization.jsonObject(with: $0) as! [String: Any]
        if accept { list.append(Packet(id: m["p"] as! Int, first: m["s"] as! Int, events: m["e"] as! [[String: Any]])) }
        return accept
    }
    return list
}
func key(_ now: Double, _ type: String = "kd") -> Double? { inputs.push(["t": type, "c": "KeyA"], at: now) }

precondition(key(1) == 1)
var out = flush(1)
precondition(out.count == 1 && out[0].id == 1 && out[0].first == 1 && out[0].events.count == 1 && due == 1.025)
// Events sent together share a packet, along with what's still unacknowledged.
precondition(key(1.0005, "ku") == 1.002)
out = flush(1.002)
precondition(out.count == 1 && out[0].first == 1 && out[0].events.count == 2)
precondition(flush(1.01).isEmpty && due == 1.027)
precondition(inputs.ack(["p": 1, "ack": 1], at: 1.02) == .progress && inputs.pending && inputs.rtt < 0.1)
precondition(inputs.ack(["p": 1, "ack": 1], at: 1.02) == .nothing)
precondition(flush(1.03).isEmpty) // its acknowledgement may be close behind
out = flush(1.045)
precondition(out[0].first == 2 && out[0].events.count == 1)
// Slower on a dead path, but a new key after that is prompt again.
_ = flush(2)
precondition(due == 2.1)
precondition(inputs.ack(["p": 3, "ack": 2], at: 2.01) == .progress && !inputs.pending)
precondition(key(2.02) == 2.02)
precondition(flush(2.02).count == 1 && due! <= 2.0451)
// A full or failing channel is tried again, with nothing marked as sent.
precondition(inputs.ack(["p": 5, "ack": 3], at: 2.03) == .progress && key(2.1) == 2.1)
precondition(flush(2.1, congested: true).isEmpty && due! < 2.13)
precondition(flush(2.1, accept: false).isEmpty && due! < 2.13)
precondition(flush(2.11).count == 1 && inputs.ack(["p": 6, "ack": 4], at: 2.12) == .progress)

// Wheel motion merges, within what the host applies from one event.
inputs = InputQueue()
for _ in 0..<10 { _ = inputs.push(["t": "w", "dx": 0.0, "dy": -800.0], at: 1) }
let wheel = flush(1)[0].events.map { $0["dy"] as! Double }
precondition(wheel.reduce(0, +) == -8000 && wheel.count == 5)
inputs = InputQueue()
for dy in [20.0, 20, -20, -20] { _ = inputs.push(["t": "w", "dx": 0.0, "dy": dy], at: 1) }
precondition(flush(1)[0].events.map { $0["dy"] as! Double } == [40, -40])

// Bulk typing waits for acknowledgements. Nothing is dropped, and losing
// several packets costs one round trip.
inputs = InputQueue()
for i in 0..<2000 { _ = inputs.push(["t": "text", "c": String(i)], at: 3) }
out = flush(3)
precondition(out.count > 5 && out.count <= 9)
precondition(flush(3.01).isEmpty) // no redundant copies
precondition(inputs.push(["t": "text", "c": "x"], at: 3.01) == .infinity) // no need to look again
let again = flush(3.14)
precondition(again.count == out.count)
var typed = [String](), clock = 3.2, newest = 1
while inputs.pending {
    for p in flush(clock) where p.first - 1 <= typed.count {
        newest = p.id
        typed += p.events.dropFirst(typed.count - (p.first - 1)).map { $0["c"] as! String }
    }
    clock += 0.02
    _ = inputs.ack(["p": newest, "ack": typed.count], at: clock)
    precondition(clock < 60)
}
precondition(typed == (0..<2000).map { String($0) } + ["x"])

// The next packet's acknowledgement is close behind the first one's.
inputs = InputQueue()
for i in 0..<2000 { _ = inputs.push(["t": "text", "c": String(i)], at: 3) }
out = flush(3)
precondition(inputs.ack(["p": 1, "ack": out[1].first - 1], at: 3.1) == .progress)
precondition(flush(3.1).allSatisfy { $0.first > out.last!.first })

// A stall ends the stream after ten seconds. Waking from sleep and typing
// doesn't look like one.
inputs = InputQueue()
_ = key(100)
_ = flush(100)
for i in 0..<40 {
    let now = 5000 + Double(i) * 0.003
    _ = key(now)
    _ = flush(now)
    precondition(due != nil)
}
for (congested, accept) in [(false, true), (true, true), (false, false)] {
    inputs = InputQueue()
    _ = key(100)
    clock = 100
    due = 100
    while let next = due {
        clock = next
        precondition(clock < 111)
        _ = flush(clock, congested: congested, accept: accept)
    }
    precondition(clock >= 110 && clock < 110.2)
}

// The queue is bounded.
inputs = InputQueue()
for _ in 0..<InputQueue.maxQueue { precondition(key(1) != nil) }
precondition(key(1) == nil)

// Congestion doesn't call for a flush per event.
inputs = InputQueue()
precondition(key(1) == 1 && flush(1, congested: true).isEmpty)
precondition(key(1.01) == .infinity && flush(1.03).count == 1)

// Acknowledgements for events never sent don't count, nor do hours of sleep.
inputs = InputQueue()
for _ in 0..<5000 { _ = key(1) }
_ = flush(1)
precondition(inputs.ack(["p": 1, "ack": 5000], at: 1.1) == .nothing)
precondition(inputs.ack(["p": 1, "ack": 1], at: 4000) == .progress && inputs.rtt < 0.5)

// Restarting drops everything unacknowledged and starts a new generation,
// whichever side does it.
for _ in 0..<InputQueue.maxPastes { _ = inputs.push(["t": "paste", "id": 1], at: 4000) }
precondition(!inputs.canPaste)
inputs.restart()
precondition(inputs.canPaste && !inputs.pending && inputs.generation == 1000)
precondition(key(4001) == 4001)
out = flush(4001)
precondition(out.count == 1 && out[0].first == 1 && out[0].events.count == 1)
precondition(inputs.ack(["p": out[0].id, "ack": 1], at: 4001.1) == .nothing) // from before
precondition(inputs.ack(["p": out[0].id, "g": 1001, "ack": 0], at: 4001.1) == .restarted)
precondition(!inputs.pending && inputs.generation == 1001)
precondition(key(4002) == 4002 && flush(4002)[0].first == 1)
precondition(inputs.ack(["p": out[0].id + 1, "g": 1001, "ack": 1], at: 4002.1) == .progress && !inputs.pending)

// Malformed acknowledgements change nothing, and generations can't overflow.
inputs = InputQueue()
precondition(key(1) == 1 && flush(1).count == 1)
for bad: [String: Any] in [["p": 1], ["p": 1, "ack": -1], ["p": 1, "ack": 0, "g": Int.max], ["p": 1, "ack": 0, "g": -1], ["p": 1, "ack": 1, "g": "x"], ["p": 2, "ack": 0, "g": 1], ["p": 0, "ack": 0, "g": 1], ["p": 1, "ack": 999, "g": 1]] {
    precondition(inputs.ack(bad, at: 1.1) == .nothing)
}
precondition(inputs.pending && inputs.generation == 0)
precondition(inputs.ack(["p": 1, "ack": 0, "g": 1 << 52], at: 1.1) == .restarted)
inputs.restart()
precondition(flush(5).isEmpty && key(5) == 5 && flush(5).count == 1)
inputs.restart()
precondition(key(5) == 5) // no batching delay before the first one
