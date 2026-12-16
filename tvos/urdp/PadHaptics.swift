import CoreHaptics
import GameController
import Foundation

/// One controller per slot. Engine startup can block, so keep it off the
/// queue that captures the next controller event.
final class PadHaptics {
    private let queue = DispatchQueue(label: "urdp.controller.haptics", qos: .userInteractive)
    private let motors: [(Motor, KeyPath<PadRumble, Float>)]
    private var expiry: DispatchWorkItem?

    init?(_ controller: GCController) {
        guard let haptics = controller.haptics else { return nil }
        let supported = haptics.supportedLocalities
        if supported.contains(.leftHandle), supported.contains(.rightHandle),
           let left = haptics.createEngine(withLocality: .leftHandle),
           let right = haptics.createEngine(withLocality: .rightHandle) {
            motors = [(Motor(left, 0.15), \.strong), (Motor(right, 0.85), \.weak)]
        } else if let engine = haptics.createEngine(withLocality: .default) {
            motors = [(Motor(engine, 0.5), \.mixed)]
        } else {
            return nil
        }
    }

    func apply(_ levels: PadRumble) {
        queue.async { [self] in
            expiry?.cancel()
            for (motor, key) in motors { motor.set(levels[keyPath: key]) }
            guard levels.mixed > 0 else { return }
            // The server refreshes sustained effects. Stop even if the
            // transport disappears without delivering a zero update.
            let stop = DispatchWorkItem { [weak self] in
                self?.motors.forEach { $0.0.set(0) }
            }
            expiry = stop
            queue.asyncAfter(deadline: .now() + .milliseconds(800), execute: stop)
        }
    }

    func close() {
        queue.async { [self] in
            expiry?.cancel()
            motors.forEach { $0.0.close() }
        }
    }

    private final class Motor {
        let engine: CHHapticEngine
        let sharpness: Float
        var player: CHHapticPatternPlayer?
        var started = Date.distantPast

        init(_ engine: CHHapticEngine, _ sharpness: Float) {
            self.engine = engine
            self.sharpness = sharpness
        }

        func set(_ level: Float) {
            let now = CHHapticTimeImmediate
            if level == 0 {
                try? player?.stop(atTime: now)
                player = nil
                return
            }
            do {
                // Update intensity in place. Renew the finite pattern before
                // its end so a stalled app can never leave a motor latched.
                if player == nil || Date().timeIntervalSince(started) >= 2 {
                    try? player?.stop(atTime: now)
                    try engine.start()
                    let event = CHHapticEvent(eventType: .hapticContinuous, parameters: [
                        CHHapticEventParameter(parameterID: .hapticIntensity, value: 1),
                        CHHapticEventParameter(parameterID: .hapticSharpness, value: sharpness)
                    ], relativeTime: 0, duration: 3)
                    let pattern = try CHHapticPattern(events: [event], parameters: [])
                    player = try engine.makePlayer(with: pattern)
                    try player?.start(atTime: now)
                    started = Date()
                }
                let intensity = CHHapticDynamicParameter(parameterID: .hapticIntensityControl,
                                                         value: level, relativeTime: 0)
                try player?.sendParameters([intensity], atTime: now)
            } catch {
                try? player?.stop(atTime: now)
                player = nil
            }
        }

        func close() {
            set(0)
            engine.stop(completionHandler: nil)
        }
    }
}
