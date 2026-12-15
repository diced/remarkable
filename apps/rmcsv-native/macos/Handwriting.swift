import CoreGraphics
import Foundation
import Vision

// Vision measures from the lower left of the image. The viewer uses the top left.
private func inkBounds(_ box: CGRect) -> [CGFloat]? {
    let clipped = box.intersection(CGRect(x: 0, y: 0, width: 1, height: 1))
    guard !clipped.isEmpty else { return nil }
    return [clipped.minX, 1 - clipped.maxY, clipped.width, clipped.height]
}

private struct InkWord: Encodable {
    let start: Int
    let end: Int
    let bounds: [CGFloat]
}

private struct InkLine: Encodable {
    let text: String
    let alternatives: [String]
    let y: CGFloat
    let bounds: [CGFloat]
    let words: [InkWord]

    init?(_ observation: VNRecognizedTextObservation) {
        let candidates = observation.topCandidates(3)
        guard let first = candidates.first, let line = inkBounds(observation.boundingBox) else {
            return nil
        }
        // Ask Vision about its original string, but index the UTF-8 offsets of
        // the whitespace-normalized text that Rust will actually search.
        var normalized = ""
        var locations: [InkWord] = []
        for part in first.string.split(whereSeparator: \.isWhitespace) {
            if !normalized.isEmpty { normalized.append(" ") }
            let start = normalized.utf8.count
            normalized.append(contentsOf: part)
            if let box = try? first.boundingBox(for: part.startIndex..<part.endIndex),
                let rect = inkBounds(box.boundingBox)
            {
                locations.append(InkWord(start: start, end: normalized.utf8.count, bounds: rect))
            }
        }
        guard !normalized.isEmpty else { return nil }
        text = normalized
        alternatives = candidates.dropFirst()
            .map { $0.string.split(whereSeparator: \.isWhitespace).joined(separator: " ") }
            .filter { !$0.isEmpty && $0 != normalized }
        bounds = line
        y = line[1] + line[3] / 2
        words = locations
    }
}

// Runs only in the recognition subprocess. The caller owns both buffers.
@_cdecl("rmcsv_recognize_ink")
public func rmcsvRecognizeInk(
    _ pixels: UnsafePointer<UInt8>, _ width: Int, _ height: Int,
    _ output: UnsafeMutablePointer<UInt8>, _ capacity: Int
) -> Int {
    autoreleasepool {
        let data = Data(bytes: pixels, count: width * height)
        guard let provider = CGDataProvider(data: data as CFData),
            let image = CGImage(
                width: width, height: height, bitsPerComponent: 8, bitsPerPixel: 8,
                bytesPerRow: width, space: CGColorSpaceCreateDeviceGray(),
                bitmapInfo: CGBitmapInfo(rawValue: CGImageAlphaInfo.none.rawValue),
                provider: provider, decode: nil, shouldInterpolate: false, intent: .defaultIntent)
        else { return 0 }

        let request = VNRecognizeTextRequest()
        request.recognitionLevel = .accurate
        request.preferBackgroundProcessing = true
        request.automaticallyDetectsLanguage = true
        request.usesLanguageCorrection = true
        do {
            try VNImageRequestHandler(cgImage: image, options: [:]).perform([request])
            let lines = (request.results ?? []).compactMap(InkLine.init)
            let encoded = try JSONEncoder().encode(lines)
            guard encoded.count <= capacity else { return 0 }
            encoded.copyBytes(to: output, count: encoded.count)
            return encoded.count
        } catch {
            return 0
        }
    }
}
