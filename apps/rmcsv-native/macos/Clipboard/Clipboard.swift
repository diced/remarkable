import AppKit
import CryptoKit
import Darwin
import ImageIO
import UniformTypeIdentifiers

let payloadLimit = 8 * 1024 * 1024
let frameLimit = ((payloadLimit + 2) / 3) * 4 + 2048
private let pixelLimit = 8_000_000
let marker = NSPasteboard.PasteboardType("sh.diced.rmcsv.clipboard.message-id")

struct Clip: Codable {
    var op = "item"
    let id: String
    let kind: String
    let data: Data
    let hash: String
    let expires: Int64
    let manual: Bool

    static func digest(_ kind: String, _ data: Data) -> String {
        var sha = SHA256()
        sha.update(data: Data(kind.utf8))
        sha.update(data: [UInt8(0)])
        sha.update(data: data)
        return sha.finalize().map { String(format: "%02x", $0) }.joined()
    }
    init(kind: String, data: Data, ttl: Int, manual: Bool, expiresBy: Int64 = .max) {
        self.kind = kind
        self.data = data
        hash = Self.digest(kind, data)
        id = UUID().uuidString.lowercased()
        expires = min(expiresBy, Int64(Date().timeIntervalSince1970) + Int64(ttl))
        self.manual = manual
    }
    // Go omits manual when false.
    enum CodingKeys: String, CodingKey { case op, id, kind, data, hash, expires, manual }
    init(from decoder: Decoder) throws {
        let v = try decoder.container(keyedBy: CodingKeys.self)
        op = try v.decode(String.self, forKey: .op)
        id = try v.decode(String.self, forKey: .id)
        kind = try v.decode(String.self, forKey: .kind)
        data = try v.decode(Data.self, forKey: .data)
        hash = try v.decode(String.self, forKey: .hash)
        expires = try v.decode(Int64.self, forKey: .expires)
        manual = try v.decodeIfPresent(Bool.self, forKey: .manual) ?? false
    }
    func valid(now: Int64) -> Bool {
        guard op == "item", UUID(uuidString: id)?.uuidString.lowercased() == id, expires > now, expires <= now + 3600,
            !data.isEmpty, data.count <= payloadLimit, hash == Self.digest(kind, data)
        else { return false }
        switch kind {
        case "png":
            guard let src = CGImageSourceCreateWithData(data as CFData, nil),
                CGImageSourceGetType(src) as String? == UTType.png.identifier,
                let dims = dimensions(src), dims.0 * dims.1 <= Double(pixelLimit)
            else { return false }
            return CGImageSourceCreateImageAtIndex(src, 0, nil) != nil
        case "text", "url":
            guard !data.contains(0), let value = String(data: data, encoding: .utf8) else { return false }
            return kind == "text" || webURL(value)
        default: return false
        }
    }
}

// Only a validated payload can reach the main-thread pasteboard writer.
struct VerifiedClip {
    let item: Clip

    init?(_ clip: Clip) {
        guard clip.valid(now: Int64(Date().timeIntervalSince1970)) else { return nil }
        item = clip
    }
}

private func webURL(_ value: String) -> Bool {
    guard let u = URLComponents(string: value) else { return false }
    return ["http", "https"].contains(u.scheme?.lowercased() ?? "") && !(u.host ?? "").isEmpty
}

private func dimensions(_ src: CGImageSource) -> (Double, Double)? {
    guard let p = CGImageSourceCopyPropertiesAtIndex(src, 0, nil) as? [CFString: Any],
        let w = p[kCGImagePropertyPixelWidth] as? NSNumber,
        let h = p[kCGImagePropertyPixelHeight] as? NSNumber,
        w.doubleValue > 0, h.doubleValue > 0
    else { return nil }
    return (w.doubleValue, h.doubleValue)
}

// Horizontal and vertical PNG filters work well on repeated UI rows and columns.
private let screenshotPNGOptions = [
    kCGImagePropertyPNGDictionary: [
        kCGImagePropertyPNGCompressionFilter: IMAGEIO_PNG_FILTER_SUB | IMAGEIO_PNG_FILTER_UP
    ]
] as CFDictionary

private func encodePNG(_ image: CGImage, options: CFDictionary?) -> Data? {
    let output = NSMutableData()
    guard let destination = CGImageDestinationCreateWithData(output, UTType.png.identifier as CFString, 1, nil)
    else { return nil }
    CGImageDestinationAddImage(destination, image, options)
    return CGImageDestinationFinalize(destination) ? output as Data : nil
}

