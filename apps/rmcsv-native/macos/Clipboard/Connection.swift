import Foundation

final class Discovery: NSObject, NetServiceBrowserDelegate, NetServiceDelegate {
    private let browser = NetServiceBrowser()
    private let fallbackPort: Int

    init(fallbackPort: Int = 48723) { self.fallbackPort = fallbackPort }
    private var services: [NetService] = []
    private var routes: [ObjectIdentifier: (String, [Endpoint])] = [:]
    private var unresolved = Set<ObjectIdentifier>()
    private var browsing = false
    var changed: ((String) -> Void)?
    func start() {
        if browsing {
            // A service can be announced before Wi-Fi is ready to answer address queries.
            // Reuse the connection retry schedule so a failed lookup doesn't become permanent.
            for service in services where unresolved.remove(ObjectIdentifier(service)) != nil {
                service.resolve(withTimeout: 5)
            }
            return
        }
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
        unresolved.removeAll()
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
    func netServiceBrowser(_ browser: NetServiceBrowser, didNotSearch errorDict: [String: NSNumber]) {
        stop()
    }
    func netService(_ service: NetService, didNotResolve errorDict: [String: NSNumber]) {
        guard browsing, services.contains(where: { $0 === service }) else { return }
        unresolved.insert(ObjectIdentifier(service))
    }
    func netServiceBrowser(_ browser: NetServiceBrowser, didRemove service: NetService, moreComing: Bool) {
        for s in services where s == service {
            routes.removeValue(forKey: ObjectIdentifier(s))
            unresolved.remove(ObjectIdentifier(s))
            s.delegate = nil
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

let clipboardHelper = Bundle.main.executableURL?.deletingLastPathComponent().appendingPathComponent("rmcsv-link")

typealias Channel = MessageChannel<Data>

private let newline = Data([10])

final class MessageChannel<Message> {
    private let proc = Process(), input = Pipe(), output = Pipe()
    private let writer = DispatchQueue(label: "rmcsv.link.write")
    private let limit: Int
    private(set) var succeeded = false

    typealias Decoder = (Data) -> Message?
    private let beginFrame: () -> Decoder?

    init(limit: Int = frameLimit, beginFrame: @escaping () -> Decoder?) {
        self.limit = limit
        self.beginFrame = beginFrame
    }

    convenience init(limit: Int = frameLimit) where Message == Data {
        self.init(limit: limit) { { $0 } }
    }

    private let lock = NSLock()
    private var pending = 0, ended = false
    private var itemGeneration: UInt64 = 0
    private var whenWritable: (() -> Void)?
    var received: ((Message) -> Void)?
    var closed: (() -> Void)?

    func start(_ arguments: [String]) throws {
        guard let executable = clipboardHelper else { throw CocoaError(.executableNotLoadable) }
        proc.executableURL = executable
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
        var decoder: Decoder?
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
                    // Snapshot the destination before buffering a large, split frame.
                    if decoder == nil { decoder = beginFrame() }
                    guard let decode = decoder else { return false }
                    partial.append(start, count: length)
                    guard let newline else { break }
                    // Decode on the serial reader. Deliver one message at a time so
                    // a large image can't race a later clear or build up a UI queue.
                    guard !lock.withLock({ ended }),
                        let message = autoreleasepool(invoking: { decode(partial) })
                    else { return false }
                    DispatchQueue.main.sync { received?(message) }
                    decoder = nil
                    partial = Data()
                    start = UnsafePointer(newline) + 1
                }
                return true
            }
            if !complete { return false }
        }
    }
    func invalidateQueuedItems() {
        lock.withLock {
            itemGeneration &+= 1
            whenWritable = nil
        }
    }

    @discardableResult func send(_ bytes: Data, expires: Int64? = nil, retry: (() -> Void)? = nil) -> Bool {
        lock.lock()
        guard !ended, bytes.count < limit else {
            lock.unlock()
            return false
        }
        guard pending + bytes.count <= 2 * limit else {
            if let retry { whenWritable = retry }
            lock.unlock()
            return false
        }
        if expires != nil { whenWritable = nil }
        pending += bytes.count
        let generation = itemGeneration
        lock.unlock()
        writer.async { [self] in
            defer {
                // Wake the latest waiting copy once a full frame fits. Register
                // and consume the callback under the same lock as the byte count.
                let ready: (() -> Void)? = lock.withLock {
                    pending -= bytes.count
                    guard !ended, pending <= limit else { return nil }
                    defer { whenWritable = nil }
                    return whenWritable
                }
                if let ready { DispatchQueue.main.async { ready() } }
            }
            do {
                // Drop stale copies before starting a frame. Settings, receipts
                // and the delimiter of a frame already in progress must survive.
                guard lock.withLock({ !ended && (expires == nil || generation == itemGeneration) }) else { return }
                if let expires, expires <= Int64(Date().timeIntervalSince1970) { return }
                try input.fileHandleForWriting.write(contentsOf: bytes)
                guard !lock.withLock({ ended }) else { return }
                try input.fileHandleForWriting.write(contentsOf: newline)
            } catch { DispatchQueue.main.async { [self] in stop() } }
        }
        return true
    }
    func stop() {
        lock.lock()
        let previouslyEnded = ended
        ended = true
        whenWritable = nil
        lock.unlock()
        if previouslyEnded { return }
        if proc.isRunning { proc.terminate() }
        writer.async { [self] in try? input.fileHandleForWriting.close() }
    }
}
