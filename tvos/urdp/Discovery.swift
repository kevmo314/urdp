import Foundation
import Combine
import Darwin

// NetService delivers callbacks on the run loop where browsing starts (the UI thread).
final class Discovery: NSObject, ObservableObject, NetServiceBrowserDelegate, NetServiceDelegate {
    struct Host: Identifiable {
        let name: String
        let address: String
        var id: String { address }
    }

    @Published private(set) var hosts: [Host] = []
    private var browser: NetServiceBrowser?
    private var services: [String: NetService] = [:]

    func start() {
        guard browser == nil else { return }
        let browser = NetServiceBrowser()
        self.browser = browser
        browser.delegate = self
        browser.searchForServices(ofType: "_urdp._tcp.", inDomain: "local.")
    }

    func stop() {
        browser?.delegate = nil
        browser?.stop()
        browser = nil
        for service in services.values { service.stop() }
        services.removeAll()
        hosts = []
    }

    func netServiceBrowser(_ browser: NetServiceBrowser, didFind service: NetService, moreComing: Bool) {
        guard browser === self.browser else { return }
        services[service.name]?.stop()
        services[service.name] = service
        service.delegate = self
        service.resolve(withTimeout: 5)
    }

    func netServiceBrowser(_ browser: NetServiceBrowser, didRemove service: NetService, moreComing: Bool) {
        guard browser === self.browser else { return }
        services.removeValue(forKey: service.name)?.stop()
        refresh()
    }

    func netServiceDidResolveAddress(_ sender: NetService) {
        refresh()
    }

    private func refresh() {
        var byAddress: [String: Host] = [:]
        for service in services.values where (1...65535).contains(service.port) {
            let ips = (service.addresses ?? []).compactMap(Self.numericHost)
            guard let ip = ips.first(where: { !$0.contains(":") }) ?? ips.first else { continue }
            let address = "\(ip):\(service.port)"
            byAddress[address] = Host(name: service.name, address: address)
        }
        hosts = byAddress.values.sorted { ($0.name, $0.address) < ($1.name, $1.address) }
    }

    // IP literals work with the server's default Host allowlist.
    static func numericHost(_ data: Data) -> String? {
        var addr = sockaddr_storage()
        guard data.count <= MemoryLayout.size(ofValue: addr) else { return nil }
        _ = withUnsafeMutableBytes(of: &addr) { data.copyBytes(to: $0) }
        let family = Int32(addr.ss_family)
        guard (family == AF_INET && data.count == MemoryLayout<sockaddr_in>.size) ||
              (family == AF_INET6 && data.count == MemoryLayout<sockaddr_in6>.size) else { return nil }
        var buffer = [CChar](repeating: 0, count: Int(NI_MAXHOST))
        let result = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                getnameinfo($0, socklen_t(data.count), &buffer, socklen_t(NI_MAXHOST), nil, 0, NI_NUMERICHOST)
            }
        }
        guard result == 0 else { return nil }
        let ip = String(cString: buffer)
        guard !ip.contains("%") else { return nil }
        return family == AF_INET6 ? "[\(ip)]" : ip
    }
}