private func sharedPNG(_ input: Data) -> Data? {
    guard input.count <= 128 * 1024 * 1024, let src = CGImageSourceCreateWithData(input as CFData, nil),
        let (w, h) = dimensions(src)
    else { return nil }
    let scale = min(1, sqrt(Double(pixelLimit) / (w * h)))
    // Reserve the rounded-up shorter side so ImageIO can't exceed the daemon's pixel limit.
    let short = max(1, Int(ceil(min(w, h) * scale)))
    var longest = max(1, min(Int(max(w, h) * scale), pixelLimit / short))
    var compressionOptions: CFDictionary? = screenshotPNGOptions
    for _ in 0..<6 {
        guard !Task.isCancelled else { return nil }
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true, kCGImageSourceThumbnailMaxPixelSize: longest,
        ]
        guard let image = CGImageSourceCreateThumbnailAtIndex(src, 0, options as CFDictionary) else {
            return nil
        }
        guard !Task.isCancelled, image.width * image.height <= pixelLimit else { return nil }
        guard let png = encodePNG(image, options: compressionOptions) else { return nil }
        if png.count <= payloadLimit { return png }
        if compressionOptions != nil {
            // Check ImageIO’s full filter set before reducing the screenshot’s resolution.
            compressionOptions = nil
            guard !Task.isCancelled, let compact = encodePNG(image, options: nil) else { return nil }
            if compact.count <= payloadLimit { return compact }
        }
        longest = max(1, longest * 3 / 4)
    }
    return nil
}

// This value owns only immutable bytes. Never move NSPasteboard or its items
// to the worker that checks text, scales images and encodes the wire message.
struct ClipboardSource: Sendable {
    let kind: String
    let bytes: Data
    let manual: Bool
    let ttl: Int

    private func shareableText() -> Bool {
        guard kind == "text" || kind == "url", !bytes.isEmpty, bytes.count <= payloadLimit else { return false }
        // Screen for the required ASCII delimiters before asking Foundation
        // to scan a potentially multi-megabyte Unicode string or URL.
        func contains(_ token: StaticString) -> Bool {
            bytes.withUnsafeBytes { raw in
                token.withUTF8Buffer { needle in
                    memmem(raw.baseAddress, raw.count, needle.baseAddress, needle.count) != nil
                }
            }
        }
        guard !contains("\0"), let text = String(data: bytes, encoding: .utf8) else { return false }
        if contains("-----"), text.contains(" PRIVATE KEY-----") { return false }
        if contains("rmcsv"), contains("."),
            text.range(of: #"rmcsv[0-9]+\.[A-Za-z0-9_-]{128}"#, options: .regularExpression) != nil
        {
            return false
        }
        if contains("@"), contains("://"),
            let url = URLComponents(string: text.trimmingCharacters(in: .whitespacesAndNewlines)),
            ["http", "https", "ftp"].contains(url.scheme?.lowercased() ?? ""),
            url.user != nil || url.password != nil
        {
            return false
        }
        return kind == "text" || webURL(text)
    }

    func item(expiresBy: Int64 = .max) -> Clip? {
        guard !Task.isCancelled else { return nil }
        let data: Data
        if kind == "png" {
            guard let png = sharedPNG(bytes) else { return nil }
            data = png
        } else {
            guard shareableText() else { return nil }
            data = bytes
        }
        guard !Task.isCancelled else { return nil }
        return Clip(kind: kind, data: data, ttl: ttl, manual: manual, expiresBy: expiresBy)
    }
}

actor ClipboardEncoder {
    private let encoder: JSONEncoder = {
        let encoder = JSONEncoder()
        // The wire limit allows standard Base64 plus a small JSON header.
        encoder.outputFormatting = .withoutEscapingSlashes
        return encoder
    }()

    func encode(_ source: ClipboardSource, expiresBy: Int64) -> (Clip, Data)? {
        autoreleasepool {
            guard !Task.isCancelled, let clip = source.item(expiresBy: expiresBy), !Task.isCancelled,
                let bytes = try? encoder.encode(clip), !Task.isCancelled
            else { return nil }
            return (clip, bytes)
        }
    }
}

final class PasteboardBridge {
    let board: NSPasteboard
    private(set) lazy var count = board.changeCount
    var onOwnershipLost: (() -> Void)?
    private var owned: (id: String, count: Int, expires: Int64)? {
        didSet {
            if oldValue != nil && owned == nil { onOwnershipLost?() }
        }
    }
    private var receivedIDs: [String: Int64] = [:]
    private var earliestExpiry = Int64.max
    private let sourceApp: () -> String?

    init(
        _ board: NSPasteboard = .general,
        sourceApp: @escaping () -> String? = { NSWorkspace.shared.frontmostApplication?.bundleIdentifier }
    ) {
        self.board = board
        self.sourceApp = sourceApp
    }
    var ownedExpiry: Date? { owned.map { Date(timeIntervalSince1970: Double($0.expires)) } }
    func baseline() {
        count = board.changeCount
    }

    private func sensitive(_ string: String) -> Bool {
        let value = string.lowercased()
        return [
            "concealed", "transient", "autogenerated", "password", "agilebits", "bitwarden",
            "keepass", "strongbox", "dashlane", "keepersecurity", "keychainaccess", "sensitive",
            "1password", "enpass", "protonpass", "nordpass", "lastpass",
        ]
        .contains { value.contains($0) }
    }

    func read(manual: Bool, ttl: Int, at version: Int? = nil) -> Clip? {
        let start = version ?? board.changeCount
        guard beginCapture(manual: manual, at: start, deferred: false) else { return nil }
        let clip = capture(manual: manual, ttl: ttl, at: start)?.item()
        return board.changeCount == start ? clip : nil
    }

