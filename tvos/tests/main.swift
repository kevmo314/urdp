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

// Unacknowledged events repeat, in order, after the reliable messages they follow.
var inputs = InputQueue()
func packet(_ now: Double) -> [String: Any] {
    try! JSONSerialization.jsonObject(with: inputs.next(at: now)!) as! [String: Any]
}
precondition(inputs.stamp(["t": "copy"])["n"] as? Int == 1)
inputs.push(["t": "kd", "c": "KeyA"])
inputs.push(["t": "ku", "c": "KeyA"])
var p = packet(1)
var e = p["e"] as! [[String: Any]]
precondition(p["p"] as? Int == 1 && p["s"] as? Int == 1 && e.count == 2 && e[0]["n"] as? Int == 1 && e[1]["n"] == nil)
precondition(inputs.stamp(["t": "resize"])["n"] == nil && inputs.stamp(["t": "resize"])["f"] as? Int == 2)
precondition(inputs.resendDelay(at: 1) == 0.025 && inputs.resendDelay(at: 2) == 0.1)
precondition(!inputs.ack(["p": 1, "ack": 1], at: 1.02) && inputs.pending && inputs.rtt < 0.1)
p = packet(1.03)
precondition(p["s"] as? Int == 2 && (p["e"] as! [[String: Any]]).count == 1)
precondition(!inputs.ack(["p": 2, "ack": 2], at: 1.05) && !inputs.pending && inputs.next(at: 2) == nil)
for _ in 0..<257 { inputs.push(["t": "kd", "c": "KeyB"]) }
p = packet(3)
precondition(p["s"] as? Int == 259 && (p["e"] as! [[String: Any]])[0]["n"] as? Int == 1)
for _ in 0..<100 { inputs.push(["t": "ku", "c": "KeyB"]) }
let bounded = inputs.next(at: 3)!
precondition(bounded.count < 1200 && inputs.ack(["p": 4, "ack": 270], at: 3.1))
