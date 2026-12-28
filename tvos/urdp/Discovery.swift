import Foundation
import Combine
import Darwin

// NetService delivers callbacks on the run loop where browsing starts (the UI thread).
final class Discovery: NSObject, ObservableObject, NetServiceBrowserDelegate, NetServiceDelegate {
    @Published private(set) var hosts: [String: String] = [:]
    private let browser = NetServiceBrowser()
    private var services: [String: NetService] = [:]

    func start() {
        browser.delegate = self
        browser.searchForServices(ofType: "_urdp._tcp.", inDomain: "local.")
    }

    func stop() {
        browser.stop()
        for service in services.values { service.stop() }
        services.removeAll()
        hosts.removeAll()
    }

    func netServiceBrowser(_ browser: NetServiceBrowser, didFind service: NetService, moreComing: Bool) {
        services[service.name]?.stop()
        services[service.name] = service
        service.delegate = self
        service.resolve(withTimeout: 5)
    }

    func netServiceBrowser(_ browser: NetServiceBrowser, didRemove service: NetService, moreComing: Bool) {
        services.removeValue(forKey: service.name)?.stop()
        hosts[service.name] = nil
    }

    func netServiceDidResolveAddress(_ service: NetService) {
        guard services[service.name] === service, (1...65535).contains(service.port) else { return }
        let ips = (service.addresses ?? []).compactMap(Self.numericHost)
        if let ip = ips.first(where: { !$0.contains(":") }) ?? ips.first {
            hosts[service.name] = "\(ip):\(service.port)"
        }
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