    func beginCapture(manual: Bool, at start: Int, deferred: Bool) -> Bool {
        guard manual || start != count else { return false }
        count = start
        // For a deferred capture, filter both now and at the actual read.
        return !deferred || !sensitive(sourceApp() ?? "")
    }

    func capture(manual: Bool, ttl: Int, at start: Int) -> ClipboardSource? {
        guard !sensitive(sourceApp() ?? ""), let items = board.pasteboardItems, items.count == 1,
            let item = items.first
        else { return nil }
        let types = item.types
        guard !types.contains(marker), !types.contains(.fileURL),
            !types.contains(where: { sensitive($0.rawValue) })
        else { return nil }
        let source = NSPasteboard.PasteboardType("org.nspasteboard.source")
        if types.contains(source), sensitive(item.string(forType: source) ?? "") { return nil }
        if let type = ([.png, .tiff] as [NSPasteboard.PasteboardType]).first(where: types.contains)
            ?? types.first(where: { UTType($0.rawValue)?.conforms(to: .image) == true })
        {
            guard let raw = item.data(forType: type), !raw.isEmpty, raw.count <= 128 * 1024 * 1024,
                board.changeCount == start
            else { return nil }
            return ClipboardSource(kind: "png", bytes: raw, manual: manual, ttl: ttl)
        }
        let url = item.string(forType: .URL)
        if let url, url.utf8.count > payloadLimit { return nil }
        let kind: String
        let data: Data
        if let url, webURL(url) {
            kind = "url"
            data = Data(url.utf8)
        } else {
            guard let text = item.string(forType: .string), !text.isEmpty, text.utf8.count <= payloadLimit else {
                return nil
            }
            kind = "text"
            data = Data(text.utf8)
        }
        guard board.changeCount == start else { return nil }
        return ClipboardSource(kind: kind, bytes: data, manual: manual, ttl: ttl)
    }

    enum Receipt {
        case copied, ownedReplay, discardedReplay, superseded, failed
    }

    private func pruneReceipts(at now: Int64) {
        guard now >= earliestExpiry else { return }
        receivedIDs = receivedIDs.filter { $0.value > now }
        earliestExpiry = receivedIDs.values.min() ?? Int64.max
    }

    private func remember(_ clip: Clip) {
        receivedIDs[clip.id] = clip.expires
        earliestExpiry = min(earliestExpiry, clip.expires)
    }

    func discard(_ clip: Clip) {
        let now = Int64(Date().timeIntervalSince1970)
        pruneReceipts(at: now)
        if receivedIDs.count < 8192, receivedIDs[clip.id] == nil, clip.expires > now {
            remember(clip)
        }
    }

    @discardableResult func accept(_ clip: Clip) -> Bool {
        let version = board.changeCount
        guard let checked = VerifiedClip(clip) else { return false }
        return accept(checked, at: version) == .copied
    }

    func accept(_ checked: VerifiedClip, at initialVersion: Int) -> Receipt {
        let clip = checked.item
        let now = Int64(Date().timeIntervalSince1970)
        pruneReceipts(at: now)
        if receivedIDs[clip.id] != nil {
            return stillOwns(clip.id) ? .ownedReplay : .discardedReplay
        }
        guard receivedIDs.count < 8192, clip.expires > now else { return .failed }
        let item = NSPasteboardItem()
        guard item.setString(clip.id, forType: marker) else { return .failed }
        if clip.kind == "png" {
            guard item.setData(clip.data, forType: .png) else { return .failed }
        } else {
            let value = String(decoding: clip.data, as: UTF8.self)
            guard item.setString(value, forType: .string) else { return .failed }
            if clip.kind == "url" { item.setString(value, forType: .URL) }
        }
        // Validating a large image can take long enough for another app to copy something.
        guard clip.expires > Int64(Date().timeIntervalSince1970) else { return .failed }
        guard board.changeCount == initialVersion else {
            remember(clip)
            return .superseded
        }
        let version = board.prepareForNewContents(with: .currentHostOnly)
        guard board.writeObjects([item]) else { return .failed }
        remember(clip)
        guard ownsContents(clip.id, at: version) else { return .superseded }
        count = version
        owned = (clip.id, count, clip.expires)
        return .copied
    }

    func replacedID(at version: Int? = nil) -> String? {
        guard let previous = owned, previous.count != (version ?? board.changeCount) else { return nil }
        owned = nil
        return previous.id
    }
    func expire(now: Int64 = Int64(Date().timeIntervalSince1970)) {
        if let owned, owned.expires <= now { clearOwned() }
    }
    func stillOwns(_ id: String) -> Bool {
        guard let owned, owned.id == id, owned.expires > Int64(Date().timeIntervalSince1970) else {
            return false
        }
        return ownsContents(id, at: owned.count)
    }
    private func ownsContents(_ id: String, at changeCount: Int) -> Bool {
        board.changeCount == changeCount && board.string(forType: marker) == id && board.changeCount == changeCount
    }
    func clearOwned() {
        if let owned, ownsContents(owned.id, at: owned.count) {
            count = board.clearContents()
        }
        owned = nil
    }
}
