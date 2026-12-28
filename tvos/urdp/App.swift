import SwiftUI
import UIKit

@main
struct URDPApp: App {
    @StateObject private var store = ServerStore()

    var body: some Scene {
        WindowGroup {
            ServersView()
                .environmentObject(store)
        }
    }
}

/// Presents a stream over whatever is on screen. Streams are UIKit
/// (GCEventViewController) so controller input bypasses SwiftUI focus.
@MainActor
func presentStream(api: API, source: Source, info: Info? = nil) {
    guard let scene = UIApplication.shared.connectedScenes.first as? UIWindowScene,
          var top = scene.windows.first(where: \.isKeyWindow)?.rootViewController else { return }
    while let next = top.presentedViewController {
        guard !(next is StreamViewController) else { return }
        top = next
    }
    top.present(StreamViewController(api: api, source: source, info: info), animated: true)
}

// MARK: - servers

struct ServersView: View {
    @EnvironmentObject private var store: ServerStore
    @State private var editing: Server?
    @State private var adding = false
    @State private var notice: String?
    @State private var path: [Server] = []

    var body: some View {
        NavigationStack(path: $path) {
            ScrollView {
                VStack(alignment: .leading, spacing: 40) {
                    if store.servers.isEmpty {
                        VStack(alignment: .leading, spacing: 16) {
                            Text("Stream a desktop from a computer running urdp.")
                                .font(.title3)
                            Text("Run urdp on the host (it serves port 8000), then add it here by name or address.")
                                .foregroundStyle(.secondary)
                        }
                        .padding(.bottom, 20)
                    }
                    LazyVGrid(columns: Array(repeating: GridItem(.fixed(400), spacing: 48), count: 4), alignment: .leading, spacing: 48) {
                        ForEach(store.servers) { server in
                            NavigationLink(value: server) {
                                Tile(symbol: "desktopcomputer", title: server.name, subtitle: server.url.host() ?? server.url.absoluteString)
                            }
                            .buttonStyle(.card)
                            .contextMenu {
                                Button("Edit") { editing = server }
                                Button("Delete", role: .destructive) { store.remove(server) }
                            }
                        }
                        Button { adding = true } label: {
                            Tile(symbol: "plus", title: "Add Server", subtitle: "Host name or address")
                        }
                        .buttonStyle(.card)
                    }
                    if !store.servers.isEmpty {
                        Text("Press and hold a server to edit or delete it.")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
                .padding(.horizontal, 80)
                .padding(.vertical, 40)
            }
            .navigationTitle("urdp")
            .navigationDestination(for: Server.self) { SourcesView(server: $0) }
        }
        .fullScreenCover(isPresented: $adding) { ServerForm(server: nil) }
        .fullScreenCover(item: $editing) { ServerForm(server: $0) }
        .onReceive(NotificationCenter.default.publisher(for: .urdpNotice)) { notice = $0.object as? String }
        .alert(notice ?? "", isPresented: Binding(get: { notice != nil }, set: { if !$0 { notice = nil } })) {
            Button("OK") { notice = nil }
        }
        #if DEBUG
        .task { autoConnect() }
        #endif
    }

    #if DEBUG
    /// For testing: `-urdpServer http://host:8000 [-urdpSource display1]`, `-urdpAdd YES` opens the add form.
    private func autoConnect() {
        if UserDefaults.standard.bool(forKey: "urdpBrowse"), let first = store.servers.first { path = [first] }
        if UserDefaults.standard.bool(forKey: "urdpAdd") { adding = true }
        guard let s = UserDefaults.standard.string(forKey: "urdpServer"), let url = Server.parse(s) else { return }
        let source = UserDefaults.standard.string(forKey: "urdpSource") ?? ""
        let api = API(server: Server(name: url.host() ?? s, url: url,
                                     password: UserDefaults.standard.string(forKey: "urdpPassword") ?? ""))
        Task {
            try? await Task.sleep(for: .seconds(1))
            let info = try? await api.info()
            let kind: Source.Kind = source.isEmpty ? .desktop : source.hasPrefix("display") ? .display : .window
            presentStream(api: api, source: source == "controller" ? .controller : Source(id: source, kind: kind, title: source.isEmpty ? "Entire desktop" : source,
                                                   subtitle: "", width: 0, height: 0), info: info)
        }
    }
    #endif
}

struct Tile: View {
    var symbol: String?
    var image: UIImage?
    var title: String
    var subtitle: String

    var body: some View {
        VStack(spacing: 14) {
            Group {
                if let image {
                    Image(uiImage: image).resizable().interpolation(.high).scaledToFit()
                } else if let symbol {
                    Image(systemName: symbol).resizable().scaledToFit().padding(8)
                }
            }
            .frame(width: 96, height: 96)
            Text(title)
                .font(.headline)
                .lineLimit(2)
                .multilineTextAlignment(.center)
            Text(subtitle)
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .padding(24)
        .frame(width: 400, height: 280)
    }
}

struct ServerForm: View {
    @EnvironmentObject private var store: ServerStore
    @Environment(\.dismiss) private var dismiss
    let server: Server?

    @StateObject private var discovery = Discovery()
    @State private var address = ""
    @State private var name = ""
    @State private var password = ""
    @State private var checking = false
    @State private var error: String?

    var body: some View {
        VStack(spacing: 40) {
            Text(server == nil ? "Add Server" : "Edit Server")
                .font(.title2.bold())
            VStack(spacing: 24) {
                if server == nil && !discovery.hosts.isEmpty {
                    Menu("Nearby Servers") {
                        ForEach(discovery.hosts.sorted { $0.key < $1.key }, id: \.key) { host in
                            Button("\(host.key) (\(host.value))") {
                                address = host.value
                                password = ""
                                error = nil
                            }
                        }
                    }
                    .disabled(checking)
                }
                TextField("Address, e.g. desk.local or 100.64.0.2:8000", text: $address)
                    .textContentType(.URL)
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)
                TextField("Name (optional)", text: $name)
                SecureField("Password (if the host uses -password)", text: $password)
            }
            Text("Without a port, urdp's default 8000 is used. Start urdp with -hosts <name> if the host rejects the address you use here.")
                .font(.callout)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
            if let error {
                Text(error)
                    .font(.callout)
                    .foregroundStyle(.red)
                    .multilineTextAlignment(.center)
            }
            HStack(spacing: 40) {
                Button(checking ? "Connecting…" : "Save") { Task { await save() } }
                    .disabled(checking || address.isEmpty)
                Button("Cancel", role: .cancel) { dismiss() }
                if server != nil {
                    Button("Delete", role: .destructive) {
                        if let server { store.remove(server) }
                        dismiss()
                    }
                }
            }
            .padding(.top, 20)
        }
        .frame(width: 1000)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(.regularMaterial)
        .onAppear {
            if let server {
                address = server.url.absoluteString
                name = server.name
                password = server.password
            } else {
                discovery.start()
            }
        }
        .onDisappear { discovery.stop() }
    }

    private func save() async {
        guard let url = Server.parse(address) else {
            error = "That isn't a valid address."
            return
        }
        checking = true
        defer { checking = false }
        var s = server ?? Server(name: "", url: url)
        s.url = url
        s.password = password
        do {
            let info = try await API(server: s).info()
            s.name = name.isEmpty ? info.hostname : name
        } catch {
            self.error = "Couldn't reach urdp at \(url.absoluteString): \(error.localizedDescription)"
            return
        }
        store.save(s)
        dismiss()
    }
}

// MARK: - sources

struct SourcesView: View {
    let server: Server
    @State private var sources: [Source] = []
    @State private var info: Info?
    @State private var icons: [String: UIImage] = [:]
    @State private var error: String?
    @State private var loading = true

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 40) {
                if let error {
                    VStack(alignment: .leading, spacing: 20) {
                        Text(error).foregroundStyle(.secondary)
                        Button("Retry") { Task { await load() } }
                    }
                } else if loading && sources.isEmpty {
                    ProgressView()
                }
                HStack(spacing: 32) {
                    Button("Refresh") { Task { await load() } }.disabled(loading)
                    Button("Gamepad Only") { presentStream(api: API(server: server), source: .controller, info: info) }
                    NavigationLink("Stream Settings") { StreamSettings(server: server, info: info) }
                    NavigationLink("Active Streams") { ActiveStreamsView(api: API(server: server), sources: sources) }
                    NavigationLink("Host Settings") { HostSettingsView(api: API(server: server)) }
                }
                section("Desktop", sources.filter { $0.kind != .window })
                section("Windows", sources.filter { $0.kind == .window })
            }
            .padding(.horizontal, 80)
            .padding(.vertical, 40)
        }
        .navigationTitle(server.name)
        .task { await load() }
        .refreshable { await load() }
    }

    @ViewBuilder
    private func section(_ title: String, _ items: [Source]) -> some View {
        if !items.isEmpty {
            Text(title).font(.title3).foregroundStyle(.secondary)
            LazyVGrid(columns: Array(repeating: GridItem(.fixed(400), spacing: 48), count: 4), alignment: .leading, spacing: 48) {
                ForEach(items) { s in
                    Button {
                        presentStream(api: API(server: server), source: s, info: info)
                    } label: {
                        Tile(symbol: s.kind == .window ? "macwindow" : s.kind == .display ? "display" : "rectangle.on.rectangle",
                             image: icons[s.id], title: s.title, subtitle: s.subtitle)
                    }
                    .buttonStyle(.card)
                }
            }
        }
    }

    private func load() async {
        loading = true
        defer { loading = false }
        let api = API(server: server)
        do {
            async let details = api.info()
            sources = try await api.sources()
            info = try? await details
            error = nil
        } catch {
            self.error = "Couldn't load sources: \(error.localizedDescription)"
            return
        }
        await withTaskGroup(of: (String, UIImage?).self) { group in
            for s in sources {
                guard let url = s.icon, icons[s.id] == nil else { continue }
                group.addTask { (s.id, await api.icon(url).flatMap(UIImage.init(data:))) }
            }
            for await (id, img) in group {
                if let img { icons[id] = img }
            }
        }
    }
}

