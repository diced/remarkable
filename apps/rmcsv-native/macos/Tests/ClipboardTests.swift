import AppKit
import XCTest
@testable import RMCSVClipboard

// Exercise the encoder independently of AppKit, pairing and the live pasteboard.
final class OutboundTextTests: XCTestCase {
    func testRejectsPrivateOrInvalidTextBeforeEncoding() async {
        let encoder = ClipboardEncoder()
        let cases: [(String, Data)] = [
            ("text", Data()),
            ("text", Data([0xff])),
            ("text", Data("before\0after".utf8)),
            ("url", Data("https://example.invalid/a\0b".utf8)),
            ("url", Data("https://user:pass@example.invalid".utf8)),
            ("text", Data("\u{feff}https://user@example.invalid".utf8)),
            ("text", Data("  ftp://user@example.invalid \n".utf8)),
            ("text", Data("Notes\n-----BEGIN EXAMPLE PRIVATE KEY-----".utf8)),
            ("text", Data(("✓ rmcsv9." + String(repeating: "x", count: 128)).utf8)),
            ("text", Data(repeating: 65, count: payloadLimit + 1)),
        ]
        for manual in [false, true] {
            for (kind, bytes) in cases {
                let source = ClipboardSource(kind: kind, bytes: bytes, manual: manual, ttl: 120)
                let packet = await encoder.encode(source, expiresBy: .max)
                XCTAssertNil(packet)
            }
        }
    }

    func testPayloadLimitIncludesLastByte() async throws {
        let encoder = ClipboardEncoder()
        var bytes = Data(repeating: 65, count: payloadLimit)
        let source = ClipboardSource(kind: "text", bytes: bytes, manual: true, ttl: 120)
        let packet = await encoder.encode(source, expiresBy: .max)
        let (item, frame) = try XCTUnwrap(packet)
        XCTAssertEqual(item.data, bytes)
        XCTAssertLessThan(frame.count, frameLimit)
        bytes[payloadLimit - 1] = 0
        let rejected = ClipboardSource(kind: "text", bytes: bytes, manual: true, ttl: 120)
        XCTAssertNil(rejected.item())
    }

    func testPreservesValidBytesDeadlineAndCancellation() async throws {
        let encoder = ClipboardEncoder()
        let deadline = Int64(Date().timeIntervalSince1970) + 30
        for (kind, text) in [("text", "Notes ✓\nrmcsv9.short"), ("url", "https://example.invalid/a@b")] {
            let source = ClipboardSource(kind: kind, bytes: Data(text.utf8), manual: false, ttl: 120)
            let packet = await encoder.encode(source, expiresBy: deadline)
            let (_, bytes) = try XCTUnwrap(packet)
            let item = try JSONDecoder().decode(Clip.self, from: bytes)
            XCTAssertEqual(item.kind, kind)
            XCTAssertEqual(item.data, source.bytes)
            XCTAssertEqual(item.expires, deadline)
            XCTAssertFalse(item.manual)
            XCTAssertTrue(item.valid(now: Int64(Date().timeIntervalSince1970)))
            let cancelled = await Task {
                withUnsafeCurrentTask { $0?.cancel() }
                return await encoder.encode(source, expiresBy: deadline)
            }.value
            XCTAssertNil(cancelled)
        }
    }
}

final class ClipboardTests: XCTestCase {
    func testPrivateTypesAndOwnership() throws {
        let pb=NSPasteboard.withUniqueName();defer {pb.releaseGlobally()}
        let bridge=PasteboardBridge(pb,sourceApp:{nil})
        let hidden=NSPasteboardItem()
        hidden.setString("fixture",forType:.string)
        hidden.setData(Data(),forType:.init("org.nspasteboard.ConcealedType"))
        pb.writeObjects([hidden])
        XCTAssertNil(bridge.read(manual:true,ttl:30))
        let clip=Clip(kind:"text",data:Data("field ✓".utf8),ttl:30,manual:true)
        XCTAssertTrue(bridge.accept(clip))
        XCTAssertEqual(pb.string(forType:.string),"field ✓")
        XCTAssertNil(bridge.read(manual:true,ttl:30))
        pb.clearContents();pb.setString("user copy",forType:.string)
        XCTAssertEqual(bridge.replacedID(),clip.id)
        bridge.expire(now:clip.expires+1)
        XCTAssertEqual(pb.string(forType:.string),"user copy")
        let item=try XCTUnwrap(bridge.read(manual:true,ttl:15))
        XCTAssertEqual(item.hash,Clip.digest("text",Data("user copy".utf8)))
        XCTAssertFalse(bridge.accept(clip))
        let url=Clip(kind:"url",data:Data("https://example.org/a".utf8),ttl:15,manual:false)
        XCTAssertTrue(bridge.accept(url))
        XCTAssertEqual(pb.string(forType:.URL),"https://example.org/a")
        bridge.expire(now:url.expires+1)
        XCTAssertNil(pb.string(forType:.URL))
    }
    func testImageRoundTripAndHash() throws {
        let pb=NSPasteboard.withUniqueName();defer {pb.releaseGlobally()}
        let bridge=PasteboardBridge(pb,sourceApp:{nil})
        let redPNG="iVBORw0KGgoAAAANSUhEUgAAAAMAAAACCAIAAAASFvFNAAAAEElEQVR4nGP4z8AAQQxwFgBB0gX7h/C5SAAAAABJRU5ErkJggg=="
        let img=try XCTUnwrap(NSBitmapImageRep(data:try XCTUnwrap(Data(base64Encoded:redPNG))))
        pb.setData(try XCTUnwrap(img.representation(using:.tiff,properties:[:])),forType:.tiff)
        let clip=try XCTUnwrap(bridge.read(manual:true,ttl:120))
        XCTAssertEqual(clip.kind,"png")
        XCTAssertTrue(bridge.accept(clip))
        XCTAssertNotNil(pb.data(forType:.png))
        var json=try XCTUnwrap(JSONSerialization.jsonObject(with:JSONEncoder().encode(clip)) as? [String:Any])
        json["hash"]=String(repeating:"0",count:64)
        let tampered=try JSONDecoder().decode(Clip.self,from:JSONSerialization.data(withJSONObject:json))
        XCTAssertFalse(tampered.valid(now:Int64(Date().timeIntervalSince1970)))
        XCTAssertFalse(validHost("-oProxyCommand=x"));XCTAssertFalse(validHost("host;cmd"));XCTAssertTrue(validHost("fd7a::1"))
    }
}
