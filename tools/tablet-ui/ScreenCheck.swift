import AppKit
import Vision

// Return only expected UI labels and geometry. Screen contents are never printed.
func load(_ path: String) throws -> CGImage {
    guard let source = CGImageSourceCreateWithURL(URL(fileURLWithPath: path) as CFURL, nil),
          let image = CGImageSourceCreateImageAtIndex(source, 0, nil) else {
        throw NSError(domain: "ScreenCheck", code: 1)
    }
    return image
}

func find(_ label: String, in image: CGImage) throws {
    let request = VNRecognizeTextRequest()
    request.recognitionLevel = .accurate
    request.minimumTextHeight = 0.004
    request.usesLanguageCorrection = false
    try VNImageRequestHandler(cgImage: image).perform([request])
    for result in request.results ?? [] {
        let value = result.topCandidates(2).contains { candidate in
            candidate.string.trimmingCharacters(in: .whitespacesAndNewlines)
                .lowercased().contains(label.lowercased())
        }
        if value {
            let box = result.boundingBox
            print(Int(box.midX * Double(image.width)), Int((1-box.midY) * Double(image.height)))
            return
        }
    }
    exit(2)
}

func samples(_ image: CGImage) -> [UInt8] {
    let w = 234, h = 312
    var pixels = [UInt8](repeating: 255, count: w*h)
    pixels.withUnsafeMutableBytes { buffer in
        let context = CGContext(data: buffer.baseAddress, width: w, height: h, bitsPerComponent: 8,
                                bytesPerRow: w, space: CGColorSpaceCreateDeviceGray(), bitmapInfo: 0)!
        context.interpolationQuality = .medium
        context.draw(image, in: CGRect(x: 0, y: 0, width: w, height: h))
    }
    return pixels
}

let args = Array(CommandLine.arguments.dropFirst())
switch args.first {
case "controls" where args.count == 2:
    let image = try load(args[1])
    let request = VNRecognizeTextRequest()
    request.recognitionLevel = .accurate
    request.minimumTextHeight = 0.004
    try VNImageRequestHandler(cgImage: image).perform([request])
    let labels = ["my files", "to mac", "wifi", "wi-fi", "flight mode", "battery", "quick settings",
                  "notebooks", "recent", "passcode", "sleeping", "light sleep", "unlock", "screenshot", "settings", "all files", "quick sheets"]
    print("Screen", image.width, image.height)
    for match in request.results ?? [] {
        guard let line = match.topCandidates(1).first?.string.lowercased() else { continue }
        if let label = labels.first(where: { line.contains($0) }) {
            print(label, Int(match.boundingBox.midX*Double(image.width)), Int((1-match.boundingBox.midY)*Double(image.height)))
        }
    }
case "find" where args.count == 3:
    try find(args[1], in: load(args[2]))
case "compare" where args.count == 4:
    let before = try samples(load(args[1])), panel = try samples(load(args[2])), saved = try samples(load(args[3]))
    var panelPixels = 0, restored = 0
    for i in before.indices where abs(Int(before[i]) - Int(panel[i])) > 40 {
        panelPixels += 1
        if abs(Int(before[i]) - Int(saved[i])) < 25 { restored += 1 }
    }
    guard panelPixels > 300 else { fputs("Quick Settings did not cover enough distinct pixels.\n", stderr); exit(3) }
    let percent = Double(restored) * 100 / Double(panelPixels)
    print(String(format: "%.1f%% of the changed screen pixels show the underlying view.", percent))
    if percent < 90 { exit(4) }
default: exit(1)
}