private struct ActiveStreamsView: View {
    let api: API
    let sources: [Source]
    @State private var streams: [ActiveStream] = []
    @State private var selected: ActiveStream?
    @State private var busy = false
    @State private var error: String?

    private func title(_ stream: ActiveStream) -> String {
        sources.first { $0.id == stream.source }?.title ?? stream.source
    }

    var body: some View {
        List {
            Button("Refresh") { Task { await refresh() } }
            if let error { Text(error) }
            if streams.isEmpty && !busy && error == nil { Text("No active streams.") }
            ForEach(streams) { stream in
                Button {
                    selected = stream
                } label: {
                    HStack {
                        VStack(alignment: .leading) {
                            Text(title(stream) + " · " + stream.codec)
                            let start = Date(timeIntervalSince1970: stream.started / 1000)
                            let client = stream.client.isEmpty ? "Viewer" : stream.client
                            Text("\(client) · \(start.formatted(date: .omitted, time: .standard)) · \(stream.id.prefix(6))")
                                .font(.caption)
                        }
                        Spacer()
                        Text("End Stream")
                    }
                }
            }
        }
        .disabled(busy)
        .navigationTitle("Active Streams")
        .task { await refresh() }
        .alert(item: $selected) { stream in
            Alert(title: Text("End stream for \(title(stream))?"),
                  message: Text("This disconnects only this viewer. The host application stays open."),
                  primaryButton: .destructive(Text("End Stream")) { Task { await refresh(ending: stream) } },
                  secondaryButton: .cancel())
        }
    }

    @MainActor private func refresh(ending stream: ActiveStream? = nil) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            if let stream { try await api.endStream(stream) }
            streams = try await api.streams()
            error = nil
        } catch {
            self.error = "Couldn’t manage streams. Check that the host is up to date. \(error.localizedDescription)"
        }
    }
}
