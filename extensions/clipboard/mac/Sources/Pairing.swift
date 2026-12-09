import Foundation

struct Endpoint: Equatable {
    let host: String
    let port: Int
}

struct Peer: Codable, Equatable {
    let pin: String
    let host: String
    var manualHost: String?
    var id: String { pin }
    var serviceID: String { String(pin.prefix(12)) }
}

private func validPin(_ pin: String) -> Bool {
    pin.utf8.count == 64 && pin.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
}

func validHost(_ host: String) -> Bool {
    guard !host.isEmpty, host.utf8.count <= 253,
        host.utf8.allSatisfy({ (33...126).contains($0) }) else { return false }
    if host.contains(":") {
        let parts = host.split(separator: "%", omittingEmptySubsequences: false)
        guard (1...2).contains(parts.count) else { return false }
        if parts.count == 2 {
            guard !parts[1].isEmpty, parts[1].utf8.allSatisfy({
                isalnum(Int32($0)) != 0 || $0 == 45 || $0 == 46 || $0 == 95
            }) else { return false }
        }
        var address = in6_addr()
        return inet_pton(AF_INET6, String(parts[0]), &address) == 1
    }
    if host.utf8.allSatisfy({ (48...57).contains($0) || $0 == 46 }) {
        var address = in_addr()
        return inet_pton(AF_INET, host, &address) == 1
    }
    let hostname = host.hasSuffix(".") ? host.dropLast() : host[...]
    return !hostname.isEmpty && hostname.split(separator: ".", omittingEmptySubsequences: false).allSatisfy { label in
        (1...63).contains(label.utf8.count) && label.first != "-" && label.last != "-"
            && label.utf8.allSatisfy { byte in
                (65...90).contains(byte) || (97...122).contains(byte) || (48...57).contains(byte) || byte == 45
            }
    }
}

struct PairingReply: Decodable {
    let op: String
    let pin: String
    let code: String?

    var hasValidPin: Bool { validPin(pin) }
    var verificationCode: String? {
        guard let code, code.utf8.count == 8, code.utf8.allSatisfy({ (48...57).contains($0) }) else { return nil }
        return code
    }
}

final class Pairings {
    let directory: URL
    private var listFile: URL { directory.appendingPathComponent("devices-v2.json") }

    init(directory: URL? = nil) {
        self.directory = directory ?? FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("RMClipboard", isDirectory: true)
    }

    var legacyHost: String? {
        struct Previous: Decodable { let management: String; let manualHost: String? }
        guard !FileManager.default.fileExists(atPath: listFile.path),
              let data = try? Data(contentsOf: directory.appendingPathComponent("devices.json")),
              let old = try? JSONDecoder().decode([Previous].self, from: data).first else { return nil }
        let host = old.manualHost ?? String(old.management.split(separator: "@").last ?? "")
        return validHost(host) ? host : nil
    }

    func load() throws -> [Peer] {
        guard FileManager.default.fileExists(atPath: listFile.path) else { return [] }
        let records = try JSONDecoder().decode([Peer].self, from: Data(contentsOf: listFile))
        guard Set(records.map(\.pin)).count == records.count,
              records.allSatisfy({ validPin($0.pin) && validHost($0.host) && ($0.manualHost.map(validHost) ?? true) })
        else { throw CocoaError(.fileReadCorruptFile) }
        return records
    }

    final class Prepared {
        fileprivate let temporary: URL
        fileprivate let destination: URL

        fileprivate init(temporary: URL, destination: URL) {
            self.temporary = temporary
            self.destination = destination
        }

        deinit { try? FileManager.default.removeItem(at: temporary) }

        func commit() throws {
            if Darwin.rename(temporary.path, destination.path) != 0 {
                throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
            }
        }
    }

    func prepare(_ peers: [Peer]) throws -> Prepared {
        // Avoid replacing an unreadable pairing store with a fresh list.
        _ = try load()
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        let staged = Prepared(temporary: directory.appendingPathComponent(".devices-" + UUID().uuidString), destination: listFile)
        try JSONEncoder().encode(peers).write(to: staged.temporary, options: .atomic)
        return staged
    }

    func save(_ peers: [Peer]) throws {
        try prepare(peers).commit()
    }

    func arguments(_ operation: String, _ endpoint: Endpoint, pin: String? = nil) -> [String] {
        var args = [operation, "--host", endpoint.host, "--port", String(endpoint.port), "--state", directory.path]
        if let pin { args += ["--pin", pin] }
        return args
    }
}
