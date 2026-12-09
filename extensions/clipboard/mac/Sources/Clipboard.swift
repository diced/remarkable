import AppKit
import CryptoKit
import ImageIO
import UniformTypeIdentifiers

let payloadLimit = 8 * 1024 * 1024
let frameLimit = ((payloadLimit + 2) / 3) * 4 + 2048
private let pixelLimit = 8_000_000
let marker = NSPasteboard.PasteboardType("org.rmuc.message-id")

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
    init(kind: String, data: Data, ttl: Int, manual: Bool) {
        self.kind = kind
        self.data = data
        hash = Self.digest(kind, data)
        id = UUID().uuidString.lowercased()
        expires = Int64(Date().timeIntervalSince1970) + Int64(ttl)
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
        guard op == "item", UUID(uuidString: id) != nil, expires > now, expires <= now + 3600,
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
    var longest = max(1, Int(min(max(w, h), max(w, h) * sqrt(Double(pixelLimit) / (w * h)))))
    var compressionOptions: CFDictionary? = screenshotPNGOptions
    for _ in 0..<6 {
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true, kCGImageSourceThumbnailMaxPixelSize: longest,
        ]
        guard let image = CGImageSourceCreateThumbnailAtIndex(src, 0, options as CFDictionary) else {
            return nil
        }
        guard let png = encodePNG(image, options: compressionOptions) else { return nil }
        if png.count <= payloadLimit { return png }
        if compressionOptions != nil {
            // Check ImageIO’s full filter set before reducing the screenshot’s resolution.
            compressionOptions = nil
            guard let compact = encodePNG(image, options: nil) else { return nil }
            if compact.count <= payloadLimit { return compact }
        }
        longest = max(1, longest * 3 / 4)
    }
    return nil
}

final class PasteboardBridge {
    let board: NSPasteboard
    private(set) var count: Int
    private var owned: (id: String, count: Int, expires: Int64)?
    private var receivedIDs: [String: Int64] = [:]
    private var sent: (hash: String, expires: Int64)?
    private let sourceApp: () -> String?

    init(
        _ board: NSPasteboard = .general,
        sourceApp: @escaping () -> String? = { NSWorkspace.shared.frontmostApplication?.bundleIdentifier }
    ) {
        self.board = board
        self.count = board.changeCount
        self.sourceApp = sourceApp
    }
    var ownedExpiry: Date? { owned.map { Date(timeIntervalSince1970: Double($0.expires)) } }
    func baseline() {
        count = board.changeCount
        sent = nil
    }

    private func sensitive(_ string: String) -> Bool {
        let value = string.lowercased()
        return [
            "concealed", "transient", "autogenerated", "password", "agilebits", "bitwarden",
            "keepass", "strongbox", "dashlane", "keepersecurity", "keychainaccess", "sensitive",
        ]
        .contains { value.contains($0) }
    }

    func read(manual: Bool, ttl: Int, at version: Int? = nil) -> Clip? {
        let start = version ?? board.changeCount
        guard manual || start != count else { return nil }
        count = start
        guard !sensitive(sourceApp() ?? ""), let items = board.pasteboardItems, items.count == 1,
            let item = items.first
        else { return nil }
        let types = item.types
        guard !types.contains(marker), !types.contains(.fileURL),
            !types.contains(where: { sensitive($0.rawValue) })
        else { return nil }
        let source = NSPasteboard.PasteboardType("org.nspasteboard.source")
        if types.contains(source), sensitive(item.string(forType: source) ?? "") { return nil }
        let kind: String
        let data: Data
        if let type = ([.png, .tiff] as [NSPasteboard.PasteboardType]).first(where: types.contains)
            ?? types.first(where: { UTType($0.rawValue)?.conforms(to: .image) == true })
        {
            guard let raw = item.data(forType: type), let png = sharedPNG(raw) else { return nil }
            kind = "png"
            data = png
        } else if let url = item.string(forType: .URL), webURL(url) {
            kind = "url"
            data = Data(url.utf8)
        } else if let text = item.string(forType: .string), !text.utf8.contains(0) {
            kind = "text"
            data = Data(text.utf8)
        } else {
            return nil
        }
        guard board.changeCount == start, !data.isEmpty, data.count <= payloadLimit else { return nil }
        let clip = Clip(kind: kind, data: data, ttl: ttl, manual: manual)
        if !manual, let sent, sent.hash == clip.hash, sent.expires > Int64(Date().timeIntervalSince1970) {
            return nil
        }
        return clip
    }

    func didSend(_ clip: Clip) { sent = (clip.hash, clip.expires) }

    @discardableResult func accept(_ clip: Clip) -> Bool {
        let now = Int64(Date().timeIntervalSince1970)
        receivedIDs = receivedIDs.filter { $0.value > now }
        guard receivedIDs[clip.id] == nil, receivedIDs.count < 8192, clip.valid(now: now) else { return false }
        let item = NSPasteboardItem()
        guard item.setString(clip.id, forType: marker) else { return false }
        if clip.kind == "png" {
            guard item.setData(clip.data, forType: .png) else { return false }
        } else {
            let value = String(decoding: clip.data, as: UTF8.self)
            guard item.setString(value, forType: .string) else { return false }
            if clip.kind == "url" { item.setString(value, forType: .URL) }
        }
        board.prepareForNewContents(with: .currentHostOnly)
        guard board.writeObjects([item]) else { return false }
        count = board.changeCount
        owned = (clip.id, count, clip.expires)
        sent = nil
        receivedIDs[clip.id] = clip.expires
        return true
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
        board.changeCount == changeCount && board.string(forType: marker) == id
    }
    func clearOwned() {
        if let owned, ownsContents(owned.id, at: owned.count) {
            board.clearContents()
            count = board.changeCount
        }
        owned = nil
    }
}
