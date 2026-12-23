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
update(0.10, 0)
update(0.13, 0)
precondition(sent.count == 5 && sent.last! == (5, 4, false, false))
update(0.26, 0)
precondition(sent.count == 5)
update(0.39, 0)
precondition(sent.last! == (6, 4, false, false))
update(0.41, nil, busy: true)
precondition(sent.last! == (7, 5, true, true))
update(0.42, nil)
update(0.43, 0)
precondition(sent.last! == (8, 6, true, false))

let header = "a=extmap:7 http://www.webrtc.org/experiments/rtp-hdrext/playout-delay\r\n"
let base = "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H264/90000\r\n"
let offer = base + header + "a=rtcp-fb:96 nack\r\n"
var options = StreamOptions()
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
var inputs = InputQueue()
func packets(_ now: Double) -> [(id: Int, first: Int, events: [[String: Any]])] {
    inputs.packets(at: now).map {
        precondition($0.count < 1200)
        let m = try! JSONSerialization.jsonObject(with: $0) as! [String: Any]
        return (m["p"] as! Int, m["s"] as! Int, m["e"] as! [[String: Any]])
    }
}
inputs.push(["t": "kd", "c": "KeyA"], at: 1)
inputs.push(["t": "ku", "c": "KeyA"], at: 1)
var sentPackets = packets(1)
precondition(sentPackets.count == 1 && sentPackets[0].id == 1 && sentPackets[0].first == 1 && sentPackets[0].events.count == 2)
precondition(inputs.resendDelay(at: 1) == 0.025 && inputs.resendDelay(at: 2) == 0.1)
precondition(!inputs.ack(["p": 1, "ack": 1], at: 1.02) && inputs.pending && inputs.rtt < 0.1)
sentPackets = packets(1.03)
precondition(sentPackets[0].first == 2 && sentPackets[0].events.count == 1)
precondition(!inputs.ack(["p": 2, "ack": 2], at: 1.05) && !inputs.pending && packets(2).isEmpty)

// Bulk typing is paced by acknowledgements. Nothing is dropped.
for i in 0..<2000 { inputs.push(["t": "text", "c": String(i)], at: 3) }
var typed = [String](), clock = 3.0
while inputs.pending {
    let burst = packets(clock)
    precondition(!burst.isEmpty && burst.count <= InputQueue.window)
    for p in burst where p.first - 3 <= typed.count {
        typed += p.events.dropFirst(typed.count - (p.first - 3)).map { $0["c"] as! String }
    }
    clock += 0.02
    _ = inputs.ack(["p": burst.last!.id, "ack": typed.count + 2], at: clock)
}
precondition(typed == (0..<2000).map { String($0) })

// A stall ends the stream, but waking from sleep doesn't look like one.
inputs.push(["t": "kd", "c": "KeyA"], at: 100)
for _ in 0..<20 { precondition(inputs.resendDelay(at: 5000) != nil) }
precondition(inputs.resendDelay(at: 5000) == nil)
