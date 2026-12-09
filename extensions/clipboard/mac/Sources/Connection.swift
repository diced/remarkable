import Foundation

final class Discovery: NSObject, NetServiceBrowserDelegate, NetServiceDelegate {
    private let browser = NetServiceBrowser()
    private let fallbackPort: Int

    init(fallbackPort: Int = 48723) { self.fallbackPort = fallbackPort }
    private var services: [NetService] = []
    private var routes: [ObjectIdentifier: (String, [Endpoint])] = [:]
    private var browsing = false
    var changed: ((String) -> Void)?
    func start() {
        guard !browsing else { return }
        browsing = true
        browser.delegate = self
        browser.searchForServices(ofType: "_rmuc._tcp.", inDomain: "local.")
    }
    func stop() {
        guard browsing else { return }
        browsing = false
        browser.stop()
        services.forEach {
            $0.delegate = nil
            $0.stop()
        }
        services.removeAll()
        routes.removeAll()
    }
    func endpoints(for peer: Peer) -> [Endpoint] {
        if let h = peer.manualHost, validHost(h) { return [Endpoint(host: h, port: fallbackPort)] }
        var result = routes.values.filter { $0.0 == peer.serviceID }.flatMap { $0.1 }
        result.append(Endpoint(host: peer.host, port: fallbackPort))
        return result.reduce(into: []) { if !$0.contains($1) { $0.append($1) } }
    }
    func netServiceBrowser(_ browser: NetServiceBrowser, didFind service: NetService, moreComing: Bool) {
        guard browsing, !services.contains(service) else { return }
        services.append(service)
        service.delegate = self
        service.resolve(withTimeout: 5)
    }
    func netServiceBrowser(_ browser: NetServiceBrowser, didRemove service: NetService, moreComing: Bool) {
        for s in services where s == service {
            routes.removeValue(forKey: ObjectIdentifier(s))
            s.stop()
        }
        services.removeAll { $0 == service }
    }
    func netServiceDidResolveAddress(_ service: NetService) {
        guard browsing, services.contains(where: { $0 === service }), (1...65535).contains(service.port),
            let txt = service.txtRecordData() else { return }
        let fields = NetService.dictionary(fromTXTRecord: txt)
        guard fields["v"] == Data("2".utf8),
            let id = fields["id"].flatMap({
                String(data: $0, encoding: .ascii)
            })
        else { return }
        let hosts: [String] = (service.addresses ?? []).compactMap { d in
            d.withUnsafeBytes { buf -> String? in
                guard let a = buf.bindMemory(to: sockaddr.self).baseAddress,
                    d.count >= MemoryLayout<sockaddr>.size
                else { return nil }
                var name = [CChar](repeating: 0, count: Int(NI_MAXHOST))
                guard
                    getnameinfo(a, socklen_t(d.count), &name, socklen_t(name.count), nil, 0, NI_NUMERICHOST)
                        == 0
                else { return nil }
                return String(cString: name)
            }
        }.filter(validHost).sorted { !$0.contains(":") && $1.contains(":") }
        let endpoints = hosts.map { Endpoint(host: $0, port: service.port) }
        let key = ObjectIdentifier(service)
        guard !endpoints.isEmpty, routes[key]?.0 != id || routes[key]?.1 != endpoints else { return }
        routes[key] = (id, endpoints)
        changed?(id)
    }
}

final class Channel {
    private let proc = Process(), input = Pipe(), output = Pipe()
    private static let newline = Data([10])
    private let writer = DispatchQueue(label: "rmuc.link.write")
    private let limit: Int
    private(set) var succeeded = false

    init(limit: Int = frameLimit) { self.limit = limit }
    private let lock = NSLock()
    private var pending = 0, ended = false
    var received: ((Data) -> Void)?
    var closed: (() -> Void)?

    func start(_ arguments: [String]) throws {
        guard let executable = Bundle.main.executableURL else { throw CocoaError(.executableNotLoadable) }
        proc.executableURL = executable.deletingLastPathComponent().appendingPathComponent("rmuc-link")
        proc.arguments = arguments
        proc.standardInput = input
        proc.standardOutput = output
        proc.standardError = FileHandle.nullDevice
        try proc.run()
        DispatchQueue.global(qos: .utility).async { [self] in
            let complete = readMessages()
            if !complete && proc.isRunning { proc.terminate() }
            proc.waitUntilExit()
            DispatchQueue.main.async { [self] in
                succeeded = complete && !ended && proc.terminationStatus == 0
                stop()
                closed?()
            }
        }
    }

    private func readMessages() -> Bool {
        let fd = output.fileHandleForReading.fileDescriptor
        var buffer = [UInt8](repeating: 0, count: 65536)
        var partial = Data()
        while true {
            let count = buffer.withUnsafeMutableBytes { Darwin.read(fd, $0.baseAddress, $0.count) }
            if count < 0 && errno == EINTR { continue }
            guard count > 0 else { return count == 0 && partial.isEmpty }
            let complete = buffer.withUnsafeBufferPointer { storage -> Bool in
                guard var start = storage.baseAddress else { return false }
                let end = start + count
                while start < end {
                    let newline = memchr(start, 10, end - start)?.assumingMemoryBound(to: UInt8.self)
                    let length = (newline.map { UnsafePointer($0) } ?? end) - start
                    guard partial.count + length < limit else { return false }
                    partial.append(start, count: length)
                    guard let newline else { break }
                    // Back pressure bounds the number of clipboard payloads waiting for the UI.
                    DispatchQueue.main.sync { received?(partial) }
                    partial = Data()
                    start = UnsafePointer(newline) + 1
                }
                return true
            }
            if !complete { return false }
        }
    }
    @discardableResult func send(_ bytes: Data) -> Bool {
        lock.lock()
        guard !ended, bytes.count < limit, pending + bytes.count <= 2 * limit else {
            lock.unlock()
            return false
        }
        pending += bytes.count
        lock.unlock()
        writer.async { [self] in
            defer {
                lock.lock()
                pending -= bytes.count
                lock.unlock()
            }
            do {
                // The serial writer keeps the frame and its delimiter together.
                try input.fileHandleForWriting.write(contentsOf: bytes)
                try input.fileHandleForWriting.write(contentsOf: Self.newline)
            } catch { DispatchQueue.main.async { [self] in stop() } }
        }
        return true
    }
    func stop() {
        lock.lock()
        let previouslyEnded = ended
        ended = true
        lock.unlock()
        if previouslyEnded { return }
        if proc.isRunning { proc.terminate() }
        writer.async { [self] in try? input.fileHandleForWriting.close() }
    }
}
