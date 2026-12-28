import SwiftUI

struct StreamSettings: View {
    let server: Server
    let info: Info?
    var apply: ((StreamOptions) -> Void)?
    @State private var options: StreamOptions
    @Environment(\.dismiss) private var dismiss

    init(server: Server, info: Info?, apply: ((StreamOptions) -> Void)? = nil) {
        self.server = server
        self.info = info
        self.apply = apply
        _options = State(initialValue: .load(server.id))
    }

    var body: some View {
        Form {
            Section("Playback on this Apple TV") {
                StreamChoice(title: "Video codec", selection: $options.codec,
                             values: [""] + (info?.codecs ?? ["H264", "H265", "AV1", "VP9", "VP8"])) {
                    $0.isEmpty ? "Automatic" : $0
                }
                if options.codec == "H265" {
                    Toggle("HDR10 on compatible displays", isOn: Binding(
                        get: { options.hdr10 == true }, set: { options.hdr10 = $0 }))
                }
                StreamChoice(title: "Congestion control", selection: $options.lossV2, values: [false, true]) {
                    $0 ? "GCC + Loss V2" : "GCC"
                }
                StreamChoice(title: "Playback", selection: $options.adaptive, values: [false, true]) {
                    $0 ? "Adaptive buffer" : "Live"
                }
                Toggle("Forward gamepads", isOn: $options.forwardPads)
            }
            Section {
                Text(options.adaptive ? "WebRTC adjusts the buffer for network jitter." : "Live requests immediate playout for lower latency.")
                Text("Turn off gamepad forwarding when another device is sending your controller input.")
            }.foregroundStyle(.secondary)
            Button(apply == nil ? "Save" : "Apply to Stream") {
                options.save(server.id)
                if let apply { apply(options) } else { dismiss() }
            }
        }
        .navigationTitle("Stream Settings")
    }
}

private struct StreamChoice<Value: Hashable>: View {
    let title: String
    @Binding var selection: Value
    let values: [Value]
    let label: (Value) -> String
    @State private var open = false

    var body: some View {
        Button {
            open = true
        } label: {
            HStack {
                Text(title)
                Spacer()
                Text(label(selection)).foregroundStyle(.secondary)
                Image(systemName: "chevron.right")
            }
        }
        .confirmationDialog(title, isPresented: $open, titleVisibility: .visible) {
            ForEach(values, id: \.self) { value in
                Button(label(value)) { selection = value }
            }
            Button("Cancel", role: .cancel) {}
        }
    }
}

struct HostSettingsView: View {
    let api: API
    @State private var current: API.HostSettings?
    @State private var fps = ""
    @State private var bitrate = ""
    @State private var audio = ""
    @State private var encoder = ""
    @State private var startup = false
    @State private var busy = false
    @State private var message = ""

    var body: some View {
        Form {
            if let current {
                Section("Streaming defaults for all viewers") {
                    field("Frames per second", $fps)
                    field("Video bitrate (kbps)", $bitrate)
                    field("Audio bitrate (kbps, 0 disables)", $audio)
                    field("Encoder (blank for auto)", $encoder)
                    if current.startupSupported {
                        Toggle("Start at boot", isOn: $startup)
                    }
                }
                if let overrides = current.overrides, !overrides.isEmpty {
                    Text("Command-line overrides: " + overrides.joined(separator: ", "))
                }
            }
            if !message.isEmpty { Text(message) }
            Button(current == nil ? "Reload" : "Save Host Settings") {
                Task { await update(save: current != nil) }
            }.disabled(busy)
        }
        .navigationTitle(api.server.name + " · Host Settings")
        .task { await update(save: false) }
    }

    private func field(_ title: String, _ value: Binding<String>) -> some View {
        HStack {
            Text(title)
            Spacer()
            TextField(title, text: value)
                .autocorrectionDisabled().textInputAutocapitalization(.never).frame(width: 450)
        }
    }

    private func update(save: Bool) async {
        busy = true
        defer { busy = false }
        do {
            let state: API.HostSettings
            if save, var draft = current {
                guard let f = Int(fps), let b = Int(bitrate), let a = Int(audio) else {
                    message = "Enter whole numbers for frame rate and bitrates."
                    return
                }
                draft.fps = f
                draft.bitrate = b
                draft.audio = a
                draft.encoder = encoder.trimmingCharacters(in: .whitespacesAndNewlines)
                draft.startOnStartup = startup
                state = try await api.saveSettings(draft)
            } else {
                state = try await api.settings()
            }
            current = state
            fps = String(state.fps)
            bitrate = String(state.bitrate)
            audio = String(state.audio)
            encoder = state.encoder
            startup = state.startOnStartup
            message = state.restartRequired ? "Restart urdp on the host to apply the saved defaults." : (save ? "Saved." : "")
        } catch { message = error.localizedDescription }
    }
}
